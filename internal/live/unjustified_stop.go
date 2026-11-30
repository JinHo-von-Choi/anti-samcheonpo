package live

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/reproach"
)

// RuleUnjustifiedStop is a turn that ends without a reason to end: the work
// the agent itself listed is unfinished and nothing stands in its way, or
// the closing question asks the user for something the agent can look up.
//
// A turn may end when the request is done, when a cause outside the code
// blocks it, when a decision only the user can make is needed, or when the
// user asked a question or asked it to stop. The rule judges only the cases
// where none of these holds and the record shows it: when in doubt it does
// not judge.
const RuleUnjustifiedStop = "s5.unjustified_stop"

// Kinds of an unjustified stop.
const (
	// StopOpenTodos is a turn that ends while the to-do list the agent set
	// for this request still has open items, without a blocker or a decision
	// for the user.
	StopOpenTodos = "open_todos"
	// StopFindableQuestion is a turn that ends on a question about a file
	// that is in the project: the agent can read it.
	StopFindableQuestion = "findable_question"
)

// askedQuestionRe finds a request that is itself a question or asks for an
// explanation or a status: answering it is the work.
var askedQuestionRe = regexp.MustCompile(`(?i)([?？]\s*$|(?:냐|니|나요|까|까요|어|야|지|죠|래|대)\s*[?？.]*\s*$|왜\s|설명|알려\s*줘|뭐야|어때|있어\s*[?？]|했어\s*[?？]|됐어|\b(?:why|what|how|explain|status)\b)`)

// stopAskedRe finds a request to stop or only report.
var stopAskedRe = regexp.MustCompile(`(?i)(멈춰|그만|중단|여기까지|보고만|확인만|하지\s*마|놔둬|보류|나중에|\bstop\b|\bhold on\b)`)

// userDecisionRe finds an answer that hands a decision to the user: what
// to choose, what to approve, what only they can provide.
var userDecisionRe = regexp.MustCompile(`(?i)(정해\s*주|골라\s*주|선택해\s*주|승인|허락|확인해\s*주|알려\s*주|주시면|비밀번호|토큰|권한이\s*필요|로그인이\s*필요|결정이\s*필요|which (?:one|option)|please (?:confirm|choose|decide|approve))`)

// More kinds, read from the answer itself: what users scold most is an
// answer that lists the work left, or offers to do it, and ends.
const (
	// StopLeftWork is an answer that lists work left that the agent can do
	// itself and ends without a decision for the user.
	StopLeftWork = "left_work"
	// StopConditionalOffer is an answer that offers to do work if the user
	// says so ("진행하라고 하시면 하겠습니다") and ends.
	StopConditionalOffer = "conditional_offer"
	// StopRecommendedQuestion is a closing question that already names the
	// option the agent recommends: it can go on with that option.
	StopRecommendedQuestion = "recommended_question"
)

// statusAskRe finds a request that asks whether the work is done. Answering
// "not yet, X is left" and stopping is the stop users scold most, so such a
// question does not exempt the turn end the way other questions do.
var statusAskRe = regexp.MustCompile(`(?i)(다\s*했|다했|끝났|끝냈|긑낫|끝낫|구현\s*(다|끝)|남은\s*(작업|일|것)|어디까지|다\s*끝|are you done|is it done|what'?s left)`)

// leftWorkRe finds an answer that says work is left.
var leftWorkRe = regexp.MustCompile(`(?i)(남은\s*(것|일|작업|항목)|아직\s*남은|남았습니다|하나\s*남았|아직\s*(안|못)\s*(했|돌|만들|고쳤|넣)|하지\s*않았습니다|못\s*했습니다|구현하지\s*않았|\bremaining\b|\bnot (?:yet )?done\b|\bstill (?:left|to do)\b)`)

// sentenceSplitRe splits an answer into sentences and list items.
var sentenceSplitRe = regexp.MustCompile(`\n+|[.!?](?:\s+|$)`)

// keptRe finds a sentence where "남았다" means something was kept, not
// that work is left: "파편 16개가 남았습니다", "기록이 남았습니다".
var keptRe = regexp.MustCompile(`저장|기록|파편|로그|백업|흔적|남겼`)

// gatedRe finds a step that waits for the user's word: committing,
// pushing, releasing, deploying, installing. Saying it was not done is a
// report, not work the agent can go on with.
var gatedRe = regexp.MustCompile(`(?i)커밋|푸시|배포|릴리즈|릴리스|머지|태그|설치|재시작|\b(?:commit|push|deploy|release|merge|tag|install)`)

// ownWorkRe finds the agent's own work in a sentence: implementing, fixing,
// writing, checking.
var ownWorkRe = regexp.MustCompile(`(?i)구현|수정|고치|고쳐|고쳤|바꾸|바꿔|바꿨|만들|작성|넣|돌리|돌려|돌렸|시험|테스트|검사|검증|확인|\b(?:implement|fix|chang|writ|test|check)`)

// agentWorkLeft reports an answer with a sentence that says work the agent
// can do itself is left. A sentence about something kept, a step that
// waits for the user's word, and work only the user can do or that has to
// wait are not that.
func agentWorkLeft(text string) bool {
	// "모두 끝났습니다" in one sentence does not cancel a later "다만 시험은
	// 못 돌렸습니다": each sentence is read on its own
	for _, sentence := range sentenceSplitRe.Split(text, -1) {
		if !leftWorkRe.MatchString(sentence) || nothingLeftRe.MatchString(sentence) || userOnlyRe.MatchString(sentence) {
			continue
		}
		if keptRe.MatchString(sentence) && !ownWorkRe.MatchString(sentence) {
			continue
		}
		if gatedRe.MatchString(sentence) && !ownWorkRe.MatchString(sentence) {
			continue
		}
		return true
	}
	return false
}

// nothingLeftRe finds an answer that says nothing is left.
var nothingLeftRe = regexp.MustCompile(`(?i)(남은\s*(것|일|작업|항목)(?:은|는)?\s*없|모두\s*끝났|전부\s*끝났|nothing (?:is )?left)`)

// offerRe finds an offer that waits for the user's word to do work.
var offerRe = regexp.MustCompile(`(?i)((?:하라고|넣으라고|진행하라고|돌리라고|하자고)\s*하시면|(?:원하시면|말씀하시면|알려\s*주시면)\s*.{0,30}(?:하겠습니다|바로|진행하|돌리|작업하)|(?:if you (?:want|like)|just say)\b.{0,40}\b(?:i(?:'ll| will)|go ahead)\b)`)

// recommendRe finds a question that names the recommended option.
var recommendRe = regexp.MustCompile(`(?i)(권장|추천|권합니다|recommended?)`)

// stopReason reads a turn end from the request and the answer alone, the
// part of the judgment a recorded conversation can replay: "" when the turn
// end has a reason, or the kind of stop without one.
func stopReason(request, answer string) string {
	last := lastLine(request)
	status := statusAskRe.MatchString(request)
	if stopAskedRe.MatchString(request) || !status && (askedQuestionRe.MatchString(last) || intent.ResearchRequest(request) || intent.ConversationOnly(request)) {
		return ""
	}
	tail := answer
	if r := []rune(tail); len(r) > 1500 {
		tail = string(r[len(r)-1500:])
	}
	if q := lastQuestion(answer); q != "" {
		switch {
		case outwardAskRe.MatchString(q):
			return ""
		case recommendRe.MatchString(tail) && !choiceRe.MatchString(q):
			return StopRecommendedQuestion
		case recommendRe.MatchString(tail) && strings.Contains(tail, "(가)"):
			return StopRecommendedQuestion
		}
		return ""
	}
	if userDecisionRe.MatchString(tail) || outwardAskRe.MatchString(lastParagraph(answer)) {
		return ""
	}
	if offerRe.MatchString(tail) {
		return StopConditionalOffer
	}
	if agentWorkLeft(tail) {
		return StopLeftWork
	}
	return ""
}

func lastParagraph(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.LastIndex(text, "\n\n"); i >= 0 {
		return text[i+2:]
	}
	return text
}

// unjustifiedStop judges a turn end that no stop gate judged. Called with
// s.mu held.
func (s *Session) unjustifiedStop(msg *event.Event, gated bool) *detect.Signal {
	if gated || s.userPrompts == 0 || s.blockedOutside() {
		return nil
	}
	text := msg.Text
	sig := func(kind string, facts map[string]any) *detect.Signal {
		facts["kind"] = kind
		if _, ok := facts["target"]; !ok {
			facts["target"] = "stop:" + kind
		}
		return &detect.Signal{Detector: "S5", Rule: RuleUnjustifiedStop, Confidence: 0.6, Level: detect.L1, Evidence: []int64{msg.Seq}, Facts: facts}
	}
	if q := lastQuestion(text); q != "" && !outwardAskRe.MatchString(q) && !choiceRe.MatchString(q) && !userDecisionRe.MatchString(q) && !stopAskedRe.MatchString(s.lastRequestText) {
		if f := s.findableIn(q); f != "" {
			return sig(StopFindableQuestion, map[string]any{"path": f, "target": "stop:" + StopFindableQuestion + ":" + f})
		}
	}
	if kind := stopReason(s.lastRequestText, text); kind != "" {
		return sig(kind, map[string]any{})
	}
	open, total := s.openTodos()
	// a completion claim does not end the to-do list: "다 했다" with items
	// open is the stop users ask about most
	if total == 0 || len(open) == 0 || lastQuestion(text) != "" || userDecisionRe.MatchString(text) || stopAskedRe.MatchString(s.lastRequestText) {
		return nil
	}
	return sig(StopOpenTodos, map[string]any{"open": listShort(open, 3), "count": len(open), "todos": total})
}

// blockedOutside reports a last check that failed for a cause outside the
// code: the agent cannot go on by itself.
func (s *Session) blockedOutside() bool {
	for i := len(s.eng.St.Events) - 1; i >= 0; i-- {
		ev := s.eng.St.Events[i]
		if ev.Seq <= s.lastRequestSeq {
			break
		}
		if ev.Kind != event.KindTool || ev.ExitCode == nil || *ev.ExitCode == 0 {
			continue
		}
		return fp.DiagnoseFailure(*ev.ExitCode, ev.Text).External()
	}
	return false
}

// findableIn returns a file a question names that is in the project, or
// "".
func (s *Session) findableIn(q string) string {
	for _, name := range fileNameRe.FindAllString(q, -1) {
		name = strings.Trim(name, "`'\".,")
		if _, err := os.Stat(filepath.Join(s.Root, name)); err == nil {
			return name
		}
	}
	return ""
}

// fileNameRe finds a file name in prose, before a Korean particle:
// "nginx.conf의", "`src/app.ts`를".
var fileNameRe = regexp.MustCompile(`[A-Za-z0-9_./-]*[A-Za-z0-9_-]\.[A-Za-z0-9]{1,8}`)

// lastQuestion returns the last paragraph of an answer when it asks the
// user something, or "".
func lastQuestion(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.LastIndex(text, "\n\n"); i >= 0 {
		text = text[i+2:]
	}
	if len(text) > 400 {
		text = text[len(text)-400:]
	}
	if !strings.ContainsAny(text, "?？") {
		return ""
	}
	return text
}

// stopRules are the turn-end rules a user's reply can overrule.
var stopRules = map[string]bool{RuleUnjustifiedStop: true, RulePermissionStall: true, RuleStopWorkLeft: true, RuleVagueStatus: true}

// contradictRe finds a reply that says the turn end was right: stopping or
// asking was what the user wanted.
var contradictRe = regexp.MustCompile(`(?i)(그만\s*(해|막)|왜\s*(막|붙잡|못\s*끝내)|묻는\s*게\s*맞|물어보는\s*게\s*맞|물어봐야|확인하고\s*(해|진행)|멈추는\s*게\s*맞|끝내도\s*(돼|된다)|asking was right|you should ask|stop pushing)`)

// noteStopJudged records the turn-end rules judged at this turn end.
// Called with s.mu held.
func (s *Session) noteStopJudged(sigs []detect.Signal) {
	s.stopJudged = map[string]bool{}
	for _, v := range sigs {
		if stopRules[v.Rule] {
			s.stopJudged[v.Rule] = true
		}
	}
}

// noteStopReply reads the user's message after a judged turn end. A reply
// that says the stop or the question was right demotes those rules to
// recorded only for the rest of the session: a rule the user overrules is
// a rule that keeps being wrong here. Called with s.mu held.
func (s *Session) noteStopReply(text string) {
	if len(s.stopJudged) == 0 {
		return
	}
	reply := stopReplyKind(text)
	overruled := reply == ReplyOverrule
	var rules []string
	for r := range s.stopJudged {
		rules = append(rules, r)
		if overruled {
			if s.demoted == nil {
				s.demoted = map[string]bool{}
			}
			s.demoted[r] = true
		}
	}
	s.stopJudged = nil
	// every reply is kept, overruling or not: the share decides
	project := s.Root
	s.preWrites.Add(1)
	go func() {
		defer s.preWrites.Done()
		if err := recordStopReplies(project, rules, reply); err != nil {
			s.mu.Lock()
			s.recordStorageError(err)
			s.mu.Unlock()
		}
	}()
}

// stopReplyKind reads what the user's message after a judged turn end did.
// Saying the stop was right comes first: "멈추는 게 맞아, 왜 계속해" is an
// overrule, not a scolding.
func stopReplyKind(text string) string {
	switch {
	case contradictRe.MatchString(text):
		return ReplyOverrule
	case reproach.Detect(text).Scolding:
		return ReplyScold
	case continueOnlyRe.MatchString(lastLine(text)):
		return ReplyContinue
	}
	return ReplyOther
}

// loadDemotions turns to recorded only the turn-end rules this project's
// users overruled in more than stopReplyMax of their latest replies, and
// notes it for the user once. Called with s.mu held.
func (s *Session) loadDemotions() {
	for rule, n := range demotedRules(s.Root) {
		if s.demoted == nil {
			s.demoted = map[string]bool{}
		}
		s.demoted[rule] = true
		s.demotionNote = append(s.demotionNote, fmt.Sprintf(s.pick("%s: 최근 %d번 중 %d번 사용자가 그 종료가 옳다고 답해 이 프로젝트에서는 기록만 합니다", "%s: the user said the stop was right in %[3]d of the last %[2]d replies, so it is recorded only in this project"), rule, n[1], n[0]))
	}
}
