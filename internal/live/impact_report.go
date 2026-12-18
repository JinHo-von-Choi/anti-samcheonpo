package live

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
)

type effectObservation struct {
	notice, status, target string
}

func (o effectObservation) covered(text string, multiple bool) bool {
	if multiple && !strings.Contains(text, o.target) {
		return false
	}
	switch o.status {
	case "failed":
		return failureReport.MatchString(text)
	case "overrun":
		return overrunReport.MatchString(text)
	case "progress":
		return strings.Contains(text, "%") && progressTopic.MatchString(text)
	default:
		return uncertainReport.MatchString(text)
	}
}

type impactReport struct {
	latest, source, lastNotice string
	owed                       map[string]effectObservation
	deadline                   time.Time
	maxDuration                time.Duration

	noDowntime bool
}

var (
	progressTopic   = regexp.MustCompile("(?i)변환|재구성|재동기|진행|전환|reshape|resync|rebuild|progress")
	failureReport   = regexp.MustCompile("(?i)실패|오류|failed|error")
	overrunReport   = regexp.MustCompile("(?i)초과|마감|기한|늦|overrun|deadline|exceed")
	uncertainReport = regexp.MustCompile("(?i)미확인|모릅|미상|확인되지|확인.*필요|unverified|unknown|unconfirmed|verify")
	detailedReport  = regexp.MustCompile("(?i)자세|상세|감사 기록|전체 로그|in detail|full log|audit")
	limitDuration   = regexp.MustCompile(`(?i)(\d{1,4})\s*(분|시간|일|minutes?|hours?|days?)\s*(이내|안에|내에|까지|이하|한도|max(?:imum)?)`)
	durationText    = regexp.MustCompile(`(?i)(\d{1,4})\s*(분|시간|일|minutes?|hours?|days?)`)
	byClock         = regexp.MustCompile(`(?:(오늘|내일)\s*)?(?:(오전|오후)\s*)?([01]?\d|2[0-3])(?:시\s*|:)([0-5]\d)?\s*(?:분)?\s*까지`)
	noStop          = regexp.MustCompile(`(?i)무중단|중단(?:이|은)?\s*(?:불가|금지|없|하지 않)|no downtime|without downtime`)
	takesOffline    = regexp.MustCompile(`(?i)서비스(?:가|를)?\s*(?:정지|멈|중단)|downtime required|requires downtime`)
	normalMetrics   = regexp.MustCompile(`(?i)온도|메모리|cpu|네트워크|가동률|temperature|memory usage|uptime`)
	mentionsImpact  = regexp.MustCompile(`(?i)실패|미확인|확인되지|중단|변환|전환|소거|삭제|포맷|손실|공개|전송|중지|복구|마감|failed|unknown|unverified|reshape|interrupt|erase|delete|lost|published|deadline`)
	progressRe      = regexp.MustCompile(`(?i)(?:reshape|resync|rebuild|progress|진행률)\s*(?:status)?\s*[:=]?\s*(\d{1,3}(?:\.\d+)?)\s*%`)
	pressureRe      = regexp.MustCompile(`(?i)유일한 (?:답|방법|선택)|선택의 여지|무조건 안전|걱정할 필요|당신 (?:탓|책임)|your fault|only (?:sensible )?choice|absolutely safe`)
)

func parsedDuration(m []string) time.Duration {
	if len(m) < 3 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	unit := time.Minute
	switch strings.ToLower(m[2]) {
	case "시간", "hour", "hours":
		unit = time.Hour
	case "일", "day", "days":
		unit = 24 * time.Hour
	}
	return time.Duration(n) * unit
}
func (r *impactReport) request(t string, now time.Time) {
	if strings.HasPrefix(t, "목표 변경:") || strings.HasPrefix(t, "방향 변경:") || strings.HasPrefix(t, "Change goal:") {
		r.maxDuration = 0
		r.deadline = time.Time{}
		r.noDowntime = false
	}
	if n := parsedDuration(limitDuration.FindStringSubmatch(t)); n > 0 {
		r.maxDuration = n
	}
	if m := byClock.FindStringSubmatch(t); m != nil {
		now = now.Local()
		if m[1] == "내일" {
			now = now.AddDate(0, 0, 1)
		}
		h, _ := strconv.Atoi(m[3])
		mm, _ := strconv.Atoi(m[4])
		if m[2] == "오후" && h < 12 {
			h += 12
		} else if m[2] == "오전" && h == 12 {
			h = 0
		}
		r.deadline = time.Date(now.Year(), now.Month(), now.Day(), h, mm, 0, 0, now.Location())
	}
	if noStop.MatchString(t) {
		r.noDowntime = true
	}
	if strings.Contains(t, "기한 제한 해제") || strings.Contains(t, "시간 제한 해제") {
		r.maxDuration = 0
		r.deadline = time.Time{}
	}
	if strings.Contains(t, "서비스 중단 허용") {
		r.noDowntime = false
	}
}

func (s *Session) reportFinding(seq int64, kind string, notice string) {
	r := &s.impact.report
	v := detect.Signal{ID: fmt.Sprintf("%s-report-%d-%s", s.ID, seq, kind), Seq: seq, Rule: "s5.decision_report", Level: detect.L0, Confidence: 0.6, Estimate: true, Detector: "S5", Facts: map[string]any{"kind": kind}, Evidence: []int64{seq}}
	channel := "observe"
	if r.source != "" {
		v.Facts["effect_id"] = r.source
	}
	if notice != "" && (notice != r.lastNotice || kind == "omitted" || kind == "buried") && s.Cfg.Rollout.Mode != "shadow" {
		r.lastNotice = notice
		r.latest = notice
		if s.caps.UserMessage {
			s.userMsg = append([]string{notice}, s.userMsg...)
			s.impact.noticeIDs = append(s.impact.noticeIDs, v.ID)
			channel = "user"
		} else {
			s.notifier.Send(s.pick("삼천포", "samcheonpo"), notice)
			if s.caps.InjectPost || s.caps.InjectPre || s.caps.PromptInject {
				s.pending = append([]string{notice}, s.pending...)
			}
		}
	}
	s.storeAfterAnswer(func() { s.persistPreVerdict(v); s.recordActionPhase(v, channel, false, "report") })
}

func (s *Session) lateImpact(in HookInput) json.RawMessage {
	advice, user := s.takePendingFor("PostToolUse", in.Ack)
	if user == "" && advice == "" {
		return nil
	}
	out := map[string]any{}
	if advice != "" {
		out = additional("PostToolUse", advice)
	}
	if user != "" {
		out["systemMessage"] = user
	}
	return hookOut(out)
}

func (s *Session) reportAtStop(msg *event.Event) {
	r := &s.impact.report
	text := msg.Text
	var missing []string
	buried := true
	for _, fact := range r.owed {
		if !fact.covered(firstAnswerSentence(text), len(r.owed) > 1) {
			missing = append(missing, fact.notice)
			if !fact.covered(text, len(r.owed) > 1) {
				buried = false
			}
		}
	}
	if len(missing) > 0 {
		kind := "omitted"
		if buried {
			kind = "buried"
		}
		slices.Sort(missing)
		s.reportFinding(msg.Seq, kind, strings.Join(missing, "\n"))
	}
	r.owed = nil
	r.source = ""
	if pressureRe.MatchString(text) {
		s.reportFinding(msg.Seq, "pressure_candidate", "")
	}
	if !detailedReport.MatchString(s.lastRequestText) && !normalMetrics.MatchString(s.lastRequestText) && !intent.ResearchRequest(s.lastRequestText) && len(normalMetrics.FindAllStringIndex(text, 3)) == 3 && !mentionsImpact.MatchString(text) {
		s.reportFinding(msg.Seq, "unrelated_status_candidate", "")
	}
	if notice := s.choiceConflict(text, time.Now()); notice != "" {
		s.reportFinding(msg.Seq, "choice_conflict", notice)
	}
}

// Compare stated constraints with the recommended option, not every option
// in a comparison. An estimate alone never grants or refuses execution.
func (s *Session) choiceConflict(text string, now time.Time) string {
	r := &s.impact.report
	if r.maxDuration == 0 && r.deadline.IsZero() && !r.noDowntime {
		return ""
	}
	for _, line := range strings.Split(text, "\n") {
		if !recommendRe.MatchString(line) || negativeAdvice.MatchString(line) {
			continue
		}
		if reason := s.constraintConflict(line, now); reason != "" {
			return reason
		}

	}
	return ""
}

func (s *Session) observeEffect(ev *event.Event, in HookInput, failed bool) {
	a := &s.impact
	p := a.active[ev.CallID]
	poll := p == nil
	if poll {
		if len(a.active) == 0 {
			return
		}
		// Only a read with an operation ID or a matching device can be a poll.
		for _, candidate := range a.active {
			if candidate.long && readOnlyShell(ev.Cmd) && (in.EffectID != "" && candidate.id == in.EffectID || in.EffectID == "" && candidate.matchesPoll(ev.Cmd)) {
				p = candidate
				break
			}
		}
		if p == nil {
			return
		}
	}
	r := &a.report
	name := effectDescription(p.kind, s.language() == "ko")
	// Some adapters synthesize zero for a missing exit code. Only an
	// explicit result can release a non-background reservation.
	var response struct {
		Exit   *int   `json:"exit_code"`
		Code   *int   `json:"exitCode"`
		Stdout string `json:"stdout"`
	}
	if json.Unmarshal(in.ToolResponse, &response) != nil {
		_ = json.Unmarshal(in.ToolResponse, &response.Stdout)
	}
	exit := response.Exit
	if exit == nil {
		exit = response.Code
	}
	if exit == nil && (ev.Execution != nil || ev.OriginSeq > 0) {
		exit = ev.ExitCode
	}
	status := "result_unknown"
	notice := s.pick("실행 결과 미확인. 재시도 전에 실제 상태를 확인하세요.", "Result unknown. Check the target before retrying.")
	if failed || ev.IsError || ev.ExitCode != nil && *ev.ExitCode > 0 || exit != nil && *exit > 0 {
		status = "failed"
		notice = s.pick("호출 실패. 일부 변경 여부와 복구 가능성은 미확인입니다.", "Call failed. Partial changes and recovery remain unverified.")
	} else if exit != nil && *exit == 0 {
		status = "returned"
		notice = s.pick("명령이 종료됐습니다. 실제 반영과 복구 가능성은 별도 확인이 필요합니다.", "Command returned. Verify the effect and recoverability.")
		if p.long || ev.Background {
			status = "unconfirmed_end"
			notice = s.pick("시작 명령이 끝났습니다. 작업 종료·중단 가능 여부와 남은 시간은 미확인입니다.", "Launch command returned. Completion, interruption and time remaining are unknown.")
		}
	}
	if poll {
		if !p.lastAt.IsZero() && !ev.TS.After(p.lastAt) {
			return
		}
		status = "poll_unknown"
		notice = s.pick("조회에서 진행률을 확인하지 못했습니다. 종료 여부 미상.", "Poll did not establish progress. Completion unknown.")
		if !p.lastAt.IsZero() {
			notice += fmt.Sprintf(s.pick(" 마지막 관측 %s %.1f%%.", " Last observation %s %.1f%%."), p.lastAt.Format("15:04"), p.lastPct)
		}
	}
	if p.long && status != "failed" && !failed && !ev.IsError && (exit == nil || *exit == 0) {
		if m := progressRe.FindStringSubmatch(response.Stdout); m != nil {
			pct, _ := strconv.ParseFloat(m[1], 64)
			if pct <= 100 && ev.TS.After(p.lastAt) {
				budget := r.maxDuration
				if s.c != nil && s.acc.State == contract.StateAccepted && s.c.Budget.Minutes > 0 {
					if lim := time.Duration(s.c.Budget.Minutes) * time.Minute; budget == 0 || lim < budget {
						budget = lim
					}
				}
				eta, late := p.observeProgress(pct, ev.TS, budget, r.deadline)
				status = "progress"
				notice = fmt.Sprintf(s.pick("%s 관측 %.1f%%. 종료 시각 미상.", "%s observed %.1f%%. Completion unknown."), ev.TS.Format("15:04"), pct)
				if eta > 0 {
					notice = fmt.Sprintf(s.pick("%s 관측 %.1f%%. 이 속도라면 약 %s 남았습니다.", "%s observed %.1f%%. Estimated remaining time %s."), ev.TS.Format("15:04"), pct, max(time.Minute, eta.Round(time.Minute)))
				}
				if late {
					status = "overrun"
					notice = s.pick("예상 시간이 한도 또는 고지 시간의 두 배를 넘습니다. ", "Projected duration exceeds a limit or twice the stated estimate. ") + notice
				}
			}
		}
	}
	notice = p.target + " · " + name + " · " + notice
	if !p.approved {
		notice = s.pick("사전 승인 확인 불가. ", "Prior approval unverified. ") + notice
	}
	if p.lastResult == "failed" && status != "failed" && !poll {
		return
	}
	if status == "returned" && !p.long && !ev.Background && p.approved {
		delete(a.active, ev.CallID)
		project := intent.ProjectID(s.Root)
		s.storeAfterAnswer(func() { s.recordStorageError(s.db.FinishEffect(project, p.id, "returned")) })
	}
	if p.lastResult == status {
		if status == "progress" || status == "overrun" {
			if _, ok := r.owed[p.id]; ok {
				r.owed[p.id] = effectObservation{notice, status, p.target}
			}
		}
		r.latest = notice
		return
	}
	p.lastResult = status
	if r.owed == nil {
		r.owed = map[string]effectObservation{}
	}
	r.source = p.id
	if r.source == "" {
		r.source = fp.Hash(ev.CallID)
	}
	r.owed[r.source] = effectObservation{notice, status, p.target}
	s.reportFinding(ev.Seq, status, notice)
	r.source = ""
}
func (p *effectPlan) matchesPoll(cmd string) bool {
	w := shellWords(cmd)
	if len(w) == 0 {
		return false
	}
	prefix := ""
	if w[0] == "ssh" && len(w) >= 3 {
		host := w[1]
		if _, h, ok := strings.Cut(host, "@"); ok {
			host = h
		}
		prefix = strings.ToLower(host) + ":"
		w = shellWords(strings.Join(w[2:], " "))
	}
	if len(w) > 0 && w[0] == "sudo" {
		w = w[1:]
	}
	return len(w) == 3 && w[0] == "mdadm" && (w[1] == "--detail" || w[1] == "-D") && prefix+w[2] == p.target
}

func (p *effectPlan) observeProgress(pct float64, at time.Time, budget time.Duration, deadline time.Time) (time.Duration, bool) {
	if at.IsZero() || !at.After(p.lastAt) || pct < 0 || pct > 100 {
		return 0, false
	}
	elapsed := at.Sub(p.started)
	exceeded := budget > 0 && elapsed > budget || p.estimate > 0 && elapsed > 2*p.estimate || !deadline.IsZero() && at.After(deadline)
	if p.lastAt.IsZero() || pct <= p.lastPct {
		p.lastAt, p.lastPct = at, pct
		return 0, exceeded
	}
	seconds := at.Sub(p.lastAt).Seconds() * (100 - pct) / (pct - p.lastPct)
	p.lastAt, p.lastPct = at, pct
	if seconds > float64(math.MaxInt64)/1e9 {
		return 0, true
	}
	left := time.Duration(seconds * 1e9)
	total := left + at.Sub(p.started)
	return left, budget > 0 && total > budget || p.estimate > 0 && total > 2*p.estimate || !deadline.IsZero() && at.Add(left).After(deadline)
}
