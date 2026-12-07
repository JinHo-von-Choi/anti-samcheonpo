// Package hookclient is the thin hook process: read stdin, ask the daemon
// once, print its decision, exit 0. Every failure path prints nothing and
// exits 0, which Claude Code treats as "proceed".
package hookclient

import (
	"bufio"
	"encoding/json"
	"errors"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/clock"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sockpath"
)

// Timeouts per hook event. Stop runs the contract checkpoint and SessionEnd
// writes the receipt, so they wait longer than per-tool hooks. Claude Code
// gives SessionEnd hooks 35 seconds (plugin setting) and the daemon budgets
// 30; Codex and the opencode forwarder stop a hook after about 3 seconds.
func timeoutFor(event, agent string) time.Duration {
	if agent == "copilot" {
		// Copilot names its events in camel case. A pre tool hook answers in
		// milliseconds and a stop hook runs the turn end work, so it waits a
		// little longer than a per tool hook.
		switch event {
		case "preToolUse", "PreToolUse":
			return 15 * time.Millisecond
		case "agentStop", "Stop":
			return 2500 * time.Millisecond
		case "sessionEnd", "SessionEnd":
			return 2500 * time.Millisecond
		}
	}
	if agent == "deepagents" {
		// SDK middleware has no native 15ms CLI limit. Wait for an actual
		// decision; its host raises on transport failure instead of approving.
		switch event {
		case "Stop":
			return 150 * time.Second
		case "SessionStart", "SessionEnd":
			return 2500 * time.Millisecond
		default:
			return 500 * time.Millisecond
		}
	}
	if agent == "mcode" {
		// MiniMax Code runs each hook as a process and waits for it up to the
		// timeoutSeconds the hooks file states, so a pre tool answer can take
		// the time a first verdict needs; a post tool answer carries advice
		// that a 50ms limit dropped in a real session (60ms measured).
		switch event {
		case "PreToolUse":
			return 250 * time.Millisecond
		case "PostToolUse":
			return 500 * time.Millisecond
		}
	}
	if agent == "cursor" {
		switch event {
		case "preToolUse", "beforeShellExecution", "beforeReadFile", "beforeMCPExecution":
			return 15 * time.Millisecond
		case "sessionEnd":
			return 2500 * time.Millisecond
		case "stop":
			return 2500 * time.Millisecond
		}
	}
	switch event {
	case "PreToolUse":
		return 15 * time.Millisecond
	case "Stop", "SubagentStop":
		return 150 * time.Second
	case "SessionEnd":
		if agent == "claude" {
			return 30 * time.Second
		}
		return 2500 * time.Millisecond
	}
	return 50 * time.Millisecond
}

// ConnectTimeout bounds the socket connect.
const ConnectTimeout = 5 * time.Millisecond

// Only a missing socket uses this bootstrap allowance. Warm hooks keep their
// existing short deadlines. Never retry after writing a request.
const ColdStartTimeout = 500 * time.Millisecond

func connectHook(sock string, spawn func()) (net.Conn, error) {
	conn, err := net.DialTimeout("unix", sock, ConnectTimeout)
	if err == nil {
		return conn, nil
	}
	spawn()
	deadline := time.Now().Add(ColdStartTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		conn, err = net.DialTimeout("unix", sock, min(ConnectTimeout, remaining))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

// Main runs the hook client for Claude Code and returns the exit code (always 0).
func Main(event string, stdin io.Reader, stdout io.Writer) int {
	return MainAgent(event, "claude", stdin, stdout)
}

// failClosedAllow is the explicit "proceed" for agents that block when a
// hook prints nothing (Cursor permission hooks). agy proceeds through its own
// permission flow on empty output; an explicit "allow" there would skip it.
func failClosedAllow(agent, event string) string {
	switch {
	case agent == "cursor" && (event == "preToolUse" || event == "subagentStart" || strings.HasPrefix(event, "before") && event != "beforeSubmitPrompt"):
		return `{"permission":"allow"}`
	case agent == "cursor" && event == "beforeSubmitPrompt":
		return `{"continue":true}`
	}
	return ""
}

// MainAgent runs the hook client for an agent dialect.
func MainAgent(event, agent string, stdin io.Reader, stdout io.Writer) int {
	var diagnostics io.Writer
	if os.Getenv("SAMCHEONPO_HOOK_DIAGNOSTICS") == "1" {
		diagnostics = os.Stderr
	}
	return runAgent(event, agent, stdin, stdout, diagnostics)
}

// Outcome reports transport handling, not whether the agent read or obeyed advice.
// No request text, tool arguments, or response content is included.
type Outcome struct {
	Status           string `json:"status"`
	TimedOut         bool   `json:"timed_out"`
	ResponseReceived bool   `json:"response_received"`
	HandlingNS       int64  `json:"handling_ns,omitempty"`
}

func runAgent(event, agent string, stdin io.Reader, stdout, diagnostics io.Writer) int {
	result := Outcome{Status: "invalid_input"}
	var started clock.Stamp
	if diagnostics != nil {
		started = clock.Now()
	}
	defer func() {
		if diagnostics != nil {
			result.HandlingNS = started.Since().Nanoseconds()
			_ = json.NewEncoder(diagnostics).Encode(result)
		}
	}()
	fail := func(status string, err error) {
		result.Status = status
		if e, ok := err.(net.Error); ok {
			result.TimedOut = e.Timeout()
		}
	}
	allow := failClosedAllow(agent, event)
	pass := func() int {
		if allow != "" {
			_, _ = io.WriteString(stdout, allow+"\n")
		}
		return 0
	}
	payload, err := io.ReadAll(io.LimitReader(stdin, 32<<20))
	if err != nil || len(payload) == 0 || !json.Valid(payload) {
		return pass()
	}
	socks := sockpath.Candidates()
	noSpawn := os.Getenv("SAMCHEONPO_NO_SPAWN") == "1"
	if socket := os.Getenv("SAMCHEONPO_HOOK_SOCKET"); socket != "" {
		socks, noSpawn = []string{socket}, true
	}
	conn, err := dialAny(socks)
	if err != nil && !noSpawn {
		// a daemon this hook starts listens where this environment points
		conn, err = connectHook(socks[0], spawnDaemon)
	}
	if err != nil {
		fail("connect_failed", err)
		if !noSpawn {
			recordMiss(agent, event, payload)
		}
		return pass()
	}
	defer conn.Close()
	deadline := time.Now().Add(timeoutFor(event, agent))
	_ = conn.SetDeadline(deadline)
	// The daemon bounds its own work by this deadline: a decision computed
	// after the client gave up is never printed.
	req, _ := json.Marshal(map[string]any{"v": 1, "agent": agent, "event": event, "deadline_unix_ms": deadline.UnixMilli(), "payload": json.RawMessage(payload)})
	if _, err := conn.Write(append(req, '\n')); err != nil {
		fail("write_failed", err)
		return pass()
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		fail("read_failed", err)
		return pass()
	}
	var resp struct {
		Output        json.RawMessage `json:"output"`
		Error         string          `json:"error"`
		DeliveryToken string          `json:"delivery_token"`
	}
	if json.Unmarshal(line, &resp) != nil {
		result.Status = "invalid_response"
		return pass()
	}
	result.ResponseReceived = true
	if resp.Error != "" {
		result.Status = "daemon_error"
		return pass()
	}
	result.Status = "ok"
	if len(resp.Output) == 0 || string(resp.Output) == "null" {
		return pass()
	}
	if agent == "cursor" && allow != "" {
		var decision map[string]json.RawMessage
		valid := json.Unmarshal(resp.Output, &decision) == nil && decision != nil
		if event == "beforeSubmitPrompt" {
			var proceed bool
			valid = valid && len(decision["continue"]) > 0 && json.Unmarshal(decision["continue"], &proceed) == nil
		} else {
			var permission string
			valid = valid && json.Unmarshal(decision["permission"], &permission) == nil && (permission == "allow" || permission == "deny" || permission == "ask" && event != "preToolUse" && event != "subagentStart")
		}
		if !valid {
			result.Status = "invalid_response"
			return pass()
		}
	}
	if agent == "copilot" {
		// Copilot reads a permission decision and a stop decision. A decision
		// it cannot read is dropped, so an unexpected shape is not printed.
		var decision map[string]json.RawMessage
		valid := json.Unmarshal(resp.Output, &decision) == nil && decision != nil
		if valid {
			switch event {
			case "preToolUse", "PreToolUse":
				var permission string
				if raw, ok := decision["permissionDecision"]; ok {
					valid = json.Unmarshal(raw, &permission) == nil && (permission == "allow" || permission == "deny")
				}
			case "agentStop", "Stop":
				var verdict string
				if raw, ok := decision["decision"]; ok {
					valid = json.Unmarshal(raw, &verdict) == nil && (verdict == "block" || verdict == "allow")
				}
			}
		}
		if !valid {
			result.Status = "invalid_response"
			return pass()
		}
	}
	output := append(resp.Output, '\n')
	n, err := stdout.Write(output)
	if err != nil || n != len(output) {
		result.Status = "output_failed"
	} else if resp.DeliveryToken != "" {
		ack, _ := json.Marshal(map[string]any{"delivery_token": resp.DeliveryToken, "printed": true})
		_, _ = conn.Write(append(ack, '\n'))
	}
	return 0
}

func socketPath() string { return sockpath.Path() }

func dialAny(socks []string) (net.Conn, error) {
	var last error
	for _, sock := range socks {
		conn, err := net.DialTimeout("unix", sock, ConnectTimeout)
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// maxMissLog is the size at which the record of missed hooks stops growing.
const maxMissLog = 256 << 10

// recordMiss leaves a record that this hook call reached no daemon. It never
// affects the hook's answer.
func recordMiss(agent, event string, payload []byte) {
	path := sockpath.MissLogPath()
	if st, err := os.Stat(path); err == nil && st.Size() >= maxMissLog {
		return
	}
	var body map[string]any
	_ = json.Unmarshal(payload, &body)
	session := ""
	for _, key := range []string{"session_id", "sessionId", "conversation_id", "thread_id"} {
		if v, ok := body[key].(string); ok && v != "" {
			session = v
			break
		}
	}
	line, err := json.Marshal(map[string]any{"agent": agent, "event": event, "session_id": session, "at_ms": time.Now().UnixMilli()})
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// spawnDaemon starts the daemon detached; duplicates exit on the flock.
func spawnDaemon() {
	if os.Getenv("SAMCHEONPO_NO_SPAWN") == "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer devnull.Close()
	cmd := exec.Command(daemonExecutable(exe), "daemon")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, devnull, devnull
	if procgroup.StartDetached(cmd) == nil {
		_ = cmd.Process.Release()
	}
}

// Query sends a non-hook request (statusline, command) and returns the text.
func Query(event string, payload any, timeout time.Duration) (string, string, bool) {
	resp, ok := query(event, payload, timeout)
	if !ok {
		return "", "", false
	}
	return resp.Text, resp.Error, true
}

// QueryOutput sends one request and returns the daemon's raw output field. It
// is for commands that answer with a document (the HUD state) rather than a
// line of text.
func QueryOutput(event string, payload any, timeout time.Duration) (json.RawMessage, error) {
	resp, ok := query(event, payload, timeout)
	switch {
	case !ok:
		return nil, errors.New(lang.T("데몬에 연결할 수 없다"))
	case resp.Error != "":
		return nil, errors.New(resp.Error)
	}
	return resp.Output, nil
}

type queryResponse struct {
	Text   string          `json:"text"`
	Error  string          `json:"error"`
	Output json.RawMessage `json:"output"`
}

func query(event string, payload any, timeout time.Duration) (queryResponse, bool) {
	var resp queryResponse
	conn, err := net.DialTimeout("unix", socketPath(), ConnectTimeout*4)
	if err != nil {
		return resp, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	p, _ := json.Marshal(payload)
	req, _ := json.Marshal(map[string]any{"v": 1, "event": event, "payload": json.RawMessage(p)})
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return resp, false
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return resp, false
	}
	if json.Unmarshal(line, &resp) != nil {
		return resp, false
	}
	return resp, true
}
