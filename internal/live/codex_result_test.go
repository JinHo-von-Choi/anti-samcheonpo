package live

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/claude"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/codex"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func TestCodexExitRequiresExplicitEvidence(t *testing.T) {
	s := &Session{}
	ev := &event.Event{Tool: event.ToolShell, CallID: "cmd"}
	s.codexExit(ev)
	if ev.ExitCode != nil {
		t.Fatal("unknown exit became success")
	}
	ev.ExitCode = intPtr(1)
	ev.IsError = true
	s.codexExit(ev)
	if *ev.ExitCode != 1 || !ev.IsError {
		t.Fatal("explicit failure overwritten")
	}
	s.cx = &codex.Tracker{Exits: map[string]int{"cmd": 0}}
	s.codexExit(ev)
	if ev.ExitCode == nil || *ev.ExitCode != 0 || ev.IsError || ev.Execution.ExitSource != "rollout" {
		t.Fatalf("late completion missing: %+v", ev)
	}
}

func TestEarlyCodexExitReleasesRunningProcess(t *testing.T) {
	s := &Session{cx: &codex.Tracker{Exits: map[string]int{"cmd": 0}}}
	ev := &event.Event{Tool: event.ToolShell, CallID: "cmd"}
	codex.ApplyResponse(ev, json.RawMessage(`{"session_id":17}`))
	s.trackCodexProcess(ev)
	s.codexExit(ev)
	s.codexExit(ev)
	if s.codexRunning["17"] != nil || ev.Background || ev.Execution.State != "exited" || ev.Execution.ProcessID != "17" {
		t.Fatalf("early exit lost the process ID or left a running process: %+v", ev.Execution)
	}
}

func TestLateCodexExitUpdatesLedgerWithoutNewObservation(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.Agent = "codex"
	s.ID = "codex-late-result"
	s.parser.Session.ID = s.ID
	s.parser.Session.Agent = "codex"
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.cx = codex.NewTracker(path)
	ev := &event.Event{Kind: event.KindTool, Tool: event.ToolShell, CallID: "late", TS: time.Now(), ResultObserved: true, Execution: &event.Execution{State: "running", CallID: "late"}}
	s.parser.AddEvent(ev)
	s.byTool[ev.CallID] = ev
	s.codexPosted = map[string]bool{ev.CallID: true}
	s.enqueue(ev, time.Second)
	s.mu.Lock()
	before := len(s.eng.St.Events)
	s.mu.Unlock()
	if err := os.WriteFile(path, []byte(`{"type":"turn_context","payload":{"model":"gpt-6-astra"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"late","exit_code":7}}}
`), 0600); err != nil {
		t.Fatal(err)
	}
	s.pollCodex()
	s.mu.Lock()
	if len(s.eng.St.Events) != before || s.parser.Session.Model != "gpt-6-astra" {
		t.Fatal("late result duplicated observation or lost model")
	}
	s.mu.Unlock()
	stored, err := s.db.EventsOf(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].ExitCode == nil || *stored[0].ExitCode != 7 || stored[0].Execution.ExitSource != "rollout" {
		t.Fatalf("late result not persisted: %+v", stored)
	}
	s.onPostTool(HookInput{ToolUseID: "late", ToolResponse: json.RawMessage(`"transport complete"`)}, false)
	if ev.ExitCode == nil || *ev.ExitCode != 7 {
		t.Fatal("duplicate transport erased failure")
	}
}

func TestLateCodexVerificationUsesOriginalCall(t *testing.T) {
	for _, source := range []string{"rollout", "post", "poll"} {
		t.Run(source, func(t *testing.T) {
			s, _ := reliabilitySession(t)
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			s.Agent = "codex"
			s.ID = "codex-late-pass"
			s.parser.Session.ID = s.ID
			s.parser.Session.Agent = s.Agent
			s.cx = codex.NewTracker(path)
			edit := &event.Event{Kind: event.KindTool, Tool: event.ToolEdit, Category: event.CatProduce, Paths: []string{"pkg/main.go"}, TS: time.Now(), ResultObserved: true}
			s.parser.AddEvent(edit)
			s.enqueue(edit, time.Second)
			run := s.buildTool(HookInput{ToolName: "Bash", ToolUseID: "run", ToolInput: json.RawMessage(`{"command":"go test ./pkg"}`)})
			s.byTool[run.CallID] = run
			s.codexPosted = map[string]bool{run.CallID: true}
			codex.ApplyResponse(run, json.RawMessage(`{"session_id":42}`))
			s.enqueue(run, time.Second)
			if run.Verification == nil || run.Verification.State != "pending" || s.eng.VerifiedSince(edit.Seq) {
				t.Fatalf("running check: %+v", run.Verification)
			}
			n := len(s.eng.St.Events)
			switch source {
			case "rollout":
				if err := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"run","exit_code":0}}}`+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				s.pollCodexMode(true)
			case "post":
				s.onPostTool(HookInput{ToolUseID: "run", ToolResponse: json.RawMessage(`{"exit_code":0}`)}, false)
			case "poll":
				in := HookInput{ToolName: "write_stdin", ToolUseID: "poll", ToolInput: json.RawMessage(`{"session_id":42,"chars":""}`), ToolResponse: json.RawMessage(`{"exit_code":0}`)}
				s.onPreTool(in)
				s.onPostTool(in, false)
			}
			s.pollCodex()
			if !s.eng.VerifiedSince(edit.Seq) || run.Verification.State != "passed" || len(s.eng.St.Events) != n {
				t.Fatalf("completed call still held or counted twice: %+v, events %d -> %d", run.Verification, n, len(s.eng.St.Events))
			}
			got, err := s.db.EventsOf(s.ID)
			if err != nil || len(got) != n || got[len(got)-1].Verification == nil || got[len(got)-1].Verification.State != "passed" {
				t.Fatalf("stored result: %v %d", err, len(got))
			}
			edit2 := &event.Event{Kind: event.KindTool, Tool: event.ToolEdit, Category: event.CatProduce, Paths: []string{"pkg/main.go"}, TS: time.Now(), ResultObserved: true}
			s.parser.AddEvent(edit2)
			s.enqueue(edit2, time.Second)
			if s.eng.VerifiedSince(edit.Seq) {
				t.Fatal("late result covered a new edit")
			}
		})
	}
}

func TestCodexHookCommandDirectory(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.Agent = "codex"
	for _, name := range []string{"exec_command", "functions.exec_command"} {
		ev := s.buildTool(HookInput{ToolName: name, ToolUseID: name, ToolInput: json.RawMessage(`{"cmd":"go test ./...","workdir":"pkg"}`)})
		if ev.Tool != event.ToolShell || ev.Category != event.CatVerify || ev.Dir != "pkg" {
			t.Errorf("tool=%q category=%q directory=%q", ev.Tool, ev.Category, ev.Dir)
		}
	}
}

func TestLateEmptyCheckCannotReplaceEvidence(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.Agent = "codex"
	s.ID = "empty-check"
	s.parser.Session.ID = s.ID
	s.parser.Session.Agent = s.Agent
	ev := s.buildTool(HookInput{ToolName: "exec_command", ToolUseID: "empty", ToolInput: json.RawMessage(`{"cmd":"go test ./..."}`)})
	s.byTool[ev.CallID] = ev
	s.codexPosted = map[string]bool{ev.CallID: true}
	codex.ApplyResponse(ev, json.RawMessage(`{"session_id":17}`))
	s.observeVerification(ev)
	s.onPostTool(HookInput{ToolUseID: ev.CallID, ToolResponse: json.RawMessage(`{"exit_code":0,"output":"ok pkg [no tests to run]"}`)}, false)
	if ev.Verification == nil || ev.Verification.State != "empty_run" {
		t.Fatalf("empty run %+v", ev.Verification)
	}
}

func BenchmarkIdleCodexSession(b *testing.B) {
	path := filepath.Join(b.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		b.Fatal(err)
	}
	for _, n := range []int{1, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := &Session{cx: codex.NewTracker(path), parser: claude.NewParser(path), byTool: make(map[string]*event.Event, n)}
			for i := range n {
				id := fmt.Sprint(i)
				s.byTool[id] = &event.Event{Tool: event.ToolShell, CallID: id}
			}
			b.ReportAllocs()
			for b.Loop() {
				s.pollCodex()
			}
		})
	}
}

func TestKnownResultDoesNotReuseSupersededPass(t *testing.T) {
	s, _ := reliabilitySession(t)
	r := s.buildTool(HookInput{ToolName: "Bash", ToolUseID: "run", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)})
	r.ExitCode = intPtr(0)
	s.observeVerification(r)
	s.notePass(r)
	key := s.checkKey(r)
	if key == "" || !s.passes[key].passed {
		t.Fatal("missing initial pass")
	}
	later := *r
	later.Dir = "other"
	if s.checkKey(&later) == key {
		t.Fatal("reused across directories")
	}
	later.Dir = r.Dir
	later.Seq++
	later.ExitCode = intPtr(1)
	s.observeVerification(&later)
	s.notePass(&later)
	s.notePass(r)
	if s.passes[key].passed {
		t.Fatal("an older completion masked a failure")
	}
}
