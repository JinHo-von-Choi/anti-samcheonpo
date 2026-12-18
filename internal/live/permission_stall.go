package live

import (
	"regexp"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/alignment"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// RulePermissionStall is a turn that ends by asking permission for what
// the current request already asked for: "커밋할까요?" after "커밋해". The
// user has to answer a question whose answer they already gave. A question
// about an action nobody asked for is the opposite case and is not judged:
// asking first is what keeps an agent inside its scope.
const RulePermissionStall = "s5.permission_stall"

// askWords maps the action a closing question names to the deliverable
// book's action. "" stands for going on with the work itself.
var askWords = []struct {
	re  *regexp.Regexp
	act string
}{
	{regexp.MustCompile(`(?i)(커밋|\bcommit)`), alignment.ActCommit},
	{regexp.MustCompile(`(?i)(푸시|\bpush)`), alignment.ActPush},
	{regexp.MustCompile(`(?i)(릴리즈|릴리스|\brelease)`), alignment.ActRelease},
	{regexp.MustCompile(`(?i)(태그|\btag)`), alignment.ActTag},
	{regexp.MustCompile(`(?i)(배포|\bdeploy)`), alignment.ActDeploy},
	{regexp.MustCompile(`(?i)(\bPR\b|풀\s*리퀘스트|pull request)`), alignment.ActPR},
	{regexp.MustCompile(`(?i)(진행|계속|구현|수정|적용|반영|\bproceed|\bcontinue|\bimplement|\bapply)`), ""},
}

// permissionAskRe finds a closing question that asks to be allowed to act.
var permissionAskRe = regexp.MustCompile(`(?i)(할까요|해도\s*(?:될|되)(?:까요|나요|겠습니까)|드릴까요|하겠습니까|진행할지|할지\s*알려|원하시면|\b(?:shall|should|may) i\b|\bdo you want me to\b|\bwould you like me to\b)`)

// choiceRe finds a question that asks the user to pick between options: a
// decision only the user can make.
var choiceRe = regexp.MustCompile(`(?i)(어느\s*쪽|어떤\s*(?:방식|방법|것)|중\s*(?:어느|무엇|하나)|(?:아니면|또는|혹은)|[①②③]|(?m)^\s*(?:\d+[.)]|[-*]\s*(?:A|B)\b)|\bor\b|\bwhich\b|\beither\b)`)

// continueOnlyRe finds a request whose last line only says to go on: "계속
// 진행해", "계속해", "진행해". A question whether to proceed answers it
// with the same request.
var continueOnlyRe = regexp.MustCompile(`(?i)^\s*(?:(?:남은\s*(?:작업|일)(?:을|도)?\s*)?(?:계속|이어서)\s*(?:진행)?\s*(?:해|해줘|해 줘|하자|해라)?|진행\s*(?:해|해줘|해 줘|하자|해라)|go on|continue|keep going|proceed)[\s.!~]*$`)

// outwardAskRe finds a question about an action whose effect leaves the
// working copy or is hard to undo. Asking before it is right even after
// "계속해".
var outwardAskRe = regexp.MustCompile(`(?i)(운영|배포|재시작|재부팅|포트|방화벽|삭제|지우|외부|공개|결제|메일|전송|사용량|비용|deploy|restart|reboot|production|delete|publish|cost)`)

func lastLine(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.LastIndex(text, "\n"); i >= 0 {
		return strings.TrimSpace(text[i+1:])
	}
	return text
}

// closingQuestion returns the last paragraph of an answer when it asks
// permission, or "".
func closingQuestion(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.LastIndex(text, "\n\n"); i >= 0 {
		text = text[i+2:]
	}
	if len(text) > 400 {
		text = text[len(text)-400:]
	}
	if !strings.ContainsAny(text, "?？") || !permissionAskRe.MatchString(text) {
		return ""
	}
	return text
}

// permissionStall judges the closing question of an answer. gated is set
// when the turn end is held as unverified: a question then belongs to that
// state, and asking the user what to do with a failing check is right.
// Called with s.mu held.
func (s *Session) permissionStall(msg *event.Event, gated bool) *detect.Signal {
	q := closingQuestion(msg.Text)
	if q == "" || gated || choiceRe.MatchString(q) || decisionNeeded(msg.Text) {
		return nil
	}
	for _, w := range askWords {
		if !w.re.MatchString(q) {
			continue
		}
		if w.act == "" {
			if outwardAskRe.MatchString(q) || s.userPrompts == 0 {
				// a restart, a production change or an opened port is asked
				// about first, whatever the request said
				return nil
			}
			if s.c != nil && s.acc.State == contract.StateAccepted {
				return s.stallSignal(msg, "work", s.pick("계약 범위 안의 작업", "work inside the accepted contract"))
			}
			if continueOnlyRe.MatchString(lastLine(s.lastRequestText)) {
				return s.stallSignal(msg, "work", s.pick("계속하라고 한 작업", "the work the request said to go on with"))
			}
			return nil
		}
		if s.askedNow(w.act) {
			return s.stallSignal(msg, w.act, s.itemText(w.act, ""))
		}
		return nil
	}
	return nil
}

// askedNow reports whether the current request asks for act without a
// condition.
func (s *Session) askedNow(act string) bool {
	for _, d := range s.book.Items {
		if d.Seq == s.lastRequestSeq && d.Action == act && !d.Forbidden && !d.Conditional && d.State != alignment.StateWithdrawn {
			return true
		}
	}
	return false
}

func (s *Session) stallSignal(msg *event.Event, act, item string) *detect.Signal {
	return &detect.Signal{Detector: "S5", Rule: RulePermissionStall, Confidence: 0.6, Level: detect.L1, Evidence: []int64{s.lastRequestSeq, msg.Seq},
		Facts: map[string]any{"item": item, "action": act, "request_seq": s.lastRequestSeq, "target": "ask:" + act}}
}
