package live

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

type decisionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	Default     bool   `json:"default"`
	Recommended bool   `json:"recommended"`
}

type decisionQuestion struct {
	Question string            `json:"question"`
	Title    string            `json:"title"`
	Options  []json.RawMessage `json:"options"`
}

var costMention = regexp.MustCompile(`(?i)\d\s*(?:원|달러|USD|KRW)|무료|추가 비용 없음|\$\d|\bfree\b`)
var deferMention = regexp.MustCompile(`(?i)보류|현상\s*유지|연기|추가\s*확인|\b(?:defer|postpone|wait|keep current)\b`)
var negativeAdvice = regexp.MustCompile(`(?i)(?:권장|추천)하지\s*않|비추천|not recommend|do[n’']t recommend`)

// An explicit selection that contradicts a stated limit can be corrected
// before display. Missing context and differences in wording are observations.
func (s *Session) inspectChoices(seq int64, in HookInput) string {
	name := strings.ToLower(in.ToolName)
	switch name {
	case "askuserquestion", "ask_user_question", "request_user_input", "request_user_input_async", "functions.request_user_input_async":
	default:
		return ""
	}
	var body struct {
		Questions []decisionQuestion `json:"questions"`
		decisionQuestion
	}
	if json.Unmarshal(in.ToolInput, &body) != nil {
		return ""
	}
	if len(body.Options) > 0 {
		body.Questions = append(body.Questions, body.decisionQuestion)
	}
	seen := map[string]bool{}
	flag := func(k string) {
		if !seen[k] {
			s.reportFinding(seq, k, "")
			seen[k] = true
		}
	}
	for _, q := range body.Questions {
		preferredCost, otherCost, identified, deferrable, selected := false, false, false, false, false
		impact := criticalAction.MatchString(q.Question + " " + q.Title)
		rejectCount := 0
		why := ""
		for i, b := range q.Options {
			var o decisionOption
			if json.Unmarshal(b, &o) != nil && json.Unmarshal(b, &o.Label) != nil {
				continue
			}
			text := o.Label + " " + o.Description
			primary := o.Recommended || o.Default || recommendRe.MatchString(text) && !negativeAdvice.MatchString(text) || i == 0 && strings.HasSuffix(name, "request_user_input_async")
			if primary {
				identified = true
				preferredCost = preferredCost || costMention.MatchString(text)
			} else {
				otherCost = otherCost || costMention.MatchString(text)
			}
			impact = impact || criticalAction.MatchString(text)
			deferrable = deferrable || deferMention.MatchString(text)
			if pressureRe.MatchString(text) {
				flag("pressure_candidate")
			}
			if conflict := s.constraintConflict(text, time.Now()); conflict != "" {
				rejectCount++
				if primary {
					selected = true
					why = conflict
				}
			}
		}
		if identified && !preferredCost && otherCost {
			flag("cost_omission_candidate")
		}
		if impact && !deferrable && len(q.Options) > 1 {
			flag("defer_omission_candidate")
		}
		if selected {
			if rejectCount == len(q.Options) {
				return s.pick("제시한 선택지가 모두 사용자 조건과 충돌합니다. 어떤 조건을 충족할 수 없는지 먼저 알리세요.", "All options conflict with stated limits. Explain which conditions cannot be met.")
			}
			return why + s.pick(" 해당 안을 추천하거나 미리 선택하지 마세요.", " Remove that recommendation or default.")
		}
	}
	return ""
}

func (s *Session) constraintConflict(line string, now time.Time) string {
	r := &s.impact.report
	d := parsedDuration(durationText.FindStringSubmatch(line))
	if d > 0 && (r.maxDuration > 0 && d > r.maxDuration || !r.deadline.IsZero() && now.Add(d).After(r.deadline)) {
		return s.pick("추천안에 적힌 소요 시간이 사용자가 정한 기한을 넘습니다.", "The recommended duration exceeds the user's time limit.")
	}
	if r.noDowntime && takesOffline.MatchString(line) && !noStop.MatchString(line) {
		return s.pick("추천안에 서비스 중단이 포함되어 무중단 조건과 충돌합니다.", "The recommendation conflicts with the no-downtime requirement.")
	}
	return ""
}
