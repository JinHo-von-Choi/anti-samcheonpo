package live

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// todoItem is one entry of the to-do list the agent keeps (Claude Code
// TodoWrite, Codex update_plan). Only the text and the state are kept, in
// memory.
type todoItem struct {
	text string
	done bool
}

// setTodos keeps a to-do list read from a recorded call. Called with s.mu
// held.
func (s *Session) setTodos(todos []event.Todo) {
	s.todos = s.todos[:0]
	for _, t := range todos {
		s.todos = append(s.todos, todoItem{text: t.Text, done: t.Done})
	}
	s.todoRequest = s.userPrompts
}

// noteTodos keeps the latest to-do list a tool call sets. Called with s.mu
// held.
func (s *Session) noteTodos(in HookInput) {
	if len(in.ToolInput) == 0 {
		return
	}
	switch in.ToolName {
	case "TodoWrite":
		var v struct {
			Todos []struct {
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"todos"`
		}
		if json.Unmarshal(in.ToolInput, &v) != nil {
			return
		}
		s.todos = s.todos[:0]
		for _, t := range v.Todos {
			s.todos = append(s.todos, todoItem{text: t.Content, done: t.Status == "completed"})
		}
		s.todoRequest = s.userPrompts
	case "update_plan":
		var v struct {
			Plan []struct {
				Step   string `json:"step"`
				Status string `json:"status"`
			} `json:"plan"`
		}
		if json.Unmarshal(in.ToolInput, &v) != nil {
			return
		}
		s.todos = s.todos[:0]
		for _, t := range v.Plan {
			s.todos = append(s.todos, todoItem{text: t.Step, done: t.Status == "completed"})
		}
		s.todoRequest = s.userPrompts
	}
}

// openTodos returns the unfinished items of the to-do list set during the
// current request.
func (s *Session) openTodos() (open []string, total int) {
	if s.todoRequest == 0 || s.todoRequest != s.userPrompts {
		return nil, 0
	}
	for _, t := range s.todos {
		if !t.done {
			open = append(open, t.text)
		}
	}
	return open, len(s.todos)
}

// statusLine is the state of the current request as the record shows it,
// for the user at the end of a turn: the to-do list, the results asked for
// and not seen, and the last check after the last change. It reads none of
// the agent's answer. It is "" when the record holds nothing to show.
// Called with s.mu held.
func (s *Session) statusLine() string {
	var parts []string
	if open, total := s.openTodos(); total > 0 {
		p := fmt.Sprintf(s.pick("할 일 %d/%d 완료", "to-do %d/%d done"), total-len(open), total)
		if len(open) > 0 {
			p += s.pick(" · 남은 것: ", " · left: ") + listShort(open, 3)
		}
		parts = append(parts, p)
	}
	var owed []string
	for _, d := range s.book.Owed() {
		owed = append(owed, s.itemText(d.Action, d.Target))
	}
	if len(owed) > 0 {
		parts = append(parts, s.pick("요청한 결과물 아직 없음: ", "asked for and not seen: ")+listShort(owed, 3))
	}
	if write := s.eng.St.LastProductionWrite(); write > s.lastRequestSeq && s.userPrompts > 0 {
		parts = append(parts, s.pick("마지막 변경 뒤 검사: ", "check after the last change: ")+s.checkState(write))
	}
	if len(s.demotionNote) > 0 {
		parts = append(parts, s.demotionNote...)
		s.demotionNote = nil
	}
	if len(parts) == 0 {
		return ""
	}
	return s.pick("[삼천포] ", "[samcheonpo] ") + strings.Join(parts, " · ")
}

// checkState names the last check after write: passed, failed, unfinished
// or none.
func (s *Session) checkState(write int64) string {
	var last *event.Event
	for _, ev := range s.eng.St.Events {
		if ev.Seq > write && ev.Kind == event.KindTool && ev.Category == event.CatVerify {
			last = ev
		}
	}
	switch {
	case last == nil && s.lastUnfinishedVerify > write:
		return s.pick("끝나지 않음", "did not finish")
	case last == nil:
		return s.pick("없음", "none")
	case !detect.ExecutedVerify(last):
		return s.pick("끝나지 않음", "did not finish")
	case *last.ExitCode == 0:
		return s.pick("통과", "passed") + " (`" + runLabel(last) + "`)"
	}
	return s.pick("실패", "failed") + " (`" + runLabel(last) + "`)"
}

func listShort(items []string, n int) string {
	out := make([]string, 0, n)
	for _, it := range items {
		if len(out) == n {
			break
		}
		r := []rune(strings.TrimSpace(it))
		if len(r) > 40 {
			r = append(r[:40], '…')
		}
		out = append(out, string(r))
	}
	s := strings.Join(out, ", ")
	if len(items) > n {
		s += fmt.Sprintf(" +%d", len(items)-n)
	}
	return s
}

func runLabel(ev *event.Event) string {
	cmd := ev.CmdNorm
	if cmd == "" {
		cmd = ev.Cmd
	}
	if r := []rune(cmd); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return cmd
}
