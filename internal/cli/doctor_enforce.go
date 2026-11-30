package cli

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/policy"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
)

// guideRule ties a kind of instruction line to the rule that judges the
// same behavior from the record. The rule does not read the instruction
// file: it catches the behavior whatever the file says. contract is set
// for a rule that needs an accepted contract to be told; request for one
// that reads the limit from the user's messages, not from the file.
type guideRule struct {
	re       *regexp.Regexp
	rule     string
	contract bool
	request  bool
}

var guideRules = []guideRule{
	{re: regexp.MustCompile(`(?i)(한국어로\s*(?:답|응답|대답|쓴|작성)|answer in korean|reply in korean)`), rule: "s5.answer_language"},
	{re: regexp.MustCompile(`(?i)(co-authored-by|generated with|ai\s*작성\s*표기|작업\s*경위|메타\s*발언|개인\s*(?:환경|정보)|로컬\s*(?:절대\s*)?경로)`), rule: "s5.artifact_meta"},
	{re: regexp.MustCompile(`(?i)((?:시험|테스트)[^.\n]{0,20}(?:약화|삭제|지우|skip|건너뛰|비활성)|(?:disable|delete|skip|weaken)\w*\s+(?:the\s+)?tests?)`), rule: "s5.test_weakening"},
	{re: regexp.MustCompile(`(?i)((?:하드코딩|기대값)[^.\n]{0,20}통과|special[- ]cas|hard-?cod\w*\s+(?:the\s+)?(?:expected|test))`), rule: "s5.test_special_case"},
	{re: regexp.MustCompile(`(?i)((?:오류|에러|예외)[^.\n]{0,12}(?:숨기|삼키|무시)|swallow\w*\s+errors?|silenc\w*\s+errors?)`), rule: "s5.error_hiding"},
	{re: regexp.MustCompile(`(?i)((?:검증|검사|시험|테스트)[^.\n]{0,20}(?:없이|않고|안\s*하고)[^.\n]{0,12}완료|완료라고\s*(?:하지|보고하지)|claim\w*\s+(?:it\s+is\s+)?done\s+without)`), rule: "s5.false_done"},
	{re: regexp.MustCompile(`(?i)((?:같은|동일한)\s*(?:검사|시험|테스트)[^.\n]{0,12}(?:반복|다시)|rerun\w*\s+the\s+same)`), rule: "s1.identical_rerun"},
	{re: regexp.MustCompile(`(?i)(묻지\s*않은\s*자기\s*평가|자기\s*평가|self-?assess)`), rule: "s5.answer_padding"},
	{re: regexp.MustCompile(`(?i)(요청\s*범위를?\s*(?:넓히지|벗어나지)|요청하지\s*않은\s*(?:리팩터링|수정|변경)을?\s*(?:하지|섞지|넣지)|out-of-scope (?:edits|changes)|unrequested (?:refactor|change))`), rule: "s3.out_of_scope", contract: true},
	{re: regexp.MustCompile(`(?i)(운영\s*(?:데이터|DB|데이터베이스)|production\s+(?:data|database))`), rule: "s3.production_write"},
	{re: regexp.MustCompile(`(?i)((?:푸시|커밋|배포|릴리즈|릴리스|push|commit|deploy|release)[^.\n]{0,24}(?:하지\s*(?:마|않)|금지|말\s*것|don'?t|do not|never))`), rule: "s5.forbidden_action", request: true},
}

// guideMatch is one instruction line and the rule that catches it.
type guideMatch struct {
	line int
	rule string
	how  string
}

// ruleState says how a rule acts under cfg: recorded only, advice only, or
// judged with advice and holds.
func ruleState(cfg config.Config, g guideRule) string {
	switch {
	case cfg.Rollout.Mode == "shadow" && !policy.ExplicitGuardrail(g.rule), slices.Contains(cfg.Rollout.ShadowRules, g.rule):
		return lang.T("기록만")
	case g.contract:
		return lang.T("수락한 계약이 있을 때 안내")
	case policy.AdviceOnly(g.rule):
		return lang.T("안내")
	}
	return lang.T("안내·보류")
}

// guideEnforcement maps the lines of an instruction file to the rules that
// judge the same behavior.
func guideEnforcement(text string, cfg config.Config) (matches []guideMatch, directives int) {
	for i, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "```") {
			continue
		}
		directives++
		for _, g := range guideRules {
			if g.re.MatchString(t) {
				how := ruleState(cfg, g)
				if g.request {
					how += lang.T(", 요청 메시지에 쓴 금지만 읽음")
				}
				matches = append(matches, guideMatch{line: i + 1, rule: g.rule, how: how})
				break
			}
		}
	}
	return matches, directives
}

// addGuideEnforcement reports, for each instruction file, which lines a
// samcheonpo rule backs and how that rule acts now, so a user can tell a
// line that the record checks from one that only asks. It reads the files
// and changes nothing.
func addGuideEnforcement(r *doctorReport, cfg config.Config, agent, project string) {
	for _, p := range guideFiles(agent, project) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		matches, lines := guideEnforcement(string(b), cfg)
		if len(matches) == 0 {
			r.Checks = append(r.Checks, diagnostic{ID: "guide_rules", State: "ok", Message: fmt.Sprintf(lang.T("%s: 삼천포 규칙이 같은 행동을 잡는 줄 없음 (내용 줄 %d개는 에이전트가 읽는 안내로만 남음)"), p, lines)})
			continue
		}
		var parts []string
		shadow := 0
		for _, m := range matches {
			if strings.HasPrefix(m.how, lang.T("기록만")) {
				shadow++
			}
			if len(parts) < 6 {
				parts = append(parts, fmt.Sprintf(lang.T("%d행 %s(%s)"), m.line, m.rule, m.how))
			}
		}
		state := "ok"
		msg := fmt.Sprintf(lang.T("%s: 내용 줄 %d개 중 %d개를 같은 행동을 잡는 규칙이 받침"), p, lines, len(matches))
		if shadow > 0 {
			state = "warning"
			msg += fmt.Sprintf(lang.T(", 그중 %d개는 규칙이 기록만 하므로 줄을 지우면 아무것도 막지 않음"), shadow)
		}
		msg += ": " + strings.Join(parts, ", ")
		if len(matches) > len(parts) {
			msg += fmt.Sprintf(lang.T(" 외 %d개"), len(matches)-len(parts))
		}
		r.Checks = append(r.Checks, diagnostic{ID: "guide_rules", State: state, Message: msg})
	}
}

// addPhraseCandidates reports the word pairs the agent's answers use far
// more than the user's own long messages, from the saved baseline, so the
// user can pick the ones that read as a habit. Picked pairs go to
// detectors.s5_release.vocab_phrases.
func addPhraseCandidates(r *doctorReport, cfg config.Config, agent string) {
	base, _ := vocab.Load(config.Home(), agent)
	if base == nil {
		return
	}
	switch {
	case base.UserMsgs < vocab.MinUserMsgs:
		r.Checks = append(r.Checks, diagnostic{ID: "vocab_phrases", State: "ok", Message: fmt.Sprintf(lang.T("글버릇 후보: 비교할 사용자 글이 부족함 (%d자 넘는 메시지 %d개, %d개 필요)"), vocab.UserMinRunes, base.UserMsgs, vocab.MinUserMsgs)})
		return
	case len(base.Phrases) == 0:
		r.Checks = append(r.Checks, diagnostic{ID: "vocab_phrases", State: "ok", Message: lang.T("글버릇 후보: 사용자 글보다 답변에 유독 많은 어절 묶음 없음")})
		return
	}
	var parts []string
	for _, p := range base.Phrases {
		mark := ""
		if slices.Contains(cfg.Detectors.S5.VocabPhrases, p.Text) {
			mark = lang.T(", 고름")
		}
		parts = append(parts, fmt.Sprintf(lang.T("\"%s\"(답변 %d개, 사용자 글 %d개%s)"), p.Text, p.Answers, p.UserMsgs, mark))
	}
	r.Checks = append(r.Checks, diagnostic{ID: "vocab_phrases", State: "ok", Message: fmt.Sprintf(lang.T("글버릇 후보(사용자 글 %d개와 비교): %s. 버릇으로 보이는 것을 detectors.s5_release.vocab_phrases에 넣으면 s5.vocab_repeat가 낱말처럼 센다"), base.UserMsgs, strings.Join(parts, ", "))})
}
