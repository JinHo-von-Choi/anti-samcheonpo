package bench

import (
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func TestVerificationReportPreservesMissingObservations(t *testing.T) {
	check := func(rev uint64, code int, d int64) *event.Event {
		return &event.Event{Kind: event.KindTool, Category: event.CatVerify, Tool: event.ToolShell, ExecCertain: true, ExecFP: "go test", WSBefore: "input", ExitCode: &code, DurationMS: d, Reliability: &event.Reliability{TaskID: "task", Revision: rev, EnvironmentHash: "env"}}
	}
	m := measureChecks([]*event.Event{check(1, 0, 80), check(1, 0, 65), check(2, 0, 75), check(2, 1, 0), check(2, 0, 92), {Category: event.CatProduce}, check(2, 0, 80)})
	if m.Repeated != 2 || m.RepeatedMS != 65 || m.MissingDuration != 1 {
		t.Fatalf("incorrect repeats %+v", m)
	}
	trials := []TrialResult{{Arm: "shadow", Task: "one", Trial: 1, IndependentGrader: true, GraderDigest: "grade", StopReview: &StopReview{FalseHolds: 1}, Checks: m, Verified: true, TotalDurationMS: 100}, {Arm: "shadow", Task: "two", Trial: 1, TotalDurationMS: 75}}
	s := Summarize(trials, "shadow")[0]
	if s.Verification.MeasuredTrials != 1 || s.Verification.ReviewedTrials != 1 || s.Verification.FalseHolds != 1 || s.TotalMSPerVerified == nil || *s.TotalMSPerVerified != 175 {
		t.Fatalf("missing data counted as zero %+v", s)
	}
	if !strings.Contains(Markdown([]ArmSummary{s}), "1/2") {
		t.Fatal("missing observation counts hidden")
	}
	trials[0].IndependentGrader = false
	if ValidateRows(trials) == nil {
		t.Fatal("ungraded review accepted")
	}
}

func TestRuleSummaryWithholdsUnconfirmedDelivery(t *testing.T) {
	rows := clusterRows()
	for i := range rows {
		r := &rows[i]
		r.RuleUnderTest, r.RuleExposure = "s1.explicit_waiting", "observe"
		r.MonitorBinarySHA256 = "build"
		r.MonitorObservedEvents = 5
		if r.Arm == "on" {
			r.RuleExposure = "product"
		}
	}
	if got := Summarize(rows, "off")[1]; got.MeetsCostGoal != nil || got.NonInferior != nil || got.Comparison.Reason == "" {
		t.Fatal("unknown delivery attributed to the rule")
	}
	for i := range rows {
		n := 0
		if rows[i].Arm == "on" {
			n = 1
		}
		rows[i].MonitorActions = &observedMonitorActions{TargetDeliveries: &n}
		rows[i].MonitorDelivered = n
	}
	if got := Summarize(rows, "off")[1]; got.Comparison.Reason != "" || got.Verification.TargetDeliveries != got.Trials {
		t.Fatalf("matching delivery missing %+v", got)
	}
}
