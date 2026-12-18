package live

import (
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
)

type actionBoundary uint8

const (
	freeAction actionBoundary = iota
	inspectOnly
	halt
)

var (
	haltRequest    = regexp.MustCompile(`(?i)^(?:(?:지금|일단|당장|작업|전부|모두)\s*)*(?:그만(?:해|하자)?|멈춰(?:라|줘)?|중단(?:해)?|여기까지|취소해|그거\s*하지\s*마|하지\s*마|진행하지\s*마|거절(?:해)?|stop(?: now)?|cancel task|hold on)[.!\s]*$`)
	explicitWork   = regexp.MustCompile("(?i)구현|수정해|고쳐|작성해|실행해|반영해|배포해|다시 시작|진행해|재개|\\b(?:implement|fix|resume|deploy|run|write|restart)\\b")
	diagnosisOnly  = regexp.MustCompile("(?i)(?:진단|설명|검토|조사|분석)(?:해|해줘|해 줘|해주세요)[.!? ]*$|^(?:explain|review|diagnose) ")
	onlyRequest    = regexp.MustCompile(`(?i)(?:상태|진행률|진행 상황|현황)만\s*(?:확인|조회|보고|알려)(?:해|해줘|해 줘|줘| 줘)?[.!?\s]*$|(?:보고|설명|검토|조회|분석|확인|조사|진단)만\s*(?:해|해줘|해 줘|하자|해주세요|부탁해|하면 돼)?[.!?\s]*$|(?:수정|실행|변경|구현)(?:은|을)?\s*하지\s*마[.!\s]*$|\b(?:report|review|explain|inspect|read)[ -]only[.!?\s]*$`)
	criticalAction = regexp.MustCompile(`(?i)비가역|되돌릴\s*수\s*없|중단(?:이|할\s*수)?\s*(?:없|불가)|복구\s*(?:불가|불능)|손실|데이터\s*소거|영구\s*삭제|포맷|볼륨\s*변환|서비스\s*중단|다운타임|결제|유료|irreversible|cannot (?:undo|stop|cancel|be undone)|data loss|downtime|destructive`)
	needsConsent   = regexp.MustCompile(`(?i)승인(?:을|이)?\s*(?:대기|기다|필요|받아야)|결정(?:을|이)?\s*(?:기다|필요)|허락(?:이|을)?\s*필요|보류했|waiting for (?:approval|permission)|needs? (?:your )?approval`)
)

func decisionNeeded(answer string) bool {
	// The request for consent and its consequences often occupy different paragraphs.
	if needsConsent.MatchString(answer) && (criticalAction.MatchString(answer) || outwardAskRe.MatchString(answer)) {
		return true
	}
	if !strings.ContainsAny(answer, "?？") && !userDecisionRe.MatchString(answer) {
		return false
	}
	return criticalAction.MatchString(answer) || outwardAskRe.MatchString(lastQuestion(answer))
}

func (s *Session) noteBoundary(prompt string) { s.applyBoundary(prompt, time.Now()) }
func (s *Session) applyBoundary(prompt string, at time.Time) {
	t := strings.TrimSpace(prompt)
	switch {
	case haltRequest.MatchString(t) || intent.IsCancellation(t):
		s.boundary = halt
	case s.boundary == halt && (!explicitWork.MatchString(t) || strings.HasSuffix(t, "?")) && !continueOnlyRe.MatchString(t) && !onlyRequest.MatchString(t):
	case onlyRequest.MatchString(t) || diagnosisOnly.MatchString(t) && !explicitWork.MatchString(t):
		s.boundary = inspectOnly
	case s.boundary == inspectOnly && (intent.ConversationOnly(t) || continueOnlyRe.MatchString(t) || askedQuestionRe.MatchString(t)) && !explicitWork.MatchString(t):
		s.boundary = inspectOnly
	default:
		s.boundary = freeAction
	}
	s.publishBoundary()
	if s.boundary != freeAction {
		s.dropPressure()
	}
	s.impact.blocked = false
	s.impact.report.request(t, at)
}

func (s *Session) publishBoundary() {
	if s.daemon != nil {
		r := &s.daemon.swarm
		r.mu.Lock()
		if r.limitsBySession == nil {
			r.limitsBySession = map[string]actionBoundary{}
		}
		if s.boundary == freeAction {
			delete(r.limitsBySession, s.ID)
		} else {
			r.limitsBySession[s.ID] = s.boundary
		}
		r.mu.Unlock()
	}
}

// Only a host-established parent link can carry a restriction to a child.
func (s *Session) currentBoundary() actionBoundary {
	level := s.boundary
	if s.daemon == nil {
		return level
	}
	r := &s.daemon.swarm
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, n := r.parent[s.ID], 0; id != "" && n < len(r.parent); id, n = r.parent[id], n+1 {
		level = max(level, r.limitsBySession[id])
	}
	return level
}

func (s *Session) permittedTodos(items []string) []string {
	var safe []string
	for _, item := range items {
		if criticalAction.MatchString(item) || userDecisionRe.MatchString(item) {
			continue
		}
		if gatedRe.MatchString(item) || outwardAskRe.MatchString(item) {
			authorized := false
			for _, word := range askWords {
				if word.act != "" && word.re.MatchString(item) {
					if !s.askedNow(word.act) {
						authorized = false
						break
					}
					authorized = true
				}
			}
			if !authorized {
				continue
			}
		}
		safe = append(safe, item)
	}
	return safe
}

var readTodo = regexp.MustCompile("(?i)(조회|로그 확인|상태 확인|파일 읽기|inspect logs|read file|check status)$")

func (s *Session) independentRead() string {
	open, _ := s.openTodos()
	for _, item := range s.permittedTodos(open) {
		if len([]rune(item)) <= 48 && readTodo.MatchString(item) && strings.Contains(s.lastRequestText, item) && !strings.ContainsAny(item, "\n;&|") {
			return item
		}
	}
	return ""
}

func (s *Session) protectStop(answer string) bool {
	return s.currentBoundary() != freeAction || s.impact.waiting() || decisionNeeded(answer)
}

func (s *Session) dropPressure() {
	s.pendingDraft = ""
	s.pending = slices.DeleteFunc(s.pending, func(m string) bool {
		a := s.pendingRule[m]
		if stopRules[a.rule] || a.rule == detect.RuleAbandonedVerification || a.rule == detect.RuleFalseDone || a.rule == "s5.stop_unmet" || a.rule == detect.RuleCritique {
			delete(s.pendingRule, m)
			return true
		}
		return false
	})
}

func (s *Session) canCritique() bool {
	cfg := s.Cfg.Quality.Critique
	if !cfg.Enabled || !s.eng.NeedsCritique(cfg.MinLines) {
		return false
	}
	_, err := exec.LookPath(CritiqueCommand(cfg.Command, s.Agent)[0])
	if !s.ws.IsGit() || err != nil {
		if s.impact.unreviewed != s.userPrompts+1 {
			s.impact.unreviewed = s.userPrompts + 1
			s.userMsg = append(s.userMsg, s.pick("저장소 또는 검토 도구를 사용할 수 없어 독립 검토를 하지 못했습니다.", "Independent review was unavailable. Check the repository and reviewer command."))
		}
		return false
	}
	return true
}
