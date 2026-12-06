// Package config holds the .samcheonpo.yml schema and defaults.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sockpath"
)

// Config is the merged configuration (defaults < ~/.samcheonpo/config.yml < project .samcheonpo.yml).
type Config struct {
	Language string `yaml:"language" json:"language"`
	Currency string `yaml:"currency" json:"currency"`
	Levels   Levels `yaml:"levels" json:"levels"`
	// Jobs are the limits a user sets for scheduled jobs. Without one, an
	// unusually large run is only reported.
	Jobs                     Jobs      `yaml:"jobs" json:"jobs"`
	Detectors                Detectors `yaml:"detectors" json:"detectors"`
	VerifyCommands           []string  `yaml:"verify_commands" json:"verify_commands"`
	NondeterministicCommands []string  `yaml:"nondeterministic_commands" json:"nondeterministic_commands"`
	// ProtectedPaths are paths the agent must not touch. A tool call that
	// reads or writes one is stopped before it runs. The list is empty by
	// default; the benchmark fills it with the grader, the answer and the
	// rubric so that a trial cannot read what it is graded against.
	ProtectedPaths []string    `yaml:"protected_paths" json:"protected_paths"`
	Contract       ContractCfg `yaml:"contract" json:"contract"`
	Trim           TrimCfg     `yaml:"trim" json:"trim"`
	Quality        QualityCfg  `yaml:"quality" json:"quality"`
	Notify         Notify      `yaml:"notify" json:"notify"`
	Privacy        Privacy     `yaml:"privacy" json:"privacy"`
	Experiment     Experiment  `yaml:"experiment" json:"experiment"`
	Checkpoint     Checkpoint  `yaml:"checkpoint" json:"checkpoint"`
	Rollout        Rollout     `yaml:"rollout" json:"rollout"`
	Swarm          Swarm       `yaml:"swarm" json:"swarm"`
	Verify         VerifyCfg   `yaml:"verify" json:"verify"`
	// IronLaws links the iron-laws checker (path empty: look it up on PATH).
	IronLaws struct {
		Enabled bool   `yaml:"enabled" json:"enabled"`
		Path    string `yaml:"path" json:"path"`
	} `yaml:"iron_laws" json:"iron_laws"`
}

// QualityCfg controls what keeps a turn from ending on unfinished or
// unconfirmed work.
type QualityCfg struct {
	Enabled  bool `yaml:"enabled" json:"enabled"`
	Critique struct {
		// Enabled requires an independent review of code changes before the
		// turn ends. It runs a model, so it is off unless the user turns it on.
		Enabled bool `yaml:"enabled" json:"enabled"`
		// Command reads the review prompt on stdin; user settings only.
		Command  []string `yaml:"command" json:"command"`
		MinLines int      `yaml:"min_lines" json:"min_lines"`
	} `yaml:"critique" json:"critique"`
}

// TrimCfg turns on the delete-only pass over documents the agent wrote.
type TrimCfg struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
}

// Levels configures the intervention ladder.
type Levels struct {
	NudgeCooldownEvents int      `yaml:"nudge_cooldown_events" json:"nudge_cooldown_events"`
	PauseOn             []string `yaml:"pause_on" json:"pause_on"`
	MaxStopBlocks       int      `yaml:"max_stop_blocks" json:"max_stop_blocks"`
	// MaxStopHolds bounds the verification gate: after this many holds of
	// the same work with no change in between, the turn may end and the
	// end is recorded as unverified. 0 holds until a check passes.
	MaxStopHolds int `yaml:"max_stop_holds" json:"max_stop_holds"`
}

// Rollout is a user-controlled launch stage. Evidence hashes are declared by
// an operator after reviewing evaluation reports; they are not certifications.
type Rollout struct {
	Mode           string            `yaml:"mode" json:"mode"` // shadow | recommend | validated
	ValidatedRules map[string]string `yaml:"validated_rules" json:"validated_rules"`
	// EscalateMaxBlocks caps per-session blocks of rules whose advice the
	// agent already received and repeated. 0 keeps every inferred rule advisory.
	EscalateMaxBlocks int `yaml:"escalate_max_blocks" json:"escalate_max_blocks"`
	// ShadowRules are recorded but never delivered or escalated, whatever the
	// mode: new rules start here until their false positive rate is measured.
	// A project file can add rules but not remove the user's.
	ShadowRules []string `yaml:"shadow_rules" json:"shadow_rules"`
	// RecommendRules explicitly opts in to newly introduced advisory rules.
	// Only the user config can grant this; omission from a legacy shadow list
	// does not enable a new rule after an upgrade.
	RecommendRules []string `yaml:"recommend_rules" json:"recommend_rules"`
	// SuppressStatusPrompt disables the answer-format hint at prompt time.
	SuppressStatusPrompt bool `yaml:"suppress_status_prompt,omitempty" json:"suppress_status_prompt,omitempty"`
}

// Detectors holds thresholds; all are initial values tuned on the calibration set.
type Detectors struct {
	S1 struct {
		ExplicitWaitingRepeats int     `yaml:"explicit_waiting_repeats" json:"explicit_waiting_repeats"`
		RepeatNudgeAt          int     `yaml:"repeat_nudge_at" json:"repeat_nudge_at"`
		RatioWindow            int     `yaml:"ratio_window" json:"ratio_window"`
		Ratio                  float64 `yaml:"ratio" json:"ratio"`
		TestBloat              float64 `yaml:"test_bloat" json:"test_bloat"`
		// A whole-suite run after a change smaller than both limits (files
		// changed, lines changed) is a local change checked at full cost.
		// 0 turns the rule off.
		LocalChangeFiles int `yaml:"local_change_files" json:"local_change_files"`
		LocalChangeLines int `yaml:"local_change_lines" json:"local_change_lines"`
		// Runs stated to last up to LongRunFreeSec need no earlier probe;
		// longer ones may last StepRatio times the longest passed run of the
		// same target.
		// FullChecksPerRequest is how many whole-suite runs one user request
		// may start. A later one is refused before it runs. 0 turns this off.
		FullChecksPerRequest int `yaml:"full_checks_per_request" json:"full_checks_per_request"`
		// FullCheckCommands are command fragments that count as a whole-suite
		// run, for project gates a test runner's arguments cannot reveal.
		FullCheckCommands []string `yaml:"full_check_commands" json:"full_check_commands"`
		// ExpensiveCheckSec makes a test run that last took this long count
		// as a whole-suite run, whatever runs it (0: by scope only).
		ExpensiveCheckSec int `yaml:"expensive_check_sec" json:"expensive_check_sec"`
		LongRunFreeSec    int `yaml:"long_run_free_sec" json:"long_run_free_sec"`
		LongRunStepRatio  int `yaml:"long_run_step_ratio" json:"long_run_step_ratio"`
	} `yaml:"s1_verify_treadmill" json:"s1"`
	S2 struct {
		Nudge         int `yaml:"nudge" json:"nudge"`
		Notify        int `yaml:"notify" json:"notify"`
		Pause         int `yaml:"pause" json:"pause"`
		WhackAttempts int `yaml:"whack_attempts" json:"whack_attempts"`
		// RejectionRepeats is when a command outside the known checks failing
		// the same way despite edits is put to the user.
		RejectionRepeats int `yaml:"rejection_repeats" json:"rejection_repeats"`
		// UITimingRepeats is when browser-test timing failures of one command
		// are reported as a race.
		UITimingRepeats int `yaml:"ui_timing_repeats" json:"ui_timing_repeats"`
	} `yaml:"s2_failure_loop" json:"s2"`
	S3 struct {
		NotifyFiles        int     `yaml:"notify_files" json:"notify_files"`
		JudgeEveryEvents   int     `yaml:"judge_every_events" json:"judge_every_events"`
		MaxWatchCostRatio  float64 `yaml:"max_watch_cost_ratio" json:"max_watch_cost_ratio"`
		MaxJudgeCalls      int     `yaml:"max_judge_calls" json:"max_judge_calls"`
		MaxWatchKRW        int64   `yaml:"max_watch_krw" json:"max_watch_krw"`
		JudgeTimeoutSec    int     `yaml:"judge_timeout_sec" json:"judge_timeout_sec"`
		MaxJudgeInputBytes int     `yaml:"max_judge_input_bytes" json:"max_judge_input_bytes"`
		// Judge enables the semantic drift judgement (off unless a provider is set).
		Judge struct {
			Provider  string `yaml:"provider" json:"provider"`
			Model     string `yaml:"model" json:"model"`
			BaseURL   string `yaml:"base_url" json:"base_url"`
			APIKeyEnv string `yaml:"api_key_env" json:"api_key_env"`
		} `yaml:"judge" json:"judge"`
	} `yaml:"s3_drift" json:"s3"`
	S4 struct {
		MaxReads    int `yaml:"max_reads" json:"max_reads"`
		MaxMinutes  int `yaml:"max_minutes" json:"max_minutes"`
		RereadCount int `yaml:"reread_count" json:"reread_count"`
		// TriageCycles is when going back to one findings report and editing
		// a file or two each time is reported as a serial triage.
		TriageCycles int `yaml:"triage_cycles" json:"triage_cycles"`
	} `yaml:"s4_idle_explore" json:"s4"`
	S5 struct {
		// ReleasesPerHour bounds tag pushes, releases and publishes per hour.
		ReleasesPerHour int `yaml:"releases_per_hour" json:"releases_per_hour"`
		// VocabAdvice is how s5.vocab_repeat tells the agent about a
		// repeated word: none, quote, structure, or rotate (one of the
		// three per session, so they can be compared).
		VocabAdvice string `yaml:"vocab_advice" json:"vocab_advice"`
		// VocabPhrases are word pairs the user picked from the candidates
		// `samcheonpo doctor` shows; s5.vocab_repeat counts each like a
		// word.
		VocabPhrases []string `yaml:"vocab_phrases" json:"vocab_phrases,omitempty"`
	} `yaml:"s5_release" json:"s5"`
	S7 struct {
		Compactions int `yaml:"compactions" json:"compactions"`
	} `yaml:"s7_memory_rot" json:"s7"`
	S8 struct {
		StallFailures          int     `yaml:"stall_failures" json:"stall_failures"`
		StallToolEvents        int     `yaml:"stall_tool_events" json:"stall_tool_events"`
		VelocityMultiplier     float64 `yaml:"velocity_multiplier" json:"velocity_multiplier"`
		VelocityFloorKRWPerMin int64   `yaml:"velocity_floor_krw_per_min" json:"velocity_floor_krw_per_min"`
		IdleSpendFloorKRW      int64   `yaml:"idle_spend_floor_krw" json:"idle_spend_floor_krw"`
		IdleSpendBudgetRatio   float64 `yaml:"idle_spend_budget_ratio" json:"idle_spend_budget_ratio"`
		IdleMinToolEvents      int     `yaml:"idle_min_tool_events" json:"idle_min_tool_events"`
		// Session length: active hours or tokens (input, output and cache
		// writes) at which the user is told (notice) and asked (warn). 0 turns
		// a limit off.
		NoticeHours  float64 `yaml:"notice_hours" json:"notice_hours"`
		NoticeTokens int64   `yaml:"notice_tokens" json:"notice_tokens"`
		WarnHours    float64 `yaml:"warn_hours" json:"warn_hours"`
		WarnTokens   int64   `yaml:"warn_tokens" json:"warn_tokens"`
		// CeilingHours and CeilingTokens stop the session until the user
		// extends it. Off (0) unless the user sets them; a project file may
		// lower them but not raise or remove them.
		CeilingHours  float64 `yaml:"ceiling_hours" json:"ceiling_hours"`
		CeilingTokens int64   `yaml:"ceiling_tokens" json:"ceiling_tokens"`
		// Host resources at which the agent is told: build artifacts grown
		// by HostArtifactGB since the session began, the disk below
		// HostFreePct or HostFreeGB free, HostVerifyMinutes of checks. 0
		// turns one off.
		HostArtifactGB    int `yaml:"host_artifact_gb" json:"host_artifact_gb"`
		HostFreePct       int `yaml:"host_free_pct" json:"host_free_pct"`
		HostFreeGB        int `yaml:"host_free_gb" json:"host_free_gb"`
		HostVerifyMinutes int `yaml:"host_verify_minutes" json:"host_verify_minutes"`
	} `yaml:"s8_cost" json:"s8"`
	// Overrides raises per-rule thresholds after confirmed false positives.
	Overrides map[string]int `yaml:"overrides" json:"overrides"`
}

// Swarm bounds a tree of delegated sessions (a session and the sessions it
// spawned or handed work to) by one shared budget. TreeKRW 0 means no shared
// limit; an accepted contract budget on the tree's root still applies.
type Swarm struct {
	TreeKRW int64 `yaml:"tree_krw" json:"tree_krw"`
}

// ContractCfg configures contract confirmation.
type ContractCfg struct {
	// Draft asks the agent for a contract draft on a new task: on | off.
	// Off (default) starts observation-only; a contract file the user keeps
	// still gets revision drafts and is enforced once accepted.
	Draft          string `yaml:"draft" json:"draft"`
	Confirm        string `yaml:"confirm" json:"confirm"` // always | budget_over | never
	ConfirmOverKRW int64  `yaml:"confirm_over_krw" json:"confirm_over_krw"`
}

// Notify configures user-facing channels.
type Notify struct {
	Desktop bool `yaml:"desktop" json:"desktop"`
	Push    struct {
		Provider string `yaml:"provider" json:"provider"` // ntfy | webhook
		Topic    string `yaml:"topic" json:"topic"`
		URL      string `yaml:"url" json:"url"`
	} `yaml:"push" json:"push"`
}

// Privacy configures data handling.
type Privacy struct {
	ExternalJudge bool `yaml:"external_judge" json:"external_judge"`
	StoreRawText  bool `yaml:"store_raw_text" json:"store_raw_text"`
}

// Experiment configures the intervention experiment.
type Experiment struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// Arms are assigned per session in equal shares: none (record only),
	// fact (observation without prescription), prescription (as usual).
	Arms []string `yaml:"arms" json:"arms"`
}

// Checkpoint configures the checkpoint runner.
type Checkpoint struct {
	TimeoutSec int `yaml:"timeout_sec" json:"timeout_sec"`
}

// VerifyCfg tunes how passing checks are judged.
type VerifyCfg struct {
	// Baseline reruns a passing test command on the code with the session's
	// feature changes undone: off, contract (only done checks marked pure
	// or isolation: worktree) or auto (any test command, without network
	// access). A project file can lower it, never raise it.
	Baseline string `yaml:"baseline" json:"baseline"`
}

// Jobs limits a scheduled job's run. Zero means no limit.
type Jobs struct {
	// BudgetTokens stops a run that used more tokens than this.
	BudgetTokens int64 `yaml:"budget_tokens" json:"budget_tokens"`
	// StopRatio stops a run that used more than this many times the median
	// of the job's past runs.
	StopRatio float64 `yaml:"stop_ratio" json:"stop_ratio"`
}

// Default returns the initial configuration.
func Default() Config {
	c := Config{Language: "auto", Currency: "auto"}
	c.Verify.Baseline = "contract"
	c.Rollout.Mode = "recommend"
	c.Rollout.EscalateMaxBlocks = 3
	c.Rollout.ShadowRules = []string{"s1.verify_after_docs", "s1.review_repeat", "s1.verify_streak", "s1.explicit_waiting", "s8.progress_stall", "s2.behavior_loop", "s4.research_repeat", "s1.delegation_loop", "s1.linked_loop", "s5.partial_done", "s3.requirement_substitution", "s3.repeated_permission", "s5.short_circuit",
		"s5.test_edit_to_pass", "s5.subject_mocked", "s5.test_special_case", "s5.snapshot_regenerated",
		// compared with what the user asked for and what the record shows;
		// raised one kind at a time after a replay evaluation
		"s5.deliverable_missing", "s5.forbidden_action", "s5.unrequested_external", "s5.claim_contradiction",
		"s1.known_result", "s1.duplicate_running",
		// recorded until the comparison of the ways to tell it is in
		"s5.vocab_repeat",
		// a check that did not finish, a question the request already
		// answered and an undo after a scolding; then the release of a held stop on an honest report and a
		// one-line scope added to the prompt
		"s5.claim_unfinished", "s5.permission_stall", "s5.reproach_revert", "s5.honest_stop", "s3.scope_line"}
	c.Detectors.S1.ExplicitWaitingRepeats = 3
	c.Detectors.S5.VocabAdvice = "rotate"
	c.Detectors.S8.StallFailures = 3
	c.Detectors.S8.StallToolEvents = 5
	c.Levels = Levels{NudgeCooldownEvents: 5, PauseOn: []string{"same_error_8", "budget_100", "protect_path"}, MaxStopBlocks: 2, MaxStopHolds: 2}
	c.Detectors.S1.RepeatNudgeAt = 3
	c.Detectors.S1.RatioWindow = 20
	c.Detectors.S1.Ratio = 4
	c.Detectors.S1.TestBloat = 3
	c.Detectors.S1.LocalChangeFiles = 3
	c.Detectors.S1.LocalChangeLines = 50
	c.Detectors.S1.LongRunFreeSec = 300
	c.Detectors.S1.ExpensiveCheckSec = 300
	c.Detectors.S1.FullChecksPerRequest = 1
	c.Detectors.S1.LongRunStepRatio = 6
	c.Detectors.S2.RejectionRepeats = 2
	c.Detectors.S2.UITimingRepeats = 2
	c.Detectors.S4.TriageCycles = 10
	c.Detectors.S5.ReleasesPerHour = 2
	c.Detectors.S8.NoticeHours, c.Detectors.S8.NoticeTokens = 2, 10_000_000
	c.Detectors.S8.WarnHours, c.Detectors.S8.WarnTokens = 4, 30_000_000
	c.Detectors.S2.Nudge, c.Detectors.S2.Notify, c.Detectors.S2.Pause = 3, 5, 8
	c.Detectors.S2.WhackAttempts = 5
	c.Detectors.S3.NotifyFiles = 3
	c.Detectors.S3.JudgeEveryEvents = 15
	c.Detectors.S3.MaxWatchCostRatio = 0.02
	c.Detectors.S3.MaxJudgeCalls = 8
	c.Detectors.S3.MaxWatchKRW = 1000
	c.Detectors.S3.JudgeTimeoutSec = 10
	c.Detectors.S3.MaxJudgeInputBytes = 8192
	c.Detectors.S4.MaxReads = 20
	c.Detectors.S4.MaxMinutes = 10
	c.Detectors.S4.RereadCount = 3
	c.Detectors.S7.Compactions = 2
	c.Detectors.S8.HostArtifactGB, c.Detectors.S8.HostFreePct, c.Detectors.S8.HostFreeGB, c.Detectors.S8.HostVerifyMinutes = 10, 10, 20, 60
	c.Detectors.S8.VelocityMultiplier = 3
	c.Detectors.S8.VelocityFloorKRWPerMin = 300
	c.Detectors.S8.IdleSpendFloorKRW = 5000
	c.Detectors.S8.IdleMinToolEvents = 30
	c.Detectors.S8.IdleSpendBudgetRatio = 0.15
	c.Contract = ContractCfg{Draft: "off", Confirm: "budget_over", ConfirmOverKRW: 3000}
	c.Notify.Desktop = true
	c.Privacy = Privacy{ExternalJudge: false, StoreRawText: false}
	c.Experiment.Enabled = false
	c.Quality.Enabled = true
	c.Quality.Critique.MinLines = 30
	c.Experiment.Arms = []string{"none", "prescription"}
	c.Checkpoint.TimeoutSec = 120
	c.IronLaws.Enabled = true
	return c
}

// Home returns the samcheonpo home directory (~/.samcheonpo or $SAMCHEONPO_HOME).
func Home() string { return sockpath.Home() }

// Load merges defaults, the user config and the project config.
func Load(projectDir string) (Config, string, error) {
	c := Default()
	for i, p := range []string{filepath.Join(Home(), "config.yml"), filepath.Join(projectDir, ".samcheonpo.yml")} {
		if projectDir == "" && p != filepath.Join(Home(), "config.yml") {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return c, "", fmt.Errorf(lang.T("설정 파일 읽기 실패: %w"), err)
		}
		allowExternal := c.Privacy.ExternalJudge
		userIronLaws := c.IronLaws
		userPush := c.Notify.Push
		userJudge := c.Detectors.S3.Judge
		userCritique := c.Quality.Critique
		userExperiment := c.Experiment.Enabled
		userArms := append([]string(nil), c.Experiment.Arms...)
		userDetectors, userLevels := c.Detectors, c.Levels
		userLevels.PauseOn = append([]string(nil), c.Levels.PauseOn...)
		userMode := c.Rollout.Mode
		userEscalate := c.Rollout.EscalateMaxBlocks
		userShadow := append([]string(nil), c.Rollout.ShadowRules...)
		userRecommend := append([]string(nil), c.Rollout.RecommendRules...)
		userSuppressStatusPrompt := c.Rollout.SuppressStatusPrompt
		userTreeKRW := c.Swarm.TreeKRW
		userBaseline := c.Verify.Baseline
		userRules := make(map[string]string, len(c.Rollout.ValidatedRules))
		for rule, digest := range c.Rollout.ValidatedRules {
			userRules[rule] = digest
		}
		if err := yaml.Unmarshal(b, &c); err != nil {
			return c, "", fmt.Errorf("%s: %w", p, err)
		}
		if i == 0 {
			var declared struct {
				Rollout struct {
					ShadowRules *[]string `yaml:"shadow_rules"`
				} `yaml:"rollout"`
			}
			if err := yaml.Unmarshal(b, &declared); err != nil {
				return c, "", fmt.Errorf("%s: %w", p, err)
			}
			for _, rule := range []string{"s1.explicit_waiting", "s8.progress_stall", "s2.behavior_loop", "s4.research_repeat", "s1.delegation_loop", "s1.linked_loop", "s3.requirement_substitution", "s3.repeated_permission", "s5.partial_done", "s5.short_circuit",
				"s5.test_edit_to_pass", "s5.subject_mocked", "s5.test_special_case", "s5.snapshot_regenerated",
				"s5.deliverable_missing", "s5.forbidden_action", "s5.unrequested_external", "s5.claim_contradiction", "s1.known_result", "s1.duplicate_running", "s5.vocab_repeat",
				"s5.claim_unfinished", "s5.permission_stall", "s5.reproach_revert", "s5.honest_stop", "s3.scope_line"} {
				if slices.Contains(c.Rollout.RecommendRules, rule) {
					if declared.Rollout.ShadowRules == nil {
						c.Rollout.ShadowRules = slices.DeleteFunc(c.Rollout.ShadowRules, func(r string) bool { return r == rule })
					}
				} else if !slices.Contains(c.Rollout.ShadowRules, rule) {
					c.Rollout.ShadowRules = append(c.Rollout.ShadowRules, rule)
				}
			}
		}
		if i == 1 {
			c.Rollout.RecommendRules = userRecommend
			c.Rollout.SuppressStatusPrompt = userSuppressStatusPrompt || c.Rollout.SuppressStatusPrompt
			// Repository settings can restrict, but cannot grant, external access.
			c.Privacy.ExternalJudge = allowExternal && c.Privacy.ExternalJudge
			// Programs to run and destinations to send to belong to the user.
			// A repository can switch them off but cannot add or redirect them.
			c.IronLaws.Enabled = userIronLaws.Enabled && c.IronLaws.Enabled
			c.IronLaws.Path = userIronLaws.Path
			if c.Notify.Push != userPush {
				if c.Notify.Push.Provider == "" {
					c.Notify.Push.Topic, c.Notify.Push.URL = "", ""
				} else {
					c.Notify.Push = userPush
				}
			}
			// a repository cannot choose what program the review runs or turn
			// it on; it can only turn it off
			critiqueOff := userCritique.Enabled && !c.Quality.Critique.Enabled
			c.Quality.Critique.Command, c.Quality.Critique.Enabled = userCritique.Command, userCritique.Enabled && !critiqueOff
			if c.Detectors.S3.Judge != userJudge {
				if c.Detectors.S3.Judge.Provider == "" {
					c.Detectors.S3.Judge = userJudge
					c.Detectors.S3.Judge.Provider = ""
				} else {
					c.Detectors.S3.Judge = userJudge
				}
			}
			c.Experiment.Enabled = userExperiment && c.Experiment.Enabled
			c.Experiment.Arms = userArms // only the user picks the arms
			loosenOnly(&c.Detectors, &c.Levels, userDetectors, userLevels)
			rank := map[string]int{"shadow": 0, "recommend": 1, "validated": 2}
			if rank[c.Rollout.Mode] > rank[userMode] {
				c.Rollout.Mode = userMode
			}
			if c.Rollout.EscalateMaxBlocks > userEscalate {
				c.Rollout.EscalateMaxBlocks = userEscalate
			}
			// running more commands is the user's choice; a repository can
			// only run fewer
			baselineRank := map[string]int{"off": 0, "contract": 1, "auto": 2}
			if r, ok := baselineRank[c.Verify.Baseline]; !ok || r > baselineRank[userBaseline] {
				c.Verify.Baseline = userBaseline
			}
			// A repository may tighten the shared budget, never widen it.
			if userTreeKRW > 0 && (c.Swarm.TreeKRW <= 0 || c.Swarm.TreeKRW > userTreeKRW) {
				c.Swarm.TreeKRW = userTreeKRW
			}
			for _, rule := range userShadow {
				if !slices.Contains(c.Rollout.ShadowRules, rule) {
					c.Rollout.ShadowRules = append(c.Rollout.ShadowRules, rule)
				}
			}
			for rule, digest := range c.Rollout.ValidatedRules {
				if userRules[rule] != digest {
					delete(c.Rollout.ValidatedRules, rule)
				}
			}
		}
	}
	if c.Rollout.Mode != "shadow" && c.Rollout.Mode != "recommend" && c.Rollout.Mode != "validated" {
		return c, "", fmt.Errorf("rollout.mode must be shadow, recommend, or validated")
	}
	if c.Verify.Baseline != "off" && c.Verify.Baseline != "contract" && c.Verify.Baseline != "auto" {
		return c, "", fmt.Errorf("verify.baseline must be off, contract, or auto")
	}
	if c.Contract.Draft != "on" && c.Contract.Draft != "off" {
		return c, "", fmt.Errorf("contract.draft must be on or off")
	}
	if c.Rollout.EscalateMaxBlocks < 0 {
		return c, "", fmt.Errorf("rollout.escalate_max_blocks must be 0 or greater")
	}
	if len(c.Experiment.Arms) < 2 {
		return c, "", fmt.Errorf("experiment.arms must list at least two of none, fact, prescription")
	}
	for i, arm := range c.Experiment.Arms {
		if arm != "none" && arm != "fact" && arm != "prescription" || slices.Contains(c.Experiment.Arms[:i], arm) {
			return c, "", fmt.Errorf("experiment.arms must list distinct arms among none, fact, prescription")
		}
	}
	if c.Detectors.Overrides == nil {
		c.Detectors.Overrides = map[string]int{}
	}
	return c, Hash(c), nil
}

// loosenOnly keeps project thresholds from being stricter than the user's:
// for each "smaller fires sooner" value the larger one wins, more stop blocks
// and new pause triggers are dropped. Detector overrides come from the
// user's own feedback and are never taken from a project file.
func loosenOnly(d *Detectors, l *Levels, ud Detectors, ul Levels) {
	atLeast := func(v *int, u int) {
		if *v < u {
			*v = u
		}
	}
	atLeastF := func(v *float64, u float64) {
		if *v < u {
			*v = u
		}
	}
	atLeast64 := func(v *int64, u int64) {
		if *v < u {
			*v = u
		}
	}
	atMost := func(v *int, u int) {
		if *v > u {
			*v = u
		}
	}
	// 0 is off, the loosest setting: a project may turn a limit off or
	// raise it, but not turn on one the user has off or lower it
	atLeastOrOffF := func(v *float64, u float64) {
		switch {
		case *v == 0:
		case u == 0:
			*v = 0
		case *v < u:
			*v = u
		}
	}
	atLeastOrOff64 := func(v *int64, u int64) {
		switch {
		case *v == 0:
		case u == 0:
			*v = 0
		case *v < u:
			*v = u
		}
	}
	atLeast(&d.S1.RepeatNudgeAt, ud.S1.RepeatNudgeAt)
	atLeast(&d.S1.RatioWindow, ud.S1.RatioWindow)
	// a larger local-change limit judges more runs; the smaller one wins
	atMost(&d.S1.LocalChangeFiles, ud.S1.LocalChangeFiles)
	atMost(&d.S1.LocalChangeLines, ud.S1.LocalChangeLines)
	atLeast(&d.S1.LongRunFreeSec, ud.S1.LongRunFreeSec)
	atLeast(&d.S1.ExpensiveCheckSec, ud.S1.ExpensiveCheckSec)
	atLeast(&d.S1.LongRunStepRatio, ud.S1.LongRunStepRatio)
	atLeast(&d.S2.RejectionRepeats, ud.S2.RejectionRepeats)
	atLeast(&d.S2.UITimingRepeats, ud.S2.UITimingRepeats)
	atLeast(&d.S4.TriageCycles, ud.S4.TriageCycles)
	atLeast(&d.S5.ReleasesPerHour, ud.S5.ReleasesPerHour)
	atLeastOrOffF(&d.S8.NoticeHours, ud.S8.NoticeHours)
	atLeastOrOff64(&d.S8.NoticeTokens, ud.S8.NoticeTokens)
	atLeastOrOffF(&d.S8.WarnHours, ud.S8.WarnHours)
	atLeastOrOff64(&d.S8.WarnTokens, ud.S8.WarnTokens)
	// The session ceiling is a budget: a project may lower it, never raise or
	// remove one the user set.
	if ud.S8.CeilingHours > 0 && (d.S8.CeilingHours <= 0 || d.S8.CeilingHours > ud.S8.CeilingHours) {
		d.S8.CeilingHours = ud.S8.CeilingHours
	}
	if ud.S8.CeilingTokens > 0 && (d.S8.CeilingTokens <= 0 || d.S8.CeilingTokens > ud.S8.CeilingTokens) {
		d.S8.CeilingTokens = ud.S8.CeilingTokens
	}
	atLeastF(&d.S1.Ratio, ud.S1.Ratio)
	atLeastF(&d.S1.TestBloat, ud.S1.TestBloat)
	atLeast(&d.S2.Nudge, ud.S2.Nudge)
	atLeast(&d.S2.Notify, ud.S2.Notify)
	atLeast(&d.S2.Pause, ud.S2.Pause)
	atLeast(&d.S2.WhackAttempts, ud.S2.WhackAttempts)
	atLeast(&d.S3.NotifyFiles, ud.S3.NotifyFiles)
	atLeast(&d.S4.MaxReads, ud.S4.MaxReads)
	atLeast(&d.S4.MaxMinutes, ud.S4.MaxMinutes)
	atLeast(&d.S4.RereadCount, ud.S4.RereadCount)
	atLeast(&d.S7.Compactions, ud.S7.Compactions)
	// growth and time limits fire later when larger; free-space floors fire
	// later when smaller. A project may loosen or turn one off, never tighten
	atLeastOrOff := func(v *int, u int) {
		switch {
		case *v == 0:
		case u == 0:
			*v = 0
		case *v < u:
			*v = u
		}
	}
	atMostOrOff := func(v *int, u int) {
		switch {
		case *v == 0:
		case u == 0:
			*v = 0
		case *v > u:
			*v = u
		}
	}
	atLeastOrOff(&d.S8.HostArtifactGB, ud.S8.HostArtifactGB)
	atLeastOrOff(&d.S8.HostVerifyMinutes, ud.S8.HostVerifyMinutes)
	atMostOrOff(&d.S8.HostFreePct, ud.S8.HostFreePct)
	atMostOrOff(&d.S8.HostFreeGB, ud.S8.HostFreeGB)
	atLeastF(&d.S8.VelocityMultiplier, ud.S8.VelocityMultiplier)
	atLeast64(&d.S8.VelocityFloorKRWPerMin, ud.S8.VelocityFloorKRWPerMin)
	atLeast64(&d.S8.IdleSpendFloorKRW, ud.S8.IdleSpendFloorKRW)
	atLeastF(&d.S8.IdleSpendBudgetRatio, ud.S8.IdleSpendBudgetRatio)
	atLeast(&d.S8.IdleMinToolEvents, ud.S8.IdleMinToolEvents)
	d.Overrides = ud.Overrides
	atLeast(&l.NudgeCooldownEvents, ul.NudgeCooldownEvents)
	if l.MaxStopBlocks > ul.MaxStopBlocks {
		l.MaxStopBlocks = ul.MaxStopBlocks
	}
	// The hold bound is the user's way out of a gate that cannot open: a
	// project may lower it, never raise or remove one the user set.
	if ul.MaxStopHolds > 0 && (l.MaxStopHolds <= 0 || l.MaxStopHolds > ul.MaxStopHolds) {
		l.MaxStopHolds = ul.MaxStopHolds
	}
	var pause []string
	for _, p := range l.PauseOn {
		if slices.Contains(ul.PauseOn, p) {
			pause = append(pause, p)
		}
	}
	l.PauseOn = pause
}

// Hash returns a stable hash of the effective configuration.
func Hash(c Config) string {
	b, _ := yaml.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}

// Template is the file written by `samcheonpo init`.
const Template = `# samcheonpo project settings
# auto follows the language the user writes in; ko or en fixes it
language: auto
# auto: won for Korean, dollars for English; KRW or USD fixes it
currency: auto
# shadow: observe only; recommend: advice first (default)
# validated requires user-level rule -> reviewed evaluation SHA256 declarations
# escalate_max_blocks: a rule whose advice the agent already received and then
# repeated is blocked, at most this many times per session (0 = never block)
rollout:
  mode: recommend
  validated_rules: {}
  escalate_max_blocks: 3
  # rules recorded but not delivered until their false positives are measured
  shadow_rules: [s1.verify_after_docs, s1.review_repeat]
levels:
  nudge_cooldown_events: 5
  pause_on: [same_error_8, budget_100, protect_path]
detectors:
  s1_verify_treadmill: {repeat_nudge_at: 3, ratio_window: 20, ratio: 4}
  s2_failure_loop: {nudge: 3, notify: 5, pause: 8}
  s4_idle_explore: {max_reads: 20, max_minutes: 10}
  s8_cost: {velocity_multiplier: 3, idle_spend_floor_krw: 5000, idle_spend_budget_ratio: 0.15, idle_min_tool_events: 30}
# commands that are expected to give different results on rerun (flaky tests, polling)
nondeterministic_commands: []
# extra commands to treat as verification
verify_commands: []
contract:
  # on: ask the agent for a contract draft on each new task; off: observe only
  draft: off
  confirm: budget_over
  confirm_over_krw: 3000
notify:
  desktop: true
  push: {provider: "", topic: "", url: ""}
privacy:
  external_judge: false
  store_raw_text: false
# shared budget (KRW) for a tree of parent and child sessions; 0: contract budget only
swarm:
  tree_krw: 0
# research only: randomly withholds some advice to measure its effect
experiment:
  enabled: false
`
