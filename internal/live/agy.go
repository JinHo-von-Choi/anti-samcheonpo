package live

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// Antigravity CLI (agy) hooks: named hook groups in ~/.gemini/config/hooks.json,
// camelCase payloads and no prompt event. A turn starts with the
// first PreInvocation; tool results and the user's request are read from the
// conversation transcript, because PostToolUse carries no output or exit code.
// agy appends a shell result to the transcript only after the PostToolUse
// hooks return, so a shell PostToolUse is held and resolved at the
// conversation's next event.
type agyPayload struct {
	ConversationID string   `json:"conversationId"`
	ModelName      string   `json:"modelName"`
	WorkspacePaths []string `json:"workspacePaths"`
	TranscriptPath string   `json:"transcriptPath"`
	StepIdx        *int     `json:"stepIdx"`
	InvocationNum  *int     `json:"invocationNum"`
	ToolCall       struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
	Error             string `json:"error"`
	TerminationReason string `json:"terminationReason"`
	FullyIdle         *bool  `json:"fullyIdle"`
}

func agyIn(name string, raw json.RawMessage) ([]string, []HookInput, error) {
	var a agyPayload
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, nil, err
	}
	base := HookInput{SessionID: a.ConversationID}
	if len(a.WorkspacePaths) > 0 {
		base.Cwd = a.WorkspacePaths[0]
	}
	step := -1
	if a.StepIdx != nil {
		step = *a.StepIdx
	}
	id := "agy-" + a.ConversationID + "-" + strconv.Itoa(step)
	switch name {
	case "SessionStart":
		agyHeld.Lock()
		delete(agyHeld.m, a.ConversationID)
		agyHeld.Unlock()
		base.Model = a.ModelName
		return []string{"SessionStart"}, []HookInput{base}, nil
	case "PreInvocation":
		evs, ins := agyFlush(a.ConversationID, true)
		if a.InvocationNum != nil && *a.InvocationNum == 0 {
			b := base
			b.Prompt = agyUserRequest(a.TranscriptPath)
			return append(evs, "UserPromptSubmit"), append(ins, b), nil
		}
		// later model calls of the same turn: record the previous calls'
		// usage, then hand over pending advice
		uevs, uins := agyUsage(base, a.TranscriptPath, a.ModelName)
		return append(append(evs, uevs...), "Inject"), append(append(ins, uins...), base), nil
	case "PreToolUse":
		evs, ins := agyFlush(a.ConversationID, false)
		b := base
		b.ToolName, b.ToolUseID, b.ToolInput = agyTool(a.ToolCall.Name), id, agyInput(a.ToolCall.Name, a.ToolCall.Args)
		return append(evs, "PreToolUse"), append(ins, b), nil
	case "PostToolUse":
		b := base
		b.ToolName, b.ToolUseID, b.ToolInput = agyTool(a.ToolCall.Name), id, agyInput(a.ToolCall.Name, a.ToolCall.Args)
		if a.Error != "" {
			b.Error = a.Error
			b.ResultObservation = &event.ResultObservation{Source: "inline_hook_error"}
			evs, ins := agyFlush(a.ConversationID, false)
			return append(evs, "PostToolUseFailure"), append(ins, b), nil
		}
		// the result is written after this hook returns: it is read at the
		// next event
		if step < 0 {
			b.ResultObservation = &event.ResultObservation{Source: "transcript_missing"}
			return []string{"PostToolUse"}, []HookInput{b}, nil
		}
		if !agyHold(a.ConversationID, agyPost{in: b, transcript: a.TranscriptPath, step: step, at: time.Now()}) {
			b.ResultObservation = &event.ResultObservation{Source: "transcript_missing"}
			return []string{"PostToolUse"}, []HookInput{b}, nil
		}
		if b.ToolName != "Bash" {
			evs, ins := agyFlush(a.ConversationID, false)
			return evs, ins, nil
		}
		return nil, nil, nil
	case "Stop":
		// A Stop while background work is active is not a completion checkpoint.
		// Preserve pending transcript results until a later event can resolve them.
		if a.FullyIdle != nil && !*a.FullyIdle {
			evs, ins := agyFlush(a.ConversationID, false)
			return evs, ins, nil
		}
		evs, ins := agyFlush(a.ConversationID, true)
		uevs, uins := agyUsage(base, a.TranscriptPath, a.ModelName)
		return append(append(evs, uevs...), "Stop"), append(append(ins, uins...), base), nil
	}
	return nil, nil, nil
}

type agyPost struct {
	in         HookInput
	transcript string
	step       int
	at         time.Time
	reported   bool
	complete   bool
	scanned    bool
}

type agyConversation struct {
	mu      sync.Mutex
	users   int // protected by agyHeld
	pending []agyPost
	cursors map[string]*agyTranscriptCursor
}

var agyHeld = struct {
	sync.Mutex
	m map[string]*agyConversation
}{m: map[string]*agyConversation{}}

const agyResultTTL = 15 * time.Minute

func agyHold(conv string, p agyPost) bool {
	agyHeld.Lock()
	c := agyHeld.m[conv]
	if c == nil && len(agyHeld.m) >= 512 {
		for id, candidate := range agyHeld.m {
			if candidate.users != 0 {
				continue
			}
			expired := true
			for _, post := range candidate.pending {
				if !post.reported || p.at.Sub(post.at) <= agyResultTTL {
					expired = false
					break
				}
			}
			if expired {
				delete(agyHeld.m, id)
			}
		}
		if len(agyHeld.m) >= 512 {
			agyHeld.Unlock()
			return false
		}
	}
	if c == nil {
		c = &agyConversation{cursors: map[string]*agyTranscriptCursor{}}
		agyHeld.m[conv] = c
	}
	c.users++
	agyHeld.Unlock()
	c.mu.Lock()
	defer agyRelease(c)
	held := c.pending
	for _, item := range held {
		if item.step == p.step && (!item.reported || p.at.Sub(item.at) <= agyResultTTL) {
			return true
		}
	}
	if len(held) == 64 {
		if !held[0].reported {
			return false
		}
		held = append(held[:0], held[1:]...)
	}
	c.pending = append(held, p)
	return true
}

func agyRelease(c *agyConversation) {
	c.mu.Unlock()
	agyHeld.Lock()
	c.users--
	agyHeld.Unlock()
}

// agyFlush releases held shell results whose transcript line exists, in
// order. With final set (a model call or stop, which agy sends only after
// writing the results) the rest are released with an unknown exit code.
func agyFlush(conv string, final bool) ([]string, []HookInput) {
	agyHeld.Lock()
	c := agyHeld.m[conv]
	if c == nil {
		agyHeld.Unlock()
		return nil, nil
	}
	c.users++
	agyHeld.Unlock()
	c.mu.Lock()
	defer agyRelease(c)
	var evs []string
	var ins []HookInput
	held := c.pending
	pending := held[:0]
	now := time.Now()
	stepsByPath := map[string]map[int]bool{}
	for _, p := range held {
		if p.complete || p.transcript == "" {
			continue
		}
		cursor := c.cursors[p.transcript]
		if cursor == nil || !p.scanned && cursor.offset > 0 && p.step <= cursor.maxStep {
			c.cursors[p.transcript] = &agyTranscriptCursor{}
		}
		steps := stepsByPath[p.transcript]
		if steps == nil {
			steps = map[int]bool{}
			stepsByPath[p.transcript] = steps
		}
		steps[p.step] = p.in.ToolName == "Bash"
	}
	results := make(map[string]map[int]agyResult, len(stepsByPath))
	for path, steps := range stepsByPath {
		results[path] = c.cursors[path].scan(path, steps)
	}
	for _, p := range held {
		expired := now.Sub(p.at) > agyResultTTL
		if p.complete {
			if !expired {
				pending = append(pending, p)
			}
			continue
		}
		p.scanned = true
		r := results[p.transcript][p.step]
		observed := r.exited || p.in.ToolName != "Bash" && r.output != ""
		cursor := c.cursors[p.transcript]
		retain := !expired || cursor != nil && cursor.more
		if !observed && ((!final && !expired) || p.reported) {
			if retain {
				pending = append(pending, p)
			}
			continue
		}
		b := p.in
		source := "transcript_missing"
		if observed {
			source = "transcript"
		}
		b.ResultObservation = &event.ResultObservation{Source: source, DelayMS: now.Sub(p.at).Milliseconds()}
		b.ToolResponse, _ = json.Marshal(map[string]string{"stdout": r.output})
		if r.exited && r.exitCode != 0 {
			b.Error = "Exit code " + strconv.Itoa(r.exitCode) + "\n" + r.output
			evs = append(evs, "PostToolUseFailure")
		} else {
			evs = append(evs, "PostToolUse")
		}
		ins = append(ins, b)
		p.reported, p.complete = true, observed
		if retain || observed {
			if expired {
				p.at = now
			}
			pending = append(pending, p)
		}
	}
	clear(held[len(pending):])
	c.pending = pending
	// Keep a cursor while any retained result belongs to its transcript.
	activePaths := map[string]bool{}
	for _, p := range pending {
		activePaths[p.transcript] = true
	}
	for path := range c.cursors {
		if !activePaths[path] {
			delete(c.cursors, path)
		}
	}
	agyHeld.Lock()
	current := agyHeld.m[conv] == c
	agyHeld.Unlock()
	if !current {
		return nil, nil
	}
	return evs, ins
}

// agyInput maps Antigravity tool arguments to the Claude tool input fields.
func agyInput(name string, args map[string]any) json.RawMessage {
	// first returns the first argument present under one of the names: agy
	// 1.3 and 1.4 name the same fields differently (TargetFile, Path).
	first := func(keys ...string) string {
		for _, k := range keys {
			if v, _ := args[k].(string); v != "" {
				return v
			}
		}
		return ""
	}
	var m map[string]any
	switch strings.ToLower(name) {
	case "run_command", "run_terminal_command":
		m = map[string]any{"command": first("CommandLine", "Command"), "workdir": first("Cwd", "Workdir")}
	case "write_to_file", "create_file", "write_file":
		m = map[string]any{"file_path": first("TargetFile", "Path"), "content": first("CodeContent", "Content")}
	case "view_file", "read_file":
		m = map[string]any{"file_path": first("AbsolutePath", "TargetFile", "Path")}
	case "replace_file_content", "multi_replace_file_content", "edit_file":
		m = map[string]any{"file_path": first("TargetFile", "Path")}
		if target, repl := first("Target", "TargetContent"), first("Replacement", "ReplacementContent"); target != "" {
			// agy 1.4 states one replacement; it is the edit's text
			m["old_string"], m["new_string"] = target, repl
		}
		// multi-chunk replacements are not reproduced exactly; the path is
		// enough for scope and repeat decisions
	default:
		b, _ := json.Marshal(args)
		return b
	}
	b, _ := json.Marshal(m)
	return b
}

var (
	agyExitRe  = regexp.MustCompile(`(?s)exited with code (-?\d+)\.?\s*(.*)$`)
	agyLabelRe = regexp.MustCompile(`(?m)^(?:Output|Stdout|Stderr):[ \t]*\n?`)
)

// agyStepResult reads a tool result from the transcript line whose
// step_index equals the hook's stepIdx.
func agyStepResult(path string, step int) (out string, code int, known bool) {
	if path == "" || step < 0 {
		return "", 0, false
	}
	r := agyStepResults(path, map[int]bool{step: true})[step]
	return r.output, r.exitCode, r.exited
}

type agyResult struct {
	output   string
	exitCode int
	exited   bool
}

func agyStepResults(path string, steps map[int]bool) map[int]agyResult {
	var cursor agyTranscriptCursor
	return cursor.scan(path, steps)
}

type agyTranscriptCursor struct {
	info    os.FileInfo
	offset  int64
	maxStep int
	more    bool
}

func (c *agyTranscriptCursor) scan(path string, steps map[int]bool) map[int]agyResult {
	c.more = false
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if c.info == nil || !os.SameFile(c.info, info) || c.offset > info.Size() ||
		info.Size() == c.info.Size() && !info.ModTime().Equal(c.info.ModTime()) {
		c.offset, c.maxStep = 0, 0
	}
	c.info = info
	if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
		return nil
	}
	reader := bufio.NewReaderSize(f, 64<<10)
	results := make(map[int]agyResult, len(steps))
	remaining := len(steps)
	start := c.offset
	for c.offset-start < 8<<20 {
		line, err := readSocketLine(reader, 16<<20)
		if err != nil && (err != io.EOF || !json.Valid(line)) {
			break // retain any unterminated tail for the next append
		}
		if err == nil {
			c.offset += int64(len(line))
		}
		var l struct {
			Step    json.Number `json:"step_index"` // a string in agy 1.3
			Content string      `json:"content"`
		}
		if json.Unmarshal(line, &l) != nil {
			continue
		}
		step, stepErr := strconv.Atoi(l.Step.String())
		if stepErr == nil {
			c.maxStep = max(c.maxStep, step)
		}
		requiresExit, wanted := steps[step]
		if stepErr != nil || !wanted {
			continue
		}
		prev, exists := results[step]
		if exists && (prev.exited || !requiresExit) {
			continue
		}
		r := agyResult{output: strings.TrimSpace(l.Content)}
		if m := agyExitRe.FindStringSubmatch(l.Content); m != nil {
			if code, err := strconv.Atoi(m[1]); err == nil {
				r.exitCode, r.exited = code, true
				r.output = strings.TrimSpace(agyLabelRe.ReplaceAllString(strings.ReplaceAll(m[2], "\r", ""), ""))
			}
		}
		if !exists || r.exited {
			results[step] = r
		}
		if r.exited || !requiresExit {
			remaining--
		}
		if remaining == 0 || err == io.EOF {
			break
		}
	}
	c.more = c.offset-start >= 8<<20 && c.offset < info.Size()
	return results
}

// agyUsage turns the token counts of the transcript's model responses into
// Usage events. The daemon keeps per-message totals, so reporting a
// response again adds nothing.
func agyUsage(base HookInput, path, model string) ([]string, []HookInput) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	var evs []string
	var ins []HookInput
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var l struct {
			Step      json.Number `json:"step_index"`
			Type      string      `json:"type"`
			In        json.Number `json:"input_tokens"`
			Out       json.Number `json:"output_tokens"`
			CacheRead json.Number `json:"cache_read_tokens"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Type != "PLANNER_RESPONSE" {
			continue
		}
		in, _ := l.In.Int64()
		out, _ := l.Out.Int64()
		cache, _ := l.CacheRead.Int64()
		if in+out == 0 {
			continue
		}
		// Gemini counts cached prompt tokens inside the input count
		if cache <= in {
			in -= cache
		}
		u, _ := json.Marshal(map[string]int64{"input_tokens": in, "output_tokens": out, "cache_read_input_tokens": cache})
		b := base
		b.MessageID, b.Model = "agy-"+base.SessionID+"-"+l.Step.String(), model
		if json.Unmarshal([]byte(`{"usage":`+string(u)+`}`), &b) != nil {
			continue
		}
		evs, ins = append(evs, "Usage"), append(ins, b)
	}
	return evs, ins
}

var agyRequestRe = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)

// agyUserRequest returns the latest user request in the transcript.
func agyUserRequest(path string) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	last := ""
	for sc.Scan() {
		var l struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Type != "USER_INPUT" {
			continue
		}
		last = l.Content
		if m := agyRequestRe.FindStringSubmatch(l.Content); m != nil {
			last = m[1]
		}
	}
	return last
}

// agyOut maps a Claude-dialect answer to agy's: nothing printed means the
// call proceeds through agy's own permission flow ("allow" would skip it).
func agyOut(event, claudeEvent string, m map[string]any) map[string]any {
	hs, _ := m["hookSpecificOutput"].(map[string]any)
	r := map[string]any{}
	switch claudeEvent {
	case "PreToolUse":
		if hs != nil && hs["permissionDecision"] == "deny" {
			r["decision"] = "deny"
			r["reason"] = hs["permissionDecisionReason"]
		}
	case "UserPromptSubmit", "Inject":
		if hs != nil {
			if c, ok := hs["additionalContext"].(string); ok && c != "" {
				r["injectSteps"] = []map[string]string{{"ephemeralMessage": c}}
			}
		}
	case "Stop":
		if m["decision"] == "block" {
			r["decision"] = "continue"
			r["reason"] = m["reason"]
		}
	}
	return r
}
