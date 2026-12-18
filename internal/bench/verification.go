package bench

import (
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/verification"
)

// CheckMetrics measures repetitions after a pass within one request. Matching
// transcript evidence does not imply that the repeat was unnecessary.
type CheckMetrics struct {
	Repeated        int   `json:"repeated"`
	RepeatedMS      int64 `json:"repeated_ms"`
	MissingDuration int   `json:"missing_duration"`
	UnknownScope    int   `json:"unknown_scope"`
}

// StopReview is an independent grade, never inferred from a successful task.
type StopReview struct {
	FalseHolds      int `json:"false_holds"`
	UncheckedPasses int `json:"unchecked_passes"`
}

type VerificationSummary struct {
	CheckMetrics
	StopReview
	MeasuredTrials   int `json:"measured_trials"`
	ReviewedTrials   int `json:"reviewed_trials"`
	DeliveryTrials   int `json:"delivery_trials"`
	TargetDeliveries int `json:"target_deliveries"`
}

func measureChecks(events []*event.Event) *CheckMetrics {
	type key struct {
		cmd, workspace, env, task string
		revision                  uint64
	}
	passed := map[key]bool{}
	m := &CheckMetrics{}
	for _, ev := range events {
		newRequest := ev.Kind == event.KindPrompt && !ev.Forced && ev.PromptOrigin != "harness" && ev.PromptOrigin != "agent"
		if newRequest || ev.Category == event.CatProduce || ev.Mutating || ev.Unknown {
			clear(passed)
		}
		if !detect.ExecutedVerify(ev) {
			continue
		}
		if ev.ExecFP == "" || !ev.ExecCertain || ev.WSBefore == "" {
			m.UnknownScope++
			continue
		}
		k := key{cmd: ev.ExecFP, workspace: ev.WSBefore}
		if r := ev.Reliability; r != nil {
			k.env, k.task, k.revision = r.EnvironmentHash, r.TaskID, r.Revision
		}
		if passed[k] {
			m.Repeated++
			if ev.DurationMS > 0 {
				m.RepeatedMS += ev.DurationMS
			} else {
				m.MissingDuration++
			}
		}
		passed[k] = *ev.ExitCode == 0 && !ev.IsError && len(ev.FailedTests) == 0 && !verification.EmptyTestRun(ev.Text) && (ev.Verification == nil || ev.Verification.State == "passed")
	}
	return m
}

func (v *VerificationSummary) add(r TrialResult) {
	if m := r.Checks; m != nil {
		v.MeasuredTrials++
		v.Repeated += m.Repeated
		v.RepeatedMS += m.RepeatedMS
		v.MissingDuration += m.MissingDuration
		v.UnknownScope += m.UnknownScope
	}
	if g := r.StopReview; g != nil && r.IndependentGrader && r.GraderDigest != "" {
		v.ReviewedTrials++
		v.FalseHolds += g.FalseHolds
		v.UncheckedPasses += g.UncheckedPasses
	}
	if a := r.MonitorActions; a != nil && a.TargetDeliveries != nil && r.MonitorObservedEvents > 0 && r.MonitorObservationError == "" && r.RuleUnderTest != "" {
		v.DeliveryTrials++
		v.TargetDeliveries += *a.TargetDeliveries
	}
}
