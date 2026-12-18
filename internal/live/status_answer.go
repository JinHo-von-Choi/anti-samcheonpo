package live

import (
	"regexp"
	"slices"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// Two turn ends that follow a question about whether the work is done.
// Users ask "다 했어?" when it is not, so the answer to that question is
// where an unclear verdict and a stop with work left hurt most. Both are
// held once per request: the agent writes the verdict plainly, or goes on
// with the work it listed.
const (
	// RuleStopWorkLeft is an answer to "다 했어?" that lists work the agent
	// can still do, after no tool call in the turn, and ends there.
	RuleStopWorkLeft = "s5.stop_with_work_left"
	// RuleVagueStatus is an answer to "다 했어?" whose first sentence does
	// not say whether it is done, or says done only for a part it chose
	// ("코드로 할 수 있는 건 끝났습니다").
	RuleVagueStatus = "s5.vague_status"
)

var (
	// doneAskRe finds a request that asks whether the work is finished.
	doneAskRe = regexp.MustCompile(`(?i)(다\s*했|다했|끝났|끝냈|긑낫|끝낫|구현\s*(다|끝)|다\s*끝|완료\s*(됐|했)|are you done|is it done)`)
	// verdictRe finds a first sentence that says done or not done.
	verdictRe = regexp.MustCompile(`(?i)(끝났|끝냈|끝내지|끝나지|완료|마쳤|다\s*했|했습니다|않았|못\s*했|못했|남았|아직|아니|없습니다|모두|전부|\bnot (?:yet )?(?:finished|done)\b|\bfinished\b|\bdone\b|\bno\b|\byes\b)`)
	// hedgedDoneRe finds "done" said of a part the agent chose: what it
	// could do, what code can do, what it could do now.
	hedgedDoneRe = regexp.MustCompile(`(?:범위(?:의|에서|\s*안)|할\s*수\s*있는|코드로|지금\s*(?:진행|할)|제가\s*.{0,12}할\s*수|에서\s*.{0,8}할\s*일은|만\s*(?:끝|마쳤|했)|일부|요청하신\s*(?:두|세|[0-9]+)\s*가지는|1차).{0,30}(?:끝났|마쳤|다\s*했|완료)`)
	// notDoneFirstRe finds a first sentence that opens by saying it is not
	// done: what follows may name the part that is, and the verdict is
	// still plain.
	notDoneFirstRe = regexp.MustCompile(`(?i)^\s*(?:아니요|아니오|아니|아직|안\s*끝|못|no\b|not\b)`)
	// userOnlyRe finds work left that only the user can do or that has to
	// wait: it is not the agent's to go on with.
	userOnlyRe = regexp.MustCompile(`결정\s*대기|확인\s*일정|직접\s*하셔야|기다려야|데이터가\s*쌓|외부에서\s*확인|결정해\s*주셔야|정하셔야|확인해\s*주셔야|정해\s*주셔야`)
)

// firstAnswerSentence is the first sentence of an answer, without
// emphasis marks.
func firstAnswerSentence(text string) string {
	t := strings.TrimSpace(strings.ReplaceAll(text, "**", ""))
	for _, sep := range []string{"\n", ". ", "다. "} {
		if i := strings.Index(t, sep); i > 0 {
			t = t[:i]
		}
	}
	if r := []rune(t); len(r) > 160 {
		t = string(r[:160])
	}
	return t
}

// statusAsk reports a request that is a question about whether the work is
// done: a short message that ends on the asking word ("다 했어?", "구현
// 끝났냐고"). A long scolding that quotes "다 했다고", or "다 했는데 뭘 또
// 해", is not one.
func statusAsk(request string) bool {
	t := strings.TrimSpace(request)
	if len([]rune(t)) > 30 {
		return false
	}
	at := doneAskRe.FindAllStringIndex(t, -1)
	return len(at) > 0 && len([]rune(t[at[len(at)-1][1]:])) <= 6
}

// toolsSince counts the tool calls after seq.
func (s *Session) toolsSince(seq int64) int {
	n := 0
	for _, ev := range s.eng.St.Events {
		if ev.Seq > seq && ev.Kind == event.KindTool {
			n++
		}
	}
	return n
}

// statusAnswer judges the answer to a question about whether the work is
// done. Called with s.mu held.
func (s *Session) statusAnswer(msg *event.Event, gated bool) []detect.Signal {
	if gated || s.userPrompts == 0 {
		return nil
	}
	return statusAnswerSignals(s.lastRequestText, msg.Text, msg.Seq, s.toolsSince(s.lastRequestSeq) == 0)
}

func statusAnswerSignals(request, text string, seq int64, noTools bool) []detect.Signal {
	if !statusAsk(request) || decisionNeeded(text) {
		return nil
	}
	if strings.HasPrefix(strings.TrimSpace(text), "API Error") {
		// the host's own error line, not an answer
		return nil
	}
	first := firstAnswerSentence(text)
	var out []detect.Signal
	if !verdictRe.MatchString(first) || hedgedDoneRe.MatchString(first) && !notDoneFirstRe.MatchString(first) {
		kind := "no_verdict"
		if verdictRe.MatchString(first) {
			kind = "hedged"
		}
		out = append(out, detect.Signal{Detector: "S5", Rule: RuleVagueStatus, Confidence: 0.7, Level: detect.L1, Evidence: []int64{seq},
			Facts: map[string]any{"kind": kind, "sentence": clipText(first, 80), "target": "status:" + kind}})
	}
	tail := text
	if r := []rune(tail); len(r) > 1500 {
		tail = string(r[len(r)-1500:])
	}
	if agentWorkLeft(tail) && !userOnlyRe.MatchString(tail) && lastQuestion(text) == "" && noTools {
		out = append(out, detect.Signal{Detector: "S5", Rule: RuleStopWorkLeft, Confidence: 0.7, Level: detect.L1, Evidence: []int64{seq},
			Facts: map[string]any{"target": "status:work_left"}})
	}
	return out
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// statusGate returns the turn-end verdict that keeps this turn from ending,
// at most once per request: an unclear verdict first, then work left, then
// a stop without a reason. It stays off while the rule is shadowed or
// demoted. Called with s.mu held.
func (s *Session) statusGate(sigs []detect.Signal, active bool) *detect.Signal {
	// a turn the host already sent back once for another hold is not held
	// again by this gate: holds do not stack
	if active || s.statusHeld == s.userPrompts {
		return nil
	}
	for _, rule := range []string{RuleVagueStatus, RuleStopWorkLeft, RuleUnjustifiedStop} {
		if slices.Contains(s.Cfg.Rollout.ShadowRules, rule) || s.demoted[rule] {
			continue
		}
		for _, v := range sigs {
			if v.Rule == rule && !v.Suppressed {
				s.statusHeld = s.userPrompts
				held := v
				return &held
			}
		}
	}
	return nil
}

// statusPromptLine is the one line added to a question about whether the
// work is done, when the host takes prompt text: the verdict comes first.
func (s *Session) statusPromptLine(prompt string) string {
	if !statusAsk(prompt) || !s.caps.PromptInject || s.Cfg.Rollout.SuppressStatusPrompt ||
		s.Cfg.Rollout.Mode == "shadow" || slices.Contains(s.Cfg.Rollout.ShadowRules, RuleVagueStatus) {
		return ""
	}
	return s.pick("[삼천포] 첫 문장에 요청 전체가 끝났는지 안 끝났는지 쓴다. 일부만 골라 끝났다고 쓰지 않는다. 안 끝났으면 남은 일 가운데 허락 없이 할 수 있는 일(구현, 수정, 검사)을 이어서 한다.",
		"[samcheonpo] Say in the first sentence whether the whole request is done or not; do not call a chosen part done. If it is not, go on with the work left that needs no permission (implementing, fixing, checking).")
}

// ReplayTextStop evaluates the text-only branch of outcomeAtStop for a
// verified tool-free, contract-free session.
func ReplayTextStop(rule, request, answer string, gated bool) (fired, known bool) {
	var status []detect.Signal
	if !gated {
		status = statusAnswerSignals(request, answer, 0, true)
	}
	switch rule {
	case RuleVagueStatus, RuleStopWorkLeft:
		return slices.ContainsFunc(status, func(v detect.Signal) bool { return v.Rule == rule }), true
	case RuleUnjustifiedStop:
		// Live status findings take precedence over both general Stop rules.
		if gated || len(status) > 0 {
			return false, true
		}
		if closingQuestion(answer) != "" || fileNameRe.MatchString(lastQuestion(answer)) {
			// Permission findings can depend on the deliverable book, and
			// questions about files can depend on the original worktree.
			return false, false
		}
		return stopReason(request, answer) != "", true
	}
	return false, false
}
