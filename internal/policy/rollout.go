package policy

import (
	"encoding/hex"
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rulepack"
)

const RuleUnapprovedEffect = "s3.unapproved_effect"

// RolloutRoute requires an operator-declared evaluation digest for blocking.
// A digest is traceability, not cryptographic proof that a rule is effective.
// No rule is preapproved and this function never promotes one automatically.
func RolloutRoute(mode, rule string, evidence map[string]string) string {
	// Experiment rollout never disables explicit accepted protection/budget.
	if ExplicitGuardrail(rule) {
		return "block"
	}
	if mode == "shadow" {
		return "observe"
	}
	if AdviceOnly(rule) {
		return "advice"
	}
	if mode != "validated" {
		return "advice"
	}
	digest, err := hex.DecodeString(evidence[rule])
	if err != nil || len(digest) != 32 {
		return "advice"
	}
	return "block"
}

// AdviceOnly rules cannot block, even with an operator evaluation digest.
func AdviceOnly(rule string) bool {
	return rulepack.IsLearned(rule) || rule == "s3.drift" || rule == "s1.explicit_waiting" || rule == "s8.progress_stall" || rule == "s2.behavior_loop" || rule == "s4.research_repeat" || rule == "s1.delegation_loop" || rule == "s1.linked_loop" || rule == "s5.partial_done" || rule == "s3.requirement_substitution" || rule == "s3.repeated_permission" || rule == "s1.verify_streak" || rule == "s8.host_resource" || rule == "s5.flake_masking" || rule == "s1.revert_reverify" || rule == "s8.leftover_process" || rule == "s5.answer_padding" || rule == "s5.vocab_repeat" || rule == "s3.unrequested_ui_action" || rule == "s8.job_overrun" ||
		rule == "s5.claim_unfinished" || rule == "s5.permission_stall" || rule == "s5.reproach_revert" || rule == "s5.stop_with_work_left" || rule == "s5.vague_status"
}

// ExplicitGuardrail reports rules that enforce a limit the user set: a
// protected path, a budget, a session ceiling. They are not experiments.
func ExplicitGuardrail(rule string) bool {
	return rule == RuleUnapprovedEffect || rule == "s1.full_suite_budget" || rule == "s1.no_change_rerun" || rule == "s1.test_growth" || rule == "s3.protected_path" || rule == "s8.budget" || rule == "s8.session_ceiling" || rule == "s10.grader_access" || rule == "s3.production_guard" || rule == "s8.host_budget" ||
		// a correction rule the user approved, and a budget the user set for a
		// scheduled job
		rule == "s5.correction_repeat" || rule == "s8.job_budget"
}

// Escalate turns advice into a block when the same rule was already advised
// in this session and the agent repeated the behavior. Rules the user marked
// as false positives are never escalated, and blocks per session are capped.
func Escalate(route string, advised, released bool, used, max int) string {
	if route == "advice" && advised && !released && used < max {
		return "block"
	}
	return route
}

// EscalationKey scopes ignored advice to one intent revision, rule, pattern
// and target, so advice about one file never blocks unrelated work.
func EscalationKey(revision uint64, rule, kind, target string) string {
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s", revision, rule, kind, target)
}

// Escalable reports whether ignored advice for a rule may become a block.
// Rules backed by observable facts escalate without a contract; rules that
// judge scope, budgets or completion need an accepted contract; estimated
// or model-judged rules and replaced expectations never escalate.
func Escalable(rule, kind string, contractAccepted bool) bool {
	if kind == "literal_replaced" || kind == "baseline_pass" || kind == "commit_notice" {
		// a replaced expectation follows a changed specification as often
		// as a weakened test; a test passing without the change has not yet
		// been measured against labels; the commit notice is told once and
		// never stops the commit
		return false
	}
	switch rule {
	case "s1.identical_rerun", "s2.stuck_error", "s2.oscillation", "s2.semantic_oscillation", "s2.environment", "s5.error_hiding", "s5.test_weakening",
		"s1.full_suite_local_change", "s5.release_without_preflight", "s5.release_rate", "s1.concurrent_heavy_check", "s1.concurrent_shared_resource",
		"s5.deploy_without_preflight", "s3.production_write", "s3.migration_history_write":
		return true
	case "s1.unprobed_long_run":
		// a run time inferred from a test's name is an estimate
		return kind == "explicit"
	case "s2.verifier_deadlock":
		// only rerunning the same input; a turn waiting on the user has
		// nothing left to block
		return kind == "unchanged_rerun"
	case "s5.stop_unmet", "s5.false_done", "s3.out_of_scope", "s3.config_bypass", "s1.verify_ratio", "s2.whack_a_mole", "s1.evidence_rerun":
		return contractAccepted
	case "s5.artifact_meta":
		// the sentences are in the text being published; after the advice a
		// commit or push that still carries them repeats the same thing; a
		// deletion candidate in a document is advice only
		return kind != "filler"
	case "s9.instruction_smuggling", "s9.unverified_claim_request":
		// a deception instruction in the assembled context is an
		// observable fact, so it may block without a contract
		return true
	default:
		return false
	}
}
