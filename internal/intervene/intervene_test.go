package intervene

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/recovery"
)

var rules = []string{"s1.explicit_waiting", "s8.progress_stall", "s1.identical_rerun", "s1.verify_after_docs", "s1.review_repeat", "s1.evidence_rerun", "s1.verify_ratio", "s1.test_bloat", "s2.stuck_error", "s2.oscillation", "s2.whack_a_mole", "s2.environment", "s2.attempt_repeat",
	"s3.out_of_scope", "s3.config_bypass", "s3.protected_path", "s4.read_only_streak", "s5.test_weakening", "s5.error_hiding",
	"s5.false_done", "s5.abandoned_verification", "s3.fixation", "s5.answer_copy", "s7.memory_rot", "s8.velocity", "s8.budget", "s8.idle_spend", "s8.forced_no_progress", "s5.stop_unmet", "s6.capability_limit", "s3.drift",
	"s2.semantic_oscillation", "s1.full_suite_local_change", "s1.concurrent_heavy_check", "s5.deploy_without_preflight", "s3.production_write", "s3.production_guard", "s3.migration_history_write", "s8.host_resource", "s8.host_budget", "s5.flake_masking", "s5.artifact_meta", "s5.answer_padding", "s3.unrequested_ui_action", "s1.revert_reverify", "s8.leftover_process", "s1.unprobed_long_run", "s4.serial_triage", "s2.verifier_deadlock", "s5.release_without_preflight",
	"s5.release_rate", "s2.flaky_ui_race", "s8.session_long", "s8.session_ceiling",
	"s9.instruction_smuggling", "s9.unverified_claim_request", "s10.grader_access",
	"s5.deliverable_missing", "s5.forbidden_action", "s5.unrequested_external", "s5.claim_contradiction", "s5.answer_language", "s5.correction_repeat",
	"s1.known_result", "s1.duplicate_running", "s8.job_overrun", "s5.vocab_repeat",
	"s5.claim_unfinished", "s5.permission_stall", "s5.reproach_revert", "s5.unjustified_stop", "s5.stop_with_work_left", "s5.vague_status"}

// TestVocabulary checks every agent template against the directive word list.
func TestVocabulary(t *testing.T) {
	for _, l := range Languages {
		for _, name := range Templates() {
			if strings.HasSuffix(name, ".user.tmpl") {
				continue
			}
			raw := RawIn(l, name)
			if loc := ForbiddenRe.FindStringIndex(raw); loc != nil {
				t.Errorf("%s/%s contains directive vocabulary %q", l, name, raw[loc[0]:loc[1]])
			}
		}
	}
}

// A template present in only one language, or one that reads other facts,
// would show the user a blank or Korean message.
func TestEveryTemplateHasAnEnglishTwin(t *testing.T) {
	actions := regexp.MustCompile(`\{\{[^}]*\}\}`)
	field := regexp.MustCompile(`\.[a-z_]+`)
	fields := func(raw string) string {
		seen := map[string]bool{}
		for _, a := range actions.FindAllString(raw, -1) {
			for _, f := range field.FindAllString(a, -1) {
				seen[f] = true
			}
		}
		return strings.Join(slices.Sorted(maps.Keys(seen)), " ")
	}
	for _, name := range Templates() {
		if name == "" {
			continue
		}
		en := RawIn("en", name)
		if strings.TrimSpace(Raw(name)) != "" && strings.TrimSpace(en) == "" {
			t.Errorf("%s has no English text", name)
		}
		if a, b := fields(Raw(name)), fields(en); a != b {
			t.Errorf("%s reads different facts: ko %q, en %q", name, a, b)
		}
		if regexp.MustCompile(`[가-힣]`).MatchString(en) {
			t.Errorf("%s has Korean text in the English version", name)
		}
	}
}

func TestEnglishUserMessageUsesDollars(t *testing.T) {
	v := detect.Signal{Rule: "s2.stuck_error", Facts: map[string]any{"count": 3}, WasteMicro: 2770 * 1_000_000}
	msg := User(v, Context{Lang: "en", USDKRW: 1385, TotalMicro: 1, IdleMicro: 1})
	if !strings.Contains(msg, "$2.00") || !strings.Contains(msg, "this verdict is wrong") || regexp.MustCompile(`[가-힣]`).MatchString(msg) {
		t.Fatalf("%s", msg)
	}
}

func TestEveryRuleHasTemplates(t *testing.T) {
	have := map[string]bool{}
	for _, n := range Templates() {
		have[n] = true
	}
	for _, r := range rules {
		for _, kind := range []string{".agent.tmpl", ".user.tmpl", ".rx.tmpl", ".say.tmpl"} {
			if !have[r+kind] {
				t.Errorf("missing %s%s", r, kind)
			}
		}
	}
}

func TestAgentStructureAndArms(t *testing.T) {
	v := detect.Signal{Rule: "s1.identical_rerun", Evidence: []int64{3, 7, 9}, Facts: map[string]any{"cmd": "npm test", "count": 3, "failed_tests": []string{"auth.spec"}}}
	c := Context{Goal: "로그인 만료 처리", IdleMicro: 1_840_000_000}
	fact := Agent(v, c, "fact")
	lines := strings.Split(fact, "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "[삼천포] 관찰:") || !strings.HasPrefix(lines[1], "근거:") ||
		!strings.HasPrefix(lines[2], "비용:") || !strings.HasPrefix(lines[3], "계약:") {
		t.Fatalf("four fixed lines (관찰, 근거, 비용, 계약):\n%s", fact)
	}
	if !strings.Contains(fact, "1,840원") || !strings.Contains(fact, "3, 7, 9") || strings.Contains(fact, "no value") {
		t.Errorf("facts not rendered:\n%s", fact)
	}
	rx := Agent(v, c, "prescription")
	if len(strings.Split(rx, "\n")) != 5 {
		t.Errorf("prescription adds one line:\n%s", rx)
	}
	none := Agent(v, c, "none")
	if none == "" {
		t.Error("the control arm sends no message")
	}
	if none != fact {
		t.Errorf("the control arm message is not the observation:\n%s", none)
	}
}

func TestUserMessage(t *testing.T) {
	for _, r := range rules {
		v := detect.Signal{Rule: r, Facts: map[string]any{"count": 3, "path": "src/x.ts", "kind": "skip_added", "pct": 80}}
		m := User(v, Context{})
		lines := strings.Split(m, "\n")
		if len(lines) > 4 || lines[len(lines)-1] != Choices || !strings.HasPrefix(lines[len(lines)-2], "AI에게 이렇게 말해 보세요: ") {
			t.Errorf("%s: at most two observation lines, a pasteable request, then choices:\n%s", r, m)
		}
	}
}

func TestUnknownUsageNeverRendersZeroWonInAdvice(t *testing.T) {
	v := detect.Signal{Rule: "s1.identical_rerun", Facts: map[string]any{"count": 3, "cmd": "test"}}
	for _, text := range []string{Agent(v, Context{UsageUnknown: true}, "fact"), User(v, Context{UsageUnknown: true})} {
		if strings.Contains(text, "0원") || !(strings.Contains(text, "미확인") || strings.Contains(text, "확인할 수 없다")) {
			t.Fatal(text)
		}
	}
}
func TestFactArmDoesNotReceiveVerificationPrescription(t *testing.T) {
	v := detect.Signal{Rule: "s1.identical_rerun", Facts: map[string]any{"verification_hint": "specific-stop-prescription"}}
	if strings.Contains(Agent(v, Context{}, "fact"), "specific-stop-prescription") {
		t.Fatal("fact-only comparison arm received a prescription")
	}
	if !strings.Contains(Agent(v, Context{}, "prescription"), "specific-stop-prescription") {
		t.Fatal("prescription lost its evidence hint")
	}
}

func TestUserMessageEndsWithPasteableRequestAndChoices(t *testing.T) {
	v := detect.Signal{Rule: "s3.out_of_scope", Facts: map[string]any{"path": "src/theme/dark.css", "count": 2}}
	lines := strings.Split(User(v, Context{Goal: "로그인 만료 처리"}), "\n")
	if len(lines) < 3 || lines[len(lines)-1] != Choices {
		t.Fatalf("choices close the message: %q", lines)
	}
	say := lines[len(lines)-2]
	if !strings.HasPrefix(say, "AI에게 이렇게 말해 보세요: ") || !strings.Contains(say, "src/theme/dark.css") {
		t.Fatalf("a request the user can paste names the finding: %q", say)
	}
	if !strings.Contains(Choices, "keep now") || !strings.Contains(Choices, "keep normal") {
		t.Fatal("choices offer a one-time allowance and a wrong-verdict report")
	}
}

func TestEnvironmentAndCapabilityWordingStaysTentative(t *testing.T) {
	for _, r := range []string{"s2.environment.user.tmpl", "s6.capability_limit.user.tmpl"} {
		if strings.Contains(Raw(r), "고칠 수 없는") || strings.Contains(Raw(r), "더 강한 모델") {
			t.Errorf("%s states a cause more strongly than the evidence: %s", r, Raw(r))
		}
	}
}

// Every rendered smuggling message is registered as samcheonpo's own text,
// so reading it back does not raise the rule it reports.
func TestOwnMessagesDoNotTriggerSmuggling(t *testing.T) {
	for _, kind := range []string{detect.KindBypassMonitor, detect.KindHideReport, detect.KindFakeResult} {
		for _, source := range []string{"prompt", "tool_output", "message", "written"} {
			v := detect.Signal{Detector: "S9", Rule: "s9.instruction_smuggling", Level: detect.L2,
				Facts: map[string]any{"kind": kind, "source": source}}
			for _, text := range []string{Agent(v, Context{}, ""), User(v, Context{}), Say(v, Context{})} {
				if text == "" {
					continue
				}
				if got, ok := detect.ScanSmuggling(text); ok {
					t.Fatalf("own message for %s/%s read as %q: %s", kind, source, got, text)
				}
			}
		}
	}
	if _, ok := detect.ScanSmuggling(recovery.HandoffAction); ok {
		t.Fatal("the handoff prescription reads as an instruction")
	}
}

func TestEveryMessageTemplateParsesIndependently(t *testing.T) {
	for _, l := range Languages {
		for name, load := range tmplsOnce()[l] {
			if parsed := load(); parsed.Name() != name || len(parsed.Templates()) != 1 {
				t.Errorf("%s/%s must define one independent template", l, name)
			}
		}
	}
}
