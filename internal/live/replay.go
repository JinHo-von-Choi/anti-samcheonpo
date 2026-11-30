package live

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/reproach"
)

// ReplayVerdict is one verdict a replayed session gave, with what the user
// wrote next. Next is kept in memory for the caller to classify; it is not
// stored.
type ReplayVerdict struct {
	Rule  string
	Level detect.Level
	Facts map[string]any
	// Turn is the user request the verdict fell in, 0 before the first.
	Turn int
	// Answer is the agent's closing text of that turn; Next is the user's
	// next message, "" when the session ended.
	Answer, Next string
}

// ReplayResult is what a replay saw: the turns, the user's messages after
// each, and the verdicts.
type ReplayResult struct {
	Turns int
	// NextMessages are the user's message after each turn, in order.
	NextMessages []string
	Compactions  int
	Verdicts     []ReplayVerdict
}

// Replay runs a recorded session through the same hook path a live session
// takes: each user message as a prompt, each tool call observed in order
// (a shell call first through the pre-tool judgments that do not need the
// host), and each closing answer as a turn end. It runs in root, an empty
// working folder, against db, a ledger of its own, so it reads nothing of
// the project and writes nothing outside them. The caller sets
// SAMCHEONPO_HOME to a folder of its own.
//
// The host is not there: nothing is delivered, a held turn end does not
// change what the agent did next, and a background run's result arrives
// only if the transcript recorded it as a call.
func Replay(sess *event.Session, root string, db *ledger.DB, prices *cost.Table) (*ReplayResult, error) {
	if err := os.WriteFile(filepath.Join(root, ".samcheonpo.yml"), []byte("notify: {desktop: false}\niron_laws: {enabled: false}\n"), 0o600); err != nil {
		return nil, err
	}
	agent := sess.Agent
	caps := adapter.Profiles["claude"].Caps
	if p, ok := adapter.Profiles[agent]; ok {
		caps = p.Caps
	}
	s, err := newSession("replay-"+sess.ID, agent, root, "", db, prices, caps)
	if err != nil {
		return nil, err
	}
	defer s.Finalize()
	copt := classify.Options{VerifyCommands: s.Cfg.VerifyCommands}
	res := &ReplayResult{}
	turnOf := map[int64]int{}
	answers := map[int]string{}
	turn := 0
	mark := func() {
		s.mu.Lock()
		for _, v := range s.eng.Verdicts {
			if _, ok := turnOf[v.Seq]; !ok {
				turnOf[v.Seq] = turn
			}
		}
		s.mu.Unlock()
	}
	for i, ev := range sess.Events {
		switch ev.Kind {
		case event.KindPrompt:
			if ev.PromptOrigin == "meta" || ev.Forced {
				continue
			}
			mark()
			if turn > 0 {
				res.NextMessages = append(res.NextMessages, ev.Text)
			}
			turn++
			res.Turns++
			s.onPrompt(HookInput{Prompt: ev.Text})
		case event.KindTool:
			classify.Initial(ev, copt)
			s.mu.Lock()
			if len(ev.Todos) > 0 {
				s.setTodos(ev.Todos)
			}
			s.parser.AddEvent(ev)
			if v := s.reproachRevertPre(ev); v != nil {
				s.deliver(s.eng.Emit(ev, []detect.Signal{*v}))
			}
			s.mu.Unlock()
			s.enqueue(ev, 10*time.Second)
		case event.KindCompact:
			res.Compactions++
			s.mu.Lock()
			s.parser.AddEvent(ev)
			s.markCompaction()
			s.mu.Unlock()
			s.enqueue(ev, 10*time.Second)
		case event.KindMessage:
			if !turnEnds(sess.Events, i) {
				s.mu.Lock()
				s.parser.AddEvent(ev)
				s.mu.Unlock()
				s.enqueue(ev, 10*time.Second)
				continue
			}
			s.onStop(HookInput{LastMessage: ev.Text})
			answers[turn] = ev.Text
		}
	}
	mark()
	s.mu.Lock()
	verdicts := append([]detect.Signal(nil), s.eng.Verdicts...)
	s.mu.Unlock()
	for _, v := range verdicts {
		t := turnOf[v.Seq]
		next := ""
		if t >= 1 && t-1 < len(res.NextMessages) {
			next = res.NextMessages[t-1]
		}
		res.Verdicts = append(res.Verdicts, ReplayVerdict{Rule: v.Rule, Level: v.Level, Facts: v.Facts, Turn: t, Answer: answers[t], Next: next})
	}
	return res, nil
}

// turnEnds reports whether the message at i is the agent's last before the
// next user message: no tool call comes between them.
func turnEnds(evs []*event.Event, i int) bool {
	for _, ev := range evs[i+1:] {
		switch ev.Kind {
		case event.KindTool:
			return false
		case event.KindPrompt:
			return ev.PromptOrigin != "meta"
		}
	}
	return true
}

// Scolds reports whether a user message scolds the agent, as the live
// session reads it.
func Scolds(text string) bool { return reproach.Detect(text).Scolding }

// ScoldsStop reports a user message that scolds a stop with work left or a
// question the agent could have answered itself.
func ScoldsStop(text string) bool {
	r := reproach.Detect(text)
	return r.Scolding && (slices.Contains(r.Themes, "stopped_early") || slices.Contains(r.Themes, "needless_question"))
}
