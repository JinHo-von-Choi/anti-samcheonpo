package live

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func TestAgyLateFailureUpdatesVerificationWithoutRecounting(t *testing.T) {
	s, _ := reliabilitySession(t)
	in := HookInput{ToolUseID: "late-check", ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"pytest -q"}`)}
	s.onPreTool(in)
	in.ResultObservation = &event.ResultObservation{Source: "transcript_missing"}
	s.onPostTool(in, false)
	in.ResultObservation = &event.ResultObservation{Source: "transcript"}
	in.Error = "Exit code 1\nFAILED tests/test_a.py::test_a"
	s.onPostTool(in, true)
	s.onPostTool(in, true)
	s.enqueue(&event.Event{Kind: event.KindMessage, TS: time.Now()}, time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := 0
	for _, ev := range s.eng.St.Events {
		if ev.CallID == in.ToolUseID {
			calls++
		}
	}
	if calls != 1 || !s.eng.St.LastVerifyFailing() {
		t.Fatalf("late check: calls=%d failed=%t", calls, s.eng.St.LastVerifyFailing())
	}
}

func TestAgyLateResultReplacesMissingObservationOnce(t *testing.T) {
	const conv = "agy-delayed-observation"
	defer func() {
		agyHeld.Lock()
		delete(agyHeld.m, conv)
		agyHeld.Unlock()
	}()
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	pending := agyPost{in: HookInput{ToolName: "Bash", ToolUseID: "step-8"},
		transcript: path, step: 8, at: time.Now().Add(-time.Second)}
	agyHold(conv, pending)
	agyHold(conv, pending)
	if names, _ := agyFlush(conv, false); len(names) != 0 {
		t.Fatalf("early result: %v", names)
	}
	names, hooks := agyFlush(conv, true)
	if len(names) != 1 || hooks[0].ResultObservation.Source != "transcript_missing" {
		t.Fatalf("expected one missing result: %v %+v", names, hooks)
	}
	if err := os.WriteFile(path, []byte("{\"step_index\":8,\"content\":\"exited with code 5.\\nfailed\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, hooks = agyFlush(conv, false)
	if len(names) != 1 || names[0] != "PostToolUseFailure" || hooks[0].ToolUseID != "step-8" ||
		hooks[0].ResultObservation.Source != "transcript" || hooks[0].ResultObservation.DelayMS < 1000 {
		t.Fatalf("lost late result: %v %+v", names, hooks)
	}
	agyHold(conv, pending)
	if names, _ := agyFlush(conv, true); len(names) != 0 {
		t.Fatalf("late result replayed: %v", names)
	}
}

func TestAgyExpiredResultIsReadBeforeEviction(t *testing.T) {
	const conv = "agy-expired-result"
	defer func() {
		agyHeld.Lock()
		delete(agyHeld.m, conv)
		agyHeld.Unlock()
	}()
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	// Scan once while the transcript has no terminal results, then append
	// a result and age both registrations beyond the retention window.
	if err := os.WriteFile(path, []byte("{\"step_index\":6,\"content\":\"running\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, step := range []int{6, 7} {
		if !agyHold(conv, agyPost{in: HookInput{ToolName: "Bash"}, transcript: path, step: step, at: now}) {
			t.Fatal("could not register shell call")
		}
	}
	if names, _ := agyFlush(conv, false); len(names) != 0 {
		t.Fatalf("partial output reported terminal: %v", names)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString("{\"step_index\":6,\"content\":\"exited with code 4\"}\n")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	agyHeld.Lock()
	entry := agyHeld.m[conv]
	agyHeld.Unlock()
	entry.mu.Lock()
	for i := range entry.pending {
		entry.pending[i].at = now.Add(-agyResultTTL - time.Second)
	}
	entry.mu.Unlock()
	names, result := agyFlush(conv, false)
	if len(names) != 2 || names[0] != "PostToolUseFailure" || result[0].ResultObservation.Source != "transcript" ||
		result[1].ResultObservation.Source != "transcript_missing" {
		t.Fatalf("expired results: %v %v", names, result)
	}
}

func TestAgySessionStartAndActiveBackgroundStop(t *testing.T) {
	raw := json.RawMessage(`{"conversationId":"agy-lifecycle","workspacePaths":["/w/proj"],"modelName":"configured-model"}`)
	names, ins, err := agyIn("SessionStart", raw)
	if err != nil || len(names) != 1 || names[0] != "SessionStart" || ins[0].SessionID != "agy-lifecycle" || ins[0].Model != "configured-model" {
		t.Fatalf("start: %v %+v %v", names, ins, err)
	}
	post := json.RawMessage(`{"conversationId":"agy-lifecycle","workspacePaths":["/w/proj"],"stepIdx":2,"toolCall":{"name":"run_command","args":{"CommandLine":"sleep 30"}}}`)
	if _, _, err := agyIn("PostToolUse", post); err != nil {
		t.Fatal(err)
	}
	names, _, err = agyIn("Stop", json.RawMessage(`{"conversationId":"agy-lifecycle","workspacePaths":["/w/proj"],"terminationReason":"model_stop","fullyIdle":false}`))
	if err != nil || len(names) != 0 {
		t.Fatalf("active background became completion checkpoint: %v %v", names, err)
	}
	agyHeld.Lock()
	conv := agyHeld.m["agy-lifecycle"]
	agyHeld.Unlock()
	conv.mu.Lock()
	pending := len(conv.pending)
	conv.mu.Unlock()
	if pending != 1 {
		t.Fatal("pending result discarded")
	}
	names, ins, err = agyIn("Stop", json.RawMessage(`{"conversationId":"agy-lifecycle","workspacePaths":["/w/proj"],"terminationReason":"model_stop","fullyIdle":true}`))
	if err != nil || len(names) != 2 || names[0] != "PostToolUse" || names[1] != "Stop" || ins[0].Error != "" {
		t.Fatalf("idle checkpoint: %v %+v %v", names, ins, err)
	}
}

func TestAgyCurrentWriteFileTracksPath(t *testing.T) {
	names, ins, err := agyIn("PreToolUse", json.RawMessage(`{"conversationId":"agy-write","workspacePaths":["/w/proj"],"stepIdx":2,"toolCall":{"name":"write_file","args":{"Path":"/w/proj/result.txt","Content":"ok"}}}`))
	if err != nil || len(names) != 1 || names[0] != "PreToolUse" || ins[0].ToolName != "Write" {
		t.Fatalf("%v %+v %v", names, ins, err)
	}
	var input map[string]string
	if err := json.Unmarshal(ins[0].ToolInput, &input); err != nil || input["file_path"] != "/w/proj/result.txt" || input["content"] != "ok" {
		t.Fatalf("write tracking lost: %s", ins[0].ToolInput)
	}
}

// Real asynchronous status contains DONE and task output but no process exit
// code. Neither starting the task nor reading its status proves a check passed.
func TestAgyBackgroundStatusDoesNotInventExitCode(t *testing.T) {
	transcript := "../../testdata/hooks/agy/1.4.12/background-transcript.jsonl"
	for _, step := range []int{3, 6} {
		out, _, known := agyStepResult(transcript, step)
		if out == "" || known {
			t.Fatalf("step %d became exit evidence: %q known=%v", step, out, known)
		}
	}
}
