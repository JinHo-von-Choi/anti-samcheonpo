package live

import (
	"encoding/json"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// A read-only transport poll belongs to the original process. Input sent to
// the process is a separate action and must still pass the normal tool gates.
func codexPollID(in HookInput) string {
	if in.ToolName != "write_stdin" && in.ToolName != "functions.write_stdin" {
		return ""
	}
	var args struct {
		Session json.Number `json:"session_id"`
		Chars   string      `json:"chars"`
	}
	if json.Unmarshal(in.ToolInput, &args) != nil || args.Chars != "" {
		return ""
	}
	return args.Session.String()
}

func (s *Session) trackCodexProcess(ev *event.Event) {
	if ev.Execution == nil || ev.Execution.State != "running" || ev.Execution.ProcessID == "" {
		return
	}
	if s.codexRunning == nil {
		s.codexRunning = make(map[string]*event.Event)
	}
	s.codexRunning[ev.Execution.ProcessID] = ev
}

func (s *Session) finishCodexProcess(ev *event.Event, previous string) {
	if previous == "" || ev.Execution == nil || ev.Execution.State != "exited" {
		return
	}
	if s.codexRunning[previous] == ev {
		delete(s.codexRunning, previous)
	}
	ev.Execution.ProcessID = previous
}

// A late completion updates evidence at its original sequence. Replaying
// Observe would duplicate cost, progress and interventions.
func (s *Session) updateCodexResult(ev *event.Event) {
	s.trackCodexProcess(ev)
	if ev.Verification != nil {
		s.refreshCheckState(ev, ev.Verification)
		s.eng.ResolveCheck(ev)
		s.notePass(ev)
	}
	s.persistEvent(ev)
}

func codexProcessID(ev *event.Event) string {
	if ev.Execution != nil {
		return ev.Execution.ProcessID
	}
	return ""
}
