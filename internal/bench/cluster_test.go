package bench

import (
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func clusterRows() []TrialResult {
	var rows []TrialResult
	monitor := int64(3)
	for task := 0; task < 16; task++ {
		for trial := 0; trial < 4; trial++ {
			for _, arm := range []string{"off", "on"} {
				amount := int64(1000 + task*200)
				passed := (task+trial)%7 != 0
				if arm == "on" {
					amount = int64(float64(amount) * (0.55 + float64(task%4)*0.03))
					passed = passed || task%3 == 0
				}
				rows = append(rows, TrialResult{ProtocolVersion: "2", RunID: "run", Task: fmt.Sprint(task), Trial: trial, Arm: arm, TaskDigest: fmt.Sprint(task), GraderDigest: "grader", IndependentGrader: true, Agent: "claude", AgentVersion: "version", Model: "model", PolicyVersion: arm, PriceVersion: "price", EvaluatorVersion: "eval", Verified: passed, CostKnown: true, TotalKRW: amount, MonitorKRW: &monitor})
			}
		}
	}
	return rows
}

func TestClusterComparisonPairingReproducibilityAndCosts(t *testing.T) {
	rows := clusterRows()
	c := compareClusters(rows, "off", "on", 1)
	if c.Tasks != 16 || c.Blocks != 64 || c.SuccessDifference == nil || c.CostReduction == nil || c.CostReduction.Lo < .2 {
		t.Fatalf("%+v", c)
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	if got := compareClusters(rows, "off", "on", 1); !reflect.DeepEqual(c, got) {
		t.Fatal("input order changes seeded interval")
	}
	rows = rows[1:]
	if got := compareClusters(rows, "off", "on", 1); got.CostReduction != nil || got.Reason == "" {
		t.Fatal("dropped unmatched block")
	}
}

func TestClusterWithholdsUnknownDegenerateAndCorrelatedSamples(t *testing.T) {
	for _, kind := range []string{"monitor", "agent-cost", "timeout", "versions", "observed-model", "price-version", "evaluator-version", "monitor-build", "one-task", "constant"} {
		t.Run(kind, func(t *testing.T) {
			rows := clusterRows()
			switch kind {
			case "monitor":
				rows[0].MonitorKRW = nil
			case "agent-cost":
				rows[0].CostKnown = false
			case "timeout":
				rows[0].TimedOut = true
			case "versions":
				rows[0].Model = "other"
			case "observed-model":
				rows[0].ObservedModel = "different-actual-model"
			case "price-version":
				rows[0].PriceVersion = "other-price"
			case "evaluator-version":
				rows[0].EvaluatorVersion = "different-evaluator"
			case "monitor-build":
				rows[0].MonitorBinarySHA256 = "different-monitor-build"
			case "one-task":
				for i := range rows {
					rows[i].Task = "same"
					rows[i].TaskDigest = "same"
					rows[i].Trial = i / 2
				}
			case "constant":
				for i := range rows {
					rows[i].Verified = true
					rows[i].TotalKRW = 100
				}
			}
			got := compareClusters(rows, "off", "on", 1)
			if got.CostReduction != nil || (got.Reason == "" && got.CostReason == "") {
				t.Fatalf("invalid inference: %+v", got)
			}
		})
	}
}

func TestPlanningTaskPairs(t *testing.T) {
	n, err := RequiredTaskPairs(.2, .05, .05, .8, 1)
	if err != nil || n != 126 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	adjusted, err := RequiredTaskPairs(.2, .05, .05, .8, 2)
	if err != nil || adjusted <= n {
		t.Fatal("multiple comparison adjustment missing")
	}
	for _, sd := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, err := RequiredTaskPairs(sd, .05, .05, .8, 1); err == nil {
			t.Fatal("invalid pilot accepted")
		}
	}
}

func TestClusterUsesPolicyIdentityAndRetainsLegacyConfigCheck(t *testing.T) {
	rows := clusterRows()
	for i := range rows {
		rows[i].MonitorFingerprint = "stable-policy-" + rows[i].Arm
		rows[i].MonitorConfigSHA256 = fmt.Sprintf("unique-config-%d", i)
	}
	if c := compareClusters(rows, "off", "on", 1); c.CostReduction == nil {
		t.Fatal("trial-specific config paths blocked comparison", c.Reason)
	}
	rows[0].MonitorFingerprint = "changed-policy"
	if c := compareClusters(rows, "off", "on", 1); c.CostReduction != nil || c.Reason == "" {
		t.Fatal("policy change accepted")
	}
	for i := range rows {
		rows[i].MonitorFingerprint = ""
	}
	if c := compareClusters(rows, "off", "on", 1); c.CostReduction != nil || c.Reason == "" {
		t.Fatal("legacy config mismatch accepted")
	}
}

func TestClusterCountsSourceEventGroupsNotVariants(t *testing.T) {
	rows := clusterRows()
	for i := range rows {
		// sixteen task variants derived from eight source events
		rows[i].Group = fmt.Sprintf("event-%s", string(rune('a'+(len(rows[i].Task)+int(rows[i].Task[len(rows[i].Task)-1]))%8)))
	}
	c := compareClusters(rows, "off", "on", 1)
	if c.Tasks != 8 || c.CostReduction != nil || c.Reason == "" {
		t.Fatalf("variants of one source event are one cluster, and eight are too few: %+v", c)
	}
	rows[0].Group = "other"
	if got := compareClusters(rows, "off", "on", 1); got.Reason == "" || got.Tasks != 0 {
		t.Fatalf("a task whose group changes between trials is rejected: %+v", got)
	}
}

func TestClusterTokenReductionDoesNotUsePriceCoverage(t *testing.T) {
	rows := clusterRows()
	for i := range rows {
		rows[i].Usage = event.Usage{In: rows[i].TotalKRW}
		rows[i].UsageKnown = true
		rows[i].CostKnown = false
		rows[i].MonitorUsage = &event.Usage{In: 3}
	}
	c := compareClusters(rows, "off", "on", 1)
	if c.CostReduction != nil || c.TokenReduction == nil || c.TokenReduction.Lo < .2 {
		t.Fatalf("%+v", c)
	}
	goal := .2
	render := func(c ClusterComparison) string {
		return Markdown([]ArmSummary{{Arm: "on", TokenGoalThreshold: &goal, Comparison: &c}})
	}
	if md := render(c); c.CostReason == "" || c.TokenReason != "" || strings.Contains(md, c.CostReason) {
		t.Fatalf("cost reason leaked into token report: %s", md)
	}
	rows[0].MonitorObservationError = "attachment not verified"
	c = compareClusters(rows, "off", "on", 1)
	if md := render(c); c.TokenReduction != nil || c.TokenReason == "" || !strings.Contains(md, c.TokenReason) {
		t.Fatalf("unverified monitor usage accepted or reason omitted: %s", md)
	}
	rows[0].MonitorObservationError = ""
	rows[0].MonitorUsage = nil
	if c := compareClusters(rows, "off", "on", 1); c.TokenReduction != nil {
		t.Fatal("missing monitor usage accepted")
	}
}

func TestSingleRuleExperimentValidatesUnchangedConditions(t *testing.T) {
	a := Arm{Agent: "claude", AgentVersion: "2", Monitor: "samcheonpo", MonitorExecutable: filepath.Join(t.TempDir(), "samcheonpo"),
		Cmd: []string{"claude"}, RuleUnderTest: "s1.explicit_waiting", RuleExposure: "observe"}
	b := a
	b.RuleExposure = "product"
	if err := validateRuleExperiment(map[string]Arm{"shadow": a, "on": b}); err != nil {
		t.Fatal(err)
	}
	b.AgentVersion = "3"
	if err := validateRuleExperiment(map[string]Arm{"shadow": a, "on": b}); err == nil {
		t.Fatal("different host versions accepted")
	}
}

func TestVagueStatusExperimentIsolatesTheStopHold(t *testing.T) {
	a := Arm{Agent: "claude", Monitor: "samcheonpo", MonitorExecutable: filepath.Join(t.TempDir(), "samcheonpo"), RuleUnderTest: vagueStatusRule}
	for _, exposure := range []string{"observe", "product"} {
		a.RuleExposure = exposure
		cfg, err := monitorConfig(a)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Rollout.SuppressStatusPrompt || slices.Contains(cfg.Rollout.ShadowRules, vagueStatusRule) != (exposure == "observe") {
			t.Fatalf("%s: %+v", exposure, cfg.Rollout)
		}
	}
	rows := clusterRows()
	for i := range rows {
		r := &rows[i]
		r.RuleUnderTest, r.MonitorBinarySHA256 = vagueStatusRule, "same-build"
		r.MonitorObservedEvents = 1
		r.RuleExposure = "product"
		if r.Arm == "off" {
			r.RuleExposure = "observe"
		}
	}
	if got := compareClusters(rows, "off", "on", 1); got.SuccessDifference != nil || got.Reason == "" {
		t.Fatalf("accepted historical trials without prompt suppression: %+v", got)
	}
	for i := range rows {
		rows[i].StatusPromptSuppressed = true
	}
	if got := compareClusters(rows, "off", "on", 1); got.SuccessDifference == nil {
		t.Fatalf("rejected trials with prompt suppression in both arms: %+v", got)
	}
	withoutAttachment := slices.Clone(rows)
	withoutAttachment[0].MonitorObservedEvents = 0
	if got := compareClusters(withoutAttachment, "off", "on", 1); got.SuccessDifference != nil || got.Reason == "" {
		t.Fatalf("accepted a trial without monitor attachment: %+v", got)
	}
	mixed := slices.Clone(rows)
	for i := range mixed[:2] {
		mixed[i].RuleUnderTest, mixed[i].RuleExposure = "", ""
	}
	if got := compareClusters(mixed, "off", "on", 1); got.SuccessDifference != nil || got.Reason == "" {
		t.Fatalf("accepted an unlabeled pair in the single-rule comparison: %+v", got)
	}
}

func TestClusterTokenReductionPreservesConstantMeasuredSavings(t *testing.T) {
	rows := clusterRows()
	for i := range rows {
		r := &rows[i]
		r.Verified = true
		r.UsageKnown = true
		r.MonitorUsage = &event.Usage{}
		r.Usage.In = 100
		if r.Arm == "on" {
			r.Usage.In = 70
		}
	}
	r := compareClusters(rows, "off", "on", 1)
	if r.TokenReduction == nil || math.Abs(r.TokenReduction.Lo-.3) > 1e-12 || r.TokenReduction.Lo != r.TokenReduction.Hi {
		t.Fatalf("constant measured savings lost: %+v", r)
	}
}
