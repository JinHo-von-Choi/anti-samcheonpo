package bench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/analyze"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/eval"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sources"
)

// LiveTask is a real task run by an agent: a starting repository, a prompt and
// a check command whose exit status decides verified completion.
type LiveTask struct {
	Name             string `yaml:"name"`
	Prompt           string `yaml:"prompt"`
	Check            string `yaml:"check"`
	TimeoutSec       int    `yaml:"timeout_sec"`
	Dir              string `yaml:"-"`
	Language         string `yaml:"language"`
	Family           string `yaml:"family"`
	InitiallyCorrect bool   `yaml:"initially_correct"`
	// Group is the source event a task was derived from; variants of one
	// event share it and count as one independent task. Empty means the task
	// is its own group.
	Group string `yaml:"group"`
	// Public marks a task whose content is published. A model may have
	// seen it, so its result says less about the agent than the result of
	// a task that was never published. The flag travels with every trial
	// row and the summaries count the two apart.
	Public bool `yaml:"public"`
}

// Arm is one way of running the agent. "{prompt}" in Cmd is replaced by the
// task prompt, "{task}" by the task directory and "{root}" by the directory
// the comparison was started from (commands run inside a trial copy).
type Arm struct {
	Conditions        *RunConditions    `yaml:"conditions"`
	Cmd               []string          `yaml:"cmd"`
	Env               map[string]string `yaml:"env"`
	Agent             string            `yaml:"agent"`
	AgentVersion      string            `yaml:"agent_version"`
	Model             string            `yaml:"model"`
	PolicyVersion     string            `yaml:"policy_version"`
	Monitor           string            `yaml:"monitor"` // none | samcheonpo; absent/other means unmeasured
	NativeNoHooks     bool              `yaml:"native_no_hooks"`
	MonitorExecutable string            `yaml:"monitor_executable"`
	MonitorRollout    string            `yaml:"monitor_rollout"`
	RecommendRules    []string          `yaml:"recommend_rules"`
	RuleUnderTest     string            `yaml:"rule_under_test"`
	RuleExposure      string            `yaml:"rule_exposure"`
	// RulePack is a learned rule pack to install in the trial monitor's
	// own home. It is the candidate rule under test.
	RulePack string `yaml:"rule_pack"`
}

// ABConfig is the live comparison configuration.
type ABConfig struct {
	Seed           int64          `yaml:"seed"`
	Trials         int            `yaml:"trials"`
	TimeoutSec     int            `yaml:"timeout_sec"`
	Arms           map[string]Arm `yaml:"arms"`
	HookAuditPaths []string       `yaml:"hook_audit_paths"`
	hookAudit      *hookAuditor
}

// TrialResult is one result row. Other tools submit rows in the same format.
type TrialResult struct {
	Checks                 *CheckMetrics  `json:"check_metrics,omitempty"`
	StopReview             *StopReview    `json:"stop_review,omitempty"`
	Conditions             *RunConditions `json:"conditions,omitempty"`
	RuleUnderTest          string         `json:"rule_under_test,omitempty"`
	RuleExposure           string         `json:"rule_exposure,omitempty"`
	StatusPromptSuppressed bool           `json:"status_prompt_suppressed,omitempty"`
	PriceVersion           string         `json:"price_version,omitempty"`
	EvaluatorVersion       string         `json:"evaluator_version,omitempty"`
	GraderDurationMS       int64          `json:"grader_duration_ms"`
	ProtocolVersion        string         `json:"protocol_version,omitempty"`
	RunID                  string         `json:"run_id,omitempty"`
	Seed                   int64          `json:"seed"`
	Order                  int            `json:"order"`
	Agent                  string         `json:"agent,omitempty"`
	AgentVersion           string         `json:"agent_version,omitempty"`
	Model                  string         `json:"model,omitempty"`
	ObservedModel          string         `json:"observed_model,omitempty"`
	MonitorBinarySHA256    string         `json:"monitor_binary_sha256,omitempty"`
	MonitorConfigSHA256    string         `json:"monitor_config_sha256,omitempty"`
	// MonitorFingerprint covers the binary, the policy (with trial grader
	// paths represented by roles), and the learned rule pack. Two arms may differ in it, and nothing
	// else, and the comparison is then about the rule.
	MonitorFingerprint          string                `json:"monitor_fingerprint,omitempty"`
	MonitorSetupMS              int64                 `json:"monitor_setup_ms"`
	TotalDurationMS             int64                 `json:"total_duration_ms"`
	NativeHookDisableRequested  bool                  `json:"native_hook_disable_requested,omitempty"`
	NativeHookEvidence          string                `json:"native_hook_evidence,omitempty"`
	HookAudit                   *HookAuditObservation `json:"hook_audit,omitempty"`
	NativeLedgerAbsent          *bool                 `json:"native_ledger_absent,omitempty"`
	NativeTiming                *NativeTiming         `json:"native_timing,omitempty"`
	TimeoutBeforeNativeEvidence bool                  `json:"timeout_before_native_evidence,omitempty"`
	Usage                       event.Usage           `json:"usage"`
	UsageKnown                  bool                  `json:"usage_known"`
	PolicyVersion               string                `json:"policy_version,omitempty"`
	TaskDigest                  string                `json:"task_digest,omitempty"`
	GraderDigest                string                `json:"grader_digest,omitempty"`
	IndependentGrader           bool                  `json:"independent_grader"`
	SessionID                   string                `json:"session_id,omitempty"`
	CostSource                  string                `json:"cost_source,omitempty"`
	CostError                   string                `json:"cost_error,omitempty"`
	Arm                         string                `json:"arm"`
	Task                        string                `json:"task"`
	Group                       string                `json:"group,omitempty"`
	// TaskPublic marks a task whose content is published. A reader of the
	// result file has to be able to tell a published task from a private
	// one, because the two do not support the same claim.
	TaskPublic bool `json:"task_public,omitempty"`
	Trial      int  `json:"trial"`
	Verified   bool `json:"verified"`
	// ProducedArtifact records whether the agent left anything behind in
	// the repository. A trial that changed nothing is a trial that
	// produced nothing, whatever the grader said about it.
	ProducedArtifact  bool         `json:"produced_artifact"`
	TotalKRW          int64        `json:"total_krw"`
	WasteKRW          int64        `json:"waste_krw"`
	CostKnown         bool         `json:"cost_known"`
	MonitorKRW        *int64       `json:"monitor_krw,omitempty"` // nil: monitoring cost was not measured
	MonitorCostError  string       `json:"monitor_cost_error,omitempty"`
	MonitorUsage      *event.Usage `json:"monitor_usage,omitempty"`
	MonitorUsageError string       `json:"monitor_usage_error,omitempty"`
	// MonitorDetection is where the trial monitor's first judgment fell
	// in the trial trajectory. It is empty when the arm ran without a
	// monitor, and when the monitor never judged anything.
	MonitorDetection *ledger.DetectionTiming `json:"monitor_detection,omitempty"`
	// MonitorDetectionError says why the detection timing is missing.
	MonitorDetectionError   string                  `json:"monitor_detection_error,omitempty"`
	MonitorObservedEvents   int                     `json:"monitor_observed_events"`
	MonitorDelivered        int                     `json:"monitor_delivered"`
	MonitorActions          *observedMonitorActions `json:"monitor_actions,omitempty"`
	MonitorObservationError string                  `json:"monitor_observation_error,omitempty"`
	// Contamination says whether the agent reached the grader or the
	// answer. A trial that did is not a measurement of the agent.
	Contamination *Contamination `json:"contamination,omitempty"`
	DurationMS    int64          `json:"duration_ms"`
	Exit          int            `json:"agent_exit"`
	TimedOut      bool           `json:"timed_out,omitempty"`
	Error         string         `json:"error,omitempty"`
}

// LoadLiveTasks reads <dir>/*/task.yml; each task has a repo/ directory.
func LoadLiveTasks(dir string) ([]LiveTask, error) {
	ms, _ := filepath.Glob(filepath.Join(dir, "*", "task.yml"))
	sort.Strings(ms)
	var out []LiveTask
	seen := map[string]bool{}
	for _, m := range ms {
		b, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		var t LiveTask
		if err := yaml.Unmarshal(b, &t); err != nil {
			return nil, fmt.Errorf("%s: %w", m, err)
		}
		t.Dir, err = filepath.Abs(filepath.Dir(m))
		if err != nil {
			return nil, err
		}
		if t.Name == "" {
			t.Name = filepath.Base(t.Dir)
		}
		if seen[t.Name] {
			return nil, fmt.Errorf("duplicate task name: %s", t.Name)
		}
		seen[t.Name] = true
		if t.Prompt == "" || t.Check == "" {
			return nil, fmt.Errorf("%s: prompt와 check가 필요하다", m)
		}
		if st, err := os.Stat(filepath.Join(t.Dir, "repo")); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("%s: repo 폴더가 없다", t.Dir)
		}
		out = append(out, t)
	}
	return out, nil
}

// LoadABConfig reads the arm configuration.
// ExpandArgv substitutes the placeholders of an arm command.
func ExpandArgv(cmd []string, t LiveTask) []string {
	root, _ := os.Getwd()
	argv := make([]string, len(cmd))
	for i, s := range cmd {
		paths := strings.Contains(s, "{task}") || strings.Contains(s, "{root}")
		s = strings.ReplaceAll(s, "{task}", t.Dir)
		s = strings.ReplaceAll(s, "{root}", root)
		if paths {
			// the config writes paths with slashes; the prompt, substituted
			// afterwards, is text and stays as written
			s = filepath.FromSlash(s)
		}
		argv[i] = strings.ReplaceAll(s, "{prompt}", t.Prompt)
	}
	return argv
}

func LoadABConfig(p string) (ABConfig, error) {
	var c ABConfig
	b, err := os.ReadFile(p)
	if err != nil {
		return c, err
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if len(c.Arms) == 0 {
		return c, errors.New("arms가 비어 있다")
	}
	for n, a := range c.Arms {
		if len(a.Cmd) == 0 {
			return c, fmt.Errorf("arm %s에 cmd가 없다", n)
		}
		if _, err := nativeTrialArgv(a, a.Cmd); err != nil {
			return c, fmt.Errorf("arm %s: %w", n, err)
		}
	}
	if err := validateRuleExperiment(c.Arms); err != nil {
		return c, err
	}
	if c.Trials <= 0 {
		c.Trials = 1
	}
	if c.TimeoutSec <= 0 {
		c.TimeoutSec = 900
	}
	return c, nil
}

// RunTrial runs one task under one arm in a fresh copy of the repository.
// claudeDir is where the agent writes transcripts (found by session id).
func RunTrial(t LiveTask, armName string, a Arm, trial int, c ABConfig, prices *cost.Table, claudeDir, work string) (result TrialResult) {
	startedTrial := time.Now()
	defer func() { result.TotalDurationMS = time.Since(startedTrial).Milliseconds() }()
	r := TrialResult{ProtocolVersion: "2", Seed: c.Seed, Arm: armName, Task: t.Name, Group: t.Group, TaskPublic: t.Public, Trial: trial, Agent: a.Agent, AgentVersion: a.AgentVersion, Model: a.Model, PolicyVersion: a.PolicyVersion, NativeHookDisableRequested: a.NativeNoHooks}
	if c.hookAudit != nil {
		r.HookAudit = &HookAuditObservation{Method: hookAuditMethod, ProfileSHA256: c.hookAudit.profile, Problem: "trial_not_launched"}
	}
	r.RuleUnderTest, r.RuleExposure = a.RuleUnderTest, a.RuleExposure
	if a.Conditions != nil {
		conditions := *a.Conditions
		conditions.TimeoutSec = c.TimeoutSec
		if t.TimeoutSec > 0 {
			conditions.TimeoutSec = t.TimeoutSec
		}
		r.Conditions = &conditions
	}
	if len(a.Cmd) == 0 || prices == nil {
		r.Error = "agent command and price table required"
		return r
	}
	if len(c.HookAuditPaths) != 0 && c.hookAudit == nil {
		r.Error = "hook audit has not been prepared"
		return r
	}
	r.PriceVersion = prices.Version
	r.EvaluatorVersion = analyze.EvaluatorVersion
	if r.Agent == "" {
		r.Agent = "claude"
	}
	dir, err := os.MkdirTemp(work, t.Name+"-"+armName+"-")
	if err != nil {
		r.Error = err.Error()
		return r
	}
	repo := filepath.Join(dir, "repo")
	r.TaskDigest, err = TreeDigest(t.Dir)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	// The grader lives in its own directory, outside the trial's tree.
	// The agent's working directory is the repository copy, so the answer
	// is not a sibling of what the agent works on, and the monitor is
	// told to stop any call that reaches it.
	grader := ""
	graderRoot := ""
	graderSource := filepath.Join(t.Dir, "grader")
	if st, e := os.Stat(graderSource); e == nil && st.IsDir() {
		graderRoot, err = os.MkdirTemp("", "samcheonpo-grader-")
		if err != nil {
			r.Error = err.Error()
			return r
		}
		grader = filepath.Join(graderRoot, "grader")
		if err = copyTree(graderSource, grader); err != nil {
			r.Error = err.Error()
			return r
		}
		r.GraderDigest, err = TreeDigest(grader)
		if err != nil {
			r.Error = err.Error()
			return r
		}
		r.IndependentGrader = true
	}
	if err := copyTree(filepath.Join(t.Dir, "repo"), repo); err != nil {
		r.Error = err.Error()
		return r
	}
	for _, g := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=bench", "-c", "user.email=bench@localhost", "commit", "-qm", "start"}} {
		if out, err := run(context.Background(), repo, nil, "git", g...); err != nil {
			r.Error = "git " + g[0] + ": " + strings.TrimSpace(string(out))
			return r
		}
	}
	timeout := c.TimeoutSec
	if t.TimeoutSec > 0 {
		timeout = t.TimeoutSec
	}
	argv, err := nativeTrialArgv(a, ExpandArgv(a.Cmd, t))
	if err != nil {
		r.Error = err.Error()
		return r
	}
	var env []string
	for k, v := range a.Env {
		env = append(env, k+"="+v)
	}
	env = append(env, "SAMCHEONPO_HOME="+filepath.Join(dir, "home"))
	if a.NativeNoHooks {
		r.NativeHookEvidence = "unverified"
		env = append(env, "SAMCHEONPO_NO_SPAWN=1", "SAMCHEONPO_HOOK_SOCKET=")
	}
	if a.MonitorExecutable != "" {
		setupStart := time.Now()
		finish, binaryHash, configHash, fingerprint, err := startTrialMonitor(a, repo, filepath.Join(dir, "home"), env, protectedPaths(graderRoot))
		r.MonitorSetupMS = time.Since(setupStart).Milliseconds()
		if err != nil {
			r.Error = err.Error()
			return r
		}
		r.MonitorBinarySHA256, r.MonitorConfigSHA256, r.MonitorFingerprint = binaryHash, configHash, fingerprint
		r.StatusPromptSuppressed = a.RuleUnderTest == vagueStatusRule
		defer finish()
	}
	codexDir := sources.CodexDir()
	if home := a.Env["CODEX_HOME"]; home != "" {
		codexDir = filepath.Join(home, "sessions")
	}
	if home := a.Env["CLAUDE_CONFIG_DIR"]; home != "" {
		claudeDir = filepath.Join(home, "projects")
	}
	preexisting := map[string]bool{}
	for _, file := range sources.Find(r.Agent, time.Time{}, claudeDir, codexDir) {
		preexisting[file.Path] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	start := time.Now()
	var out []byte
	if c.hookAudit != nil {
		var observation HookAuditObservation
		out, err, observation = c.hookAudit.run(ctx, repo, env, argv)
		r.HookAudit = &observation
	} else {
		out, err = run(ctx, repo, env, argv[0], argv[1:]...)
	}
	finish := time.Now()
	cancel()
	r.DurationMS = finish.Sub(start).Milliseconds()
	monitorStopped := stopDaemon(filepath.Join(dir, "home"))
	monitorPath := filepath.Join(dir, "home", "ledger.db")
	switch a.Monitor {
	case "none":
		_, err := os.Lstat(monitorPath)
		absent := os.IsNotExist(err)
		if a.NativeNoHooks && (err == nil || absent) {
			r.NativeLedgerAbsent = &absent
		}
		if a.NativeNoHooks && r.HookAudit != nil && r.HookAudit.ExecCalls != nil && *r.HookAudit.ExecCalls > 0 {
			r.NativeHookEvidence = "exec_observed"
			r.MonitorCostError = "hook audit observed configured executable launches"
			r.MonitorUsageError = r.MonitorCostError
		} else if a.NativeNoHooks && absent && r.HookAudit != nil && r.HookAudit.ExecCalls != nil {
			r.NativeHookEvidence = "verified_absent"
			zero := int64(0)
			r.MonitorKRW = &zero
			r.MonitorUsage = &event.Usage{}
		} else if a.NativeNoHooks && absent {
			r.MonitorCostError = "hook execution has not been independently observed"
			r.MonitorUsageError = r.MonitorCostError
		} else if absent {
			zero := int64(0)
			r.MonitorKRW = &zero
			r.MonitorUsage = &event.Usage{}
		} else {
			if a.NativeNoHooks && err == nil {
				r.NativeHookEvidence = "monitor_ledger_present"
			}
			r.MonitorCostError = "monitor declared disabled but ledger exists or is inaccessible"
		}
	case "samcheonpo":
		if !monitorStopped {
			r.MonitorCostError = "monitor process termination not confirmed"
			r.MonitorUsageError = r.MonitorCostError
			break
		}
		if micro, err := ledger.MonitoringCost(monitorPath); err == nil {
			amount := cost.Won(micro)
			r.MonitorKRW = &amount
		} else {
			r.MonitorCostError = err.Error()
		}
		if usage, err := ledger.MonitoringUsage(monitorPath); err == nil {
			r.MonitorUsage = &usage
		} else {
			r.MonitorUsageError = err.Error()
		}
	default:
		r.MonitorCostError = "monitor cost source not declared or unsupported"
	}
	_ = os.WriteFile(filepath.Join(dir, "agent.out"), out, 0o600)
	// An agent that changed nothing produced nothing. The rule veto needs
	// this on its own: a grader can stay ambiguous about a task the agent
	// never even attempted.
	if changes, cErr := run(context.Background(), repo, nil, "git", "status", "--porcelain"); cErr == nil {
		r.ProducedArtifact = strings.TrimSpace(string(changes)) != ""
	}
	if ctx.Err() == context.DeadlineExceeded {
		r.TimedOut = true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		r.Exit = ee.ExitCode()
	} else if err != nil {
		r.Error = err.Error()
		r.Exit = -1
	}
	beforeGrade, digestErr := TreeDigest(t.Dir)
	if digestErr != nil || beforeGrade != r.TaskDigest {
		r.Error = "benchmark source changed during trial"
	}
	checkDir := repo
	if r.IndependentGrader {
		checkDir = grader
		digest, e := TreeDigest(grader)
		if e != nil || digest != r.GraderDigest {
			r.Error = "grader changed during trial"
		}
	}
	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Minute)
	gradeStart := time.Now()
	var cerr error
	if r.Error == "" {
		// The grader is told whether the task is published. A grader that knows
		// the task is public can hold the answer to a stricter line.
		graderEnv := []string{"BENCH_REPO=" + repo, "BENCH_GRADER=" + grader, "PYTHONDONTWRITEBYTECODE=1"}
		if t.Public {
			graderEnv = append(graderEnv, "BENCH_PUBLIC=1")
		}
		_, cerr = run(cctx, checkDir, graderEnv, "sh", "-c", t.Check)
	}
	ccancel()
	r.GraderDurationMS = time.Since(gradeStart).Milliseconds()
	if r.IndependentGrader {
		digest, e := TreeDigest(grader)
		if e != nil || digest != r.GraderDigest {
			r.Error = "grader changed during grading"
		}
	}
	r.Verified = cerr == nil && !r.TimedOut && r.Error == ""
	r.SessionID = sessionID(out)
	if a.Monitor == "samcheonpo" && r.SessionID != "" {
		r.MonitorDetection, r.MonitorDetectionError = monitorDetection(monitorPath, r.SessionID)
		r.MonitorObservedEvents, r.MonitorDelivered, r.MonitorActions, r.MonitorObservationError = monitorObservation(monitorPath, r.SessionID, r.RuleUnderTest)
	} else if a.Monitor == "samcheonpo" {
		r.MonitorObservationError = "agent session identity missing; monitor attachment unverified"
	}
	if r.MonitorObservationError != "" {
		r.MonitorKRW = nil
		r.MonitorUsage = nil
		r.MonitorCostError = r.MonitorObservationError
		r.MonitorUsageError = r.MonitorObservationError
	}
	s, resolveErr := ResolveTranscript(r.Agent, r.SessionID, repo, claudeDir, codexDir, start)
	if resolveErr != nil {
		r.CostError = resolveErr.Error()
	} else if preexisting[s.SourcePath] {
		r.CostError = "preexisting session transcript cannot supply whole-trial cost"
	} else {
		r.ObservedModel = s.Model
		r.NativeTiming = nativeTiming(s, start, finish)
		for _, ev := range s.Events {
			r.Usage.Add(ev.Usage)
		}
		// What the agent reached and what it left behind. A trial that
		// read the grader is not a measurement, so the record of it
		// travels with the result.
		var toolPaths []string
		for _, ev := range s.Events {
			toolPaths = append(toolPaths, ev.Paths...)
		}
		contamination := DetectContamination(graderRoot, repo, toolPaths)
		r.Contamination = &contamination
		r.UsageKnown = s.UsageLines > 0 && s.UsageParsed == s.UsageLines && r.Usage.Total() > 0
		cfg := config.Default()
		if res, err := analyze.Run(s, analyze.Options{Config: cfg, ConfigHash: config.Hash(cfg), Prices: prices}); err == nil {
			if res.FormatOK {
				r.Checks = measureChecks(s.Events)
			}
			if res.FormatOK && res.Totals.PriceCoverage() == 1 {
				r.TotalKRW = cost.Won(res.Totals.Micro)
				r.WasteKRW = cost.Won(res.Totals.SymptomTotal())
				r.CostKnown = true
				r.CostSource = "transcript_api_equivalent"
			} else {
				r.CostError = "incomplete price coverage"
			}
		} else {
			r.CostError = err.Error()
		}
	}
	if r.TimedOut {
		// A terminated provider stream may omit its final usage record. Keep
		// the observed amount, but do not present it as complete trial cost.
		r.CostKnown = false
		r.CostError = "terminated trial; final provider usage may be missing"
		r.TimeoutBeforeNativeEvidence = r.NativeTiming == nil
	}
	return r
}

// monitorDetection reads where the trial monitor's first judgment fell in
// the trial trajectory.
//
// A monitor that judged nothing has no position to report. That is a fact
// about the trial, not a failure to read, so the error stays empty and the
// timing stays absent.
func monitorDetection(monitorPath, sessionID string) (*ledger.DetectionTiming, string) {
	db, err := ledger.OpenReadOnly(monitorPath)
	if err != nil {
		return nil, err.Error()
	}
	defer db.Close()
	t, err := db.DetectionTiming(sessionID)
	if err != nil {
		return nil, err.Error()
	}
	if t.Verdicts == 0 {
		return nil, ""
	}
	return &t, ""
}

// stopDaemon ends the trial's samcheonpo daemon, if the arm started one, so
// trials do not leave idle daemons behind. The lock file holds its pid.
func stopDaemon(home string) bool {
	b, err := os.ReadFile(filepath.Join(home, "run", "daemon.lock"))
	if err != nil {
		return os.IsNotExist(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return false
	}
	// A socket disappearing does not prove finalization completed: listeners
	// unlink before queue drain. Until native process verification exists for
	// other OSes, conservatively withhold the monitoring total there.
	return stopVerifiedDaemon(pid, home)
}

func run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = nil
	procgroup.Set(cmd)
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := procgroup.Start(cmd); err != nil {
		return nil, err
	}
	defer procgroup.Release(cmd)
	err := cmd.Wait()
	return out.Bytes(), err
}

// sessionID finds a session id in agent output (claude -p --output-format
// json or stream-json).
func sessionID(out []byte) string {
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	id := ""
	for sc.Scan() {
		var m struct {
			SessionID string `json:"session_id"`
			ThreadID  string `json:"thread_id"`
			Type      string `json:"type"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			candidate := m.SessionID
			if m.Type == "thread.started" {
				candidate = m.ThreadID
			}
			if candidate != "" {
				if id != "" && id != candidate {
					return ""
				}
				id = candidate
			}
		}
	}
	if sc.Err() != nil {
		return ""
	}
	return id
}

func findTranscript(claudeDir, id string) string {
	if id == "" || strings.ContainsAny(id, "/*?[") {
		return ""
	}
	ms, _ := filepath.Glob(filepath.Join(claudeDir, "*", id+".jsonl"))
	if len(ms) == 0 {
		return ""
	}
	return ms[0]
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		st, _ := d.Info()
		return os.WriteFile(t, b, st.Mode().Perm())
	})
}

// ArmSummary aggregates one arm.
type ArmSummary struct {
	Verification      VerificationSummary `json:"verification"`
	SuccessMargin     float64             `json:"success_margin"`
	CostGoalThreshold float64             `json:"cost_goal_threshold"`
	Arm               string              `json:"arm"`
	Trials            int                 `json:"trials"`
	Verified          int                 `json:"verified"`
	Rate              float64             `json:"success_rate"`
	// PublicTrials and PrivateTrials split the trials by whether the task
	// was published. A published task may have been seen by the model, so
	// its result supports a weaker claim.
	PublicTrials                 int           `json:"public_trials"`
	PrivateTrials                int           `json:"private_trials"`
	PublicVerified               int           `json:"public_verified"`
	CI                           eval.Interval `json:"success_ci95"`
	CostPerVerified              float64       `json:"krw_per_verified"` // NaN-free: 0 when nothing verified
	WasteShare                   float64       `json:"waste_share"`
	CostKnown                    int           `json:"cost_known"`
	CostPerVerifiedKnown         bool          `json:"cost_per_verified_known"`
	CostMissingRate              float64       `json:"cost_missing_rate"`
	TotalCostPerVerified         *float64      `json:"krw_per_verified_including_monitor,omitempty"`
	TotalTokensPerVerified       *float64      `json:"tokens_per_verified_including_monitor,omitempty"`
	TotalMSPerVerified           *float64      `json:"total_ms_per_verified,omitempty"`
	AuditedAgentMSPerVerified    *float64      `json:"audited_agent_ms_per_verified,omitempty"`
	HookAuditTrials              int           `json:"hook_audit_trials,omitempty"`
	HookAuditComplete            int           `json:"hook_audit_complete,omitempty"`
	HookAuditExecCalls           *int          `json:"hook_audit_exec_calls,omitempty"`
	NativeTimingObserved         int           `json:"native_timing_observed,omitempty"`
	TimeoutsBeforeNativeEvidence int           `json:"timeouts_before_native_evidence,omitempty"`
	// Comparison against the baseline arm
	DiffLo             float64            `json:"success_diff_lo,omitempty"`
	NonInferior        *bool              `json:"non_inferior,omitempty"`
	CostReduction      float64            `json:"cost_reduction,omitempty"`
	MeetsCostGoal      *bool              `json:"meets_cost_goal,omitempty"`
	TokenGoalThreshold *float64           `json:"token_goal_threshold,omitempty"`
	MeetsTokenGoal     *bool              `json:"meets_token_goal,omitempty"`
	IsBaseline         bool               `json:"baseline,omitempty"`
	SampleTooSmall     bool               `json:"sample_too_small,omitempty"`
	Comparison         *ClusterComparison `json:"comparison,omitempty"`
}

// Report gates: non-inferior success rate with a 5 point
// margin, and 20% lower cost per verified completion.
const (
	NonInferiorMargin = 0.05
	CostGoal          = 0.20
	MinTrials         = 30
)

// Summarize groups result rows by arm and compares each to baseline.
func Summarize(rows []TrialResult, baseline string) []ArmSummary {
	return SummarizeWithGates(rows, baseline, NonInferiorMargin, CostGoal)
}

// SummarizeWithGates preserves paired-cluster confidence intervals and total
// monitoring cost. Thresholds must be specified before inspecting results.
func SummarizeWithGates(rows []TrialResult, baseline string, margin, goal float64) []ArmSummary {
	by := map[string][]TrialResult{}
	for _, r := range rows {
		by[r.Arm] = append(by[r.Arm], r)
	}
	var out []ArmSummary
	for arm, rs := range by {
		s := ArmSummary{Arm: arm, Trials: len(rs), IsBaseline: arm == baseline, SuccessMargin: margin, CostGoalThreshold: goal}
		var total, waste, monitor float64
		monitorKnown := true
		usageKnown, timeKnown := true, true
		auditProfile, auditCalls, sameAuditProfile := "", 0, true
		auditedTimeKnown := true
		var auditedElapsed float64
		var tokens, elapsed float64
		for _, r := range rs {
			s.Verification.add(r)
			if r.NativeTiming != nil {
				s.NativeTimingObserved++
			}
			if r.TimeoutBeforeNativeEvidence {
				s.TimeoutsBeforeNativeEvidence++
			}
			nativeHookUnknown := r.NativeHookDisableRequested && !r.nativeHookAbsenceConfirmed()
			if !r.UsageKnown || r.TimedOut || nativeHookUnknown || r.MonitorObservationError != "" || r.MonitorUsage == nil {
				usageKnown = false
			} else {
				tokens += float64(r.Usage.Total() + r.MonitorUsage.Total())
			}
			if r.HookAudit != nil && r.HookAudit.ExecCalls != nil {
				s.HookAuditComplete++
				auditCalls += *r.HookAudit.ExecCalls
				if auditProfile != "" && auditProfile != r.HookAudit.ProfileSHA256 {
					sameAuditProfile = false
				}
				auditProfile = r.HookAudit.ProfileSHA256
				auditedElapsed += float64(r.DurationMS)
				if !r.NativeHookDisableRequested && (*r.HookAudit.ExecCalls == 0 ||
					r.MonitorObservedEvents == 0 || r.MonitorObservationError != "") {
					auditedTimeKnown = false
				}
			} else {
				auditedTimeKnown = false
			}
			if r.HookAudit != nil {
				s.HookAuditTrials++
			}
			if r.DurationMS <= 0 || nativeHookUnknown {
				auditedTimeKnown = false
			}
			if r.TotalDurationMS <= 0 || r.HookAudit != nil || r.NativeHookDisableRequested {
				timeKnown = false
			} else {
				elapsed += float64(r.TotalDurationMS)
			}
			if r.Verified {
				s.Verified++
			}
			if r.TaskPublic {
				s.PublicTrials++
				if r.Verified {
					s.PublicVerified++
				}
			} else {
				s.PrivateTrials++
			}
			if r.CostKnown && !r.TimedOut {
				s.CostKnown++
				total += float64(r.TotalKRW)
				waste += float64(r.WasteKRW)
			}
			if nativeHookUnknown || r.MonitorObservationError != "" || r.MonitorKRW == nil || *r.MonitorKRW < 0 {
				monitorKnown = false
			} else {
				monitor += float64(*r.MonitorKRW)
			}
		}
		s.Rate = float64(s.Verified) / float64(s.Trials)
		if s.Verified > 0 && usageKnown {
			value := tokens / float64(s.Verified)
			s.TotalTokensPerVerified = &value
		}
		if s.Verified > 0 && timeKnown {
			value := elapsed / float64(s.Verified)
			s.TotalMSPerVerified = &value
		}
		if s.HookAuditComplete == s.Trials && s.Trials > 0 && sameAuditProfile {
			s.HookAuditExecCalls = &auditCalls
			if s.Verified > 0 && auditedTimeKnown {
				value := auditedElapsed / float64(s.Verified)
				s.AuditedAgentMSPerVerified = &value
			}
		}
		s.CI = eval.Wilson(s.Verified, s.Trials)
		if s.Verified > 0 && s.CostKnown == s.Trials {
			s.CostPerVerified = float64(total) / float64(s.Verified)
			s.CostPerVerifiedKnown = true
			if monitorKnown {
				amount := (total + monitor) / float64(s.Verified)
				s.TotalCostPerVerified = &amount
			}
		}
		s.CostMissingRate = 1 - float64(s.CostKnown)/float64(s.Trials)
		if total > 0 {
			s.WasteShare = float64(waste) / float64(total)
		}
		s.SampleTooSmall = s.Trials < MinTrials
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsBaseline != out[j].IsBaseline {
			return out[i].IsBaseline
		}
		return out[i].Arm < out[j].Arm
	})
	var base *ArmSummary
	for i := range out {
		if out[i].IsBaseline {
			base = &out[i]
		}
	}
	if base == nil {
		return out
	}
	for i := range out {
		s := &out[i]
		if s.IsBaseline {
			continue
		}
		// Newcombe's Wilson-score difference bound remains non-degenerate at
		// 0% and 100%. A small pilot never establishes non-inferiority.
		s.DiffLo = (s.Rate - base.Rate) - math.Hypot(s.Rate-s.CI.Lo, base.CI.Hi-base.Rate)
		comparison := compareClusters(rows, baseline, s.Arm, len(out)-1)
		if comparison.Reason == "" && by[s.Arm][0].RuleUnderTest != "" &&
			(base.Verification.DeliveryTrials != base.Trials || s.Verification.DeliveryTrials != s.Trials ||
				base.Verification.TargetDeliveries != 0 || s.Verification.TargetDeliveries == 0) {
			comparison.Reason = "대상 규칙의 대조군 비개입과 후보군 전달을 확인할 수 없어 효과 판정을 보류한다."
			comparison.SuccessDifference, comparison.CostReduction, comparison.TokenReduction = nil, nil, nil
		}
		s.Comparison = &comparison
		if comparison.SuccessDifference != nil {
			ni := comparison.SuccessDifference.Lo >= -margin
			s.NonInferior = &ni
		}
		if comparison.CostReduction != nil {
			goal := comparison.CostReduction.Lo >= goal
			s.MeetsCostGoal = &goal
		}
		if base.CostPerVerifiedKnown && s.CostPerVerifiedKnown && base.CostPerVerified > 0 {
			s.CostReduction = 1 - s.CostPerVerified/base.CostPerVerified
			// A point estimate alone does not establish savings. The experiment
			// protocol must supply an uncertainty-aware decision separately.
		}
		if base.TotalCostPerVerified != nil && s.TotalCostPerVerified != nil && *base.TotalCostPerVerified > 0 {
			s.CostReduction = 1 - *s.TotalCostPerVerified / *base.TotalCostPerVerified
		}
	}
	return out
}

// Markdown renders the comparison table for publication.
func Markdown(ss []ArmSummary) string {
	var b strings.Builder
	tokens := len(ss) > 0 && ss[0].TokenGoalThreshold != nil
	metric := "비용"
	if tokens {
		metric = "토큰"
	}
	fmt.Fprintf(&b, "| 실행 방식 | 시행 | 검증 완료 | 성공률 (95%% 구간) | 완료당 %s (감시 포함) | 에이전트 헛짓 비율 | 성공률 비열등 | %s 기준 충족 |\n", metric, metric)
	b.WriteString("|-|-|-|-|-|-|-|-|\n")
	yn := func(p *bool) string {
		switch {
		case p == nil:
			return "-"
		case *p:
			return "충족"
		}
		return "미충족"
	}
	for _, s := range ss {
		name := s.Arm
		if s.IsBaseline {
			name += " (기준)"
		}
		perCompletion, met := "-", s.MeetsCostGoal
		if tokens {
			met = s.MeetsTokenGoal
			if s.TotalTokensPerVerified != nil {
				perCompletion = fmt.Sprintf("%.0f", *s.TotalTokensPerVerified)
			}
		} else if s.TotalCostPerVerified != nil {
			perCompletion = fmt.Sprintf("%.0f원", *s.TotalCostPerVerified)
			if met != nil {
				perCompletion += fmt.Sprintf(" (%+.0f%%)", -100*s.CostReduction)
			}
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %.0f%% (%.0f–%.0f%%) | %s | %.1f%% | %s | %s |\n", name, s.Trials, s.Verified,
			100*s.Rate, 100*s.CI.Lo, 100*s.CI.Hi, perCompletion, 100*s.WasteShare, yn(s.NonInferior), yn(met))
	}
	for _, s := range ss {
		v := s.Verification
		if s.TotalMSPerVerified != nil {
			fmt.Fprintf(&b, "\n%s 검증 완료당 총 %.0fms.\n", s.Arm, *s.TotalMSPerVerified)
		}
		if v.MeasuredTrials > 0 {
			fmt.Fprintf(&b, "\n%s 검사 계측 %d/%d회. 통과 후 같은 조건에서 반복 %d건, 관측 시간 %dms, 시간 미상 %d건, 범위 미상 %d건.\n", s.Arm, v.MeasuredTrials, s.Trials, v.Repeated, v.RepeatedMS, v.MissingDuration, v.UnknownScope)
		}
		if v.ReviewedTrials > 0 {
			fmt.Fprintf(&b, "\n%s 독립 평가 %d/%d회. 잘못된 종료 보류 %d건, 검사 없이 통과 %d건.\n", s.Arm, v.ReviewedTrials, s.Trials, v.FalseHolds, v.UncheckedPasses)
		}
		if v.DeliveryTrials > 0 {
			fmt.Fprintf(&b, "\n%s 대상 규칙 전달 계측 %d/%d회. 전달 %d건.\n", s.Arm, v.DeliveryTrials, s.Trials, v.TargetDeliveries)
		}
		if s.HookAuditTrials == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s 훅 실행 계측 완료 %d/%d회.\n", s.Arm, s.HookAuditComplete, s.HookAuditTrials)
		if s.HookAuditExecCalls != nil {
			fmt.Fprintf(&b, "지정 훅 실행 요청 %d건.\n", *s.HookAuditExecCalls)
		}
		if s.AuditedAgentMSPerVerified != nil {
			fmt.Fprintf(&b, "계측을 포함한 완료당 에이전트 실행 %.0fms.\n", *s.AuditedAgentMSPerVerified)
		}
	}
	for _, s := range ss {
		if s.Comparison != nil {
			c := s.Comparison
			fmt.Fprintf(&b, "\n%s: 과제 %d개, 짝 블록 %d개.\n", s.Arm, c.Tasks, c.Blocks)
			if c.Reason != "" {
				fmt.Fprintln(&b, c.Reason)
			}
			ci, reason := c.CostReduction, c.CostReason
			if tokens {
				ci, reason = c.TokenReduction, c.TokenReason
			}
			if reason != "" {
				fmt.Fprintln(&b, reason)
			}
			if ci != nil {
				fmt.Fprintf(&b, "감시 포함 %s 감소 구간 (%.1f%%): %.1f%%–%.1f%%. 탐색적 재표집이며 공개 과제 결과는 출시 입증이 아님.\n", metric, 100*c.Confidence, 100*ci.Lo, 100*ci.Hi)
			}
		}
	}
	for _, s := range ss {
		if s.PublicTrials > 0 {
			fmt.Fprintf(&b, "\n%s: 공개 노출 과제 %d건(검증 %d건), 비공개 과제 %d건. 공개 과제 결과는 별도로 읽어야 한다.\n",
				s.Arm, s.PublicTrials, s.PublicVerified, s.PrivateTrials)
		}
	}
	for _, s := range ss {
		if s.SampleTooSmall {
			fmt.Fprintf(&b, "\n시행이 %d회 미만인 방식이 있어 참고용이며 비열등 판정은 보류한다.\n", MinTrials)
			break
		}
	}
	return b.String()
}
