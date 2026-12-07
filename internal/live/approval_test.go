package live

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
)

func TestIsolatedApprovalBindsContractBytes(t *testing.T) {
	t.Setenv("SAMCHEONPO_HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(contract.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	writeContract := func(goal string) {
		t.Helper()
		body := "goal: " + goal + "\npin_tests: none\ndone:\n  - check: go test ./...\n"
		if err := os.WriteFile(contract.Path(root), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeContract("original goal")
	s, err := openSession("approval-test", "claude", root, "", nil, nil, adapter.Observe("claude"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(s.queue)
		<-s.workerDone
		s.ws.Close()
	}()
	d := &Daemon{sessions: map[string]*Session{s.ID: s}, agent: &AgentChannel{Root: root}}
	req := approvalRequest{Command: CommandInput{Name: "accept", Root: root, Session: s.ID}}
	req.Grant, err = d.approve(false, req)
	if err != nil {
		t.Fatal(err)
	}
	writeContract("changed goal")
	if _, err := d.approve(true, req); err == nil {
		t.Fatal("changing the contract must invalidate the grant")
	}
	if state := contract.LoadAcceptance(root).State; state != contract.StateDraft {
		t.Fatalf("the changed contract received approval: %v", state)
	}
}

func TestIsolatedChannelDropsAllTranscriptPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	channel := AgentChannel{Root: root}
	payload, err := json.Marshal(map[string]string{
		"cwd": root, "session_id": "parent", "agent_id": "child",
		"TRANSCRIPT_PATH": "parent-log", "Agent_Transcript_Path": "child-log",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Agent: "claude", Event: "PreToolUse", Payload: payload}
	if !channel.sanitize(&req) {
		t.Fatal("authorized hook payload was rejected")
	}
	_, inputs, err := claudeIn(req.Event, req.Payload)
	if err != nil || len(inputs) != 1 || inputs[0].TranscriptPath != "" || inputs[0].AgentTranscriptPath != "" {
		t.Fatalf("transcript path crossed isolated boundary: %v %v", inputs, err)
	}
}

func TestApprovalGrantBindsOperationAndSession(t *testing.T) {
	var approvals approvalStore
	now := time.Now()
	current := &Session{ID: "run"}
	reopened := &Session{ID: "run"}
	issue := func() string {
		t.Helper()
		token, err := approvals.issue(current, "accept/current", now)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	token := issue()
	if !approvals.consume(token, current, "accept/current", now) ||
		approvals.consume(token, current, "accept/current", now) {
		t.Fatal("a grant must be consumed exactly once")
	}
	token = issue()
	if approvals.consume(token, current, "keep/current", now) ||
		approvals.consume(token, current, "accept/current", now) {
		t.Fatal("a grant for a different operation must be rejected and consumed")
	}
	if approvals.consume(issue(), reopened, "accept/current", now) {
		t.Fatal("a grant must not follow a reopened session")
	}
	if approvals.consume(issue(), current, "accept/current", now.Add(30*time.Second)) {
		t.Fatal("an expired grant was accepted")
	}
}

func TestIsolatedApprovalChannelRoles(t *testing.T) {
	root := t.TempDir()
	d := &Daemon{agent: &AgentChannel{Root: root}}
	send := func(agent bool, name string, payload any) Response {
		t.Helper()
		client, server := net.Pipe()
		defer client.Close()
		if err := client.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		go d.serveChannel(server, agent)
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(client).Encode(Request{V: ProtocolVersion, Event: name, Payload: b}); err != nil {
			t.Fatal(err)
		}
		var resp Response
		if err := json.NewDecoder(bufio.NewReader(client)).Decode(&resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for _, event := range []string{"Command", "PrepareApproval", "ApplyApproval", "Shutdown"} {
		if resp := send(true, event, nil); resp.Error == "" {
			t.Fatalf("agent channel allowed %s", event)
		}
	}
	if resp := send(false, "PreToolUse", map[string]string{"cwd": root}); resp.Error == "" {
		t.Fatal("control channel accepted agent telemetry")
	}
	if resp := send(false, "Command", CommandInput{Name: "keep"}); resp.Error == "" {
		t.Fatal("control channel allowed a mutating command without a grant")
	}
	if resp := send(true, "PreToolUse", map[string]string{"cwd": t.TempDir()}); resp.Error == "" {
		t.Fatal("agent channel accepted a different workspace")
	}
	if resp := send(true, "Ping", nil); resp.Error != "" || resp.Text != "pong" {
		t.Fatalf("hook handshake failed: %+v", resp)
	}
}
