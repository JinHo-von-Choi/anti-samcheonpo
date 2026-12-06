package eval

import (
	"encoding/json"
	"errors"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rulepack"
	"io"
	"os"
	"time"
)

type ReviewItem struct {
	Session               string `json:"session"`
	Agent                 string `json:"agent"`
	Start, End            int64
	Stratum               string `json:"sampling_stratum"`
	SourceDigest          string `json:"source_digest"`
	RepositoryHash        string `json:"repository_hash"`
	NativeSourceAvailable bool   `json:"native_source_available"`
	NativeSourceSHA256    string `json:"native_source_sha256,omitempty"`
	HasAppliedPatch       bool   `json:"has_applied_patch"`
	// These are requests for review, not labels or ground truth.
	LabelStatus        string `json:"label_status"`
	RecordedPrediction string `json:"recorded_prediction,omitempty"`
	RecordedEvaluator  string `json:"recorded_evaluator,omitempty"`
}
type ReviewPopulation struct {
	Sessions           int  `json:"sessions_considered"`
	EligibleCandidates int  `json:"eligible_candidate_sessions"`
	EligibleControls   int  `json:"eligible_control_sessions"`
	Complete           bool `json:"fully_enumerated"`
}

func SupportsRuleReview(rule string) bool {
	switch rule {
	case "s1.full_suite_budget", "s5.abandoned_verification", "s5.unjustified_stop", "s5.stop_with_work_left", "s5.vague_status":
		return true
	}
	return false
}

type ReviewQueue struct {
	TargetRule           string            `json:"target_rule,omitempty"`
	Population           *ReviewPopulation `json:"population,omitempty"`
	NativeSourceRequired bool              `json:"native_source_required,omitempty"`
	Version              string            `json:"version"`
	CreatedAt            time.Time         `json:"created_at"`
	RequestedCandidates  int               `json:"requested_candidates"`
	RequestedControls    int               `json:"requested_controls"`
	Candidates           int               `json:"candidate_intervals"`
	Controls             int               `json:"unreviewed_control_intervals"`
	Platforms            map[string]int    `json:"platforms"`
	Items                []ReviewItem      `json:"items"`
	LabelsCreated        bool              `json:"labels_created"`
	PromotionEligible    bool              `json:"promotion_eligible"`
	Limitation           string            `json:"limitation"`
	Digest               string            `json:"digest"`
}

func ReviewSourceDigest(events []*event.Event) string { return rulepack.Digest(events) }
func ReviewQueueDigest(q ReviewQueue) string          { q.Digest = ""; return rulepack.Digest(q) }
func LoadReviewQueue(path string) (ReviewQueue, error) {
	var q ReviewQueue
	f, err := os.Open(path)
	if err != nil {
		return q, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 32<<20))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&q); err != nil {
		return q, err
	}
	if err = dec.Decode(new(any)); err != io.EOF {
		return q, errors.New("review queue must contain one JSON object")
	}
	v2 := q.Version == "review-queue/2" && q.TargetRule == "" && q.Population == nil
	v3 := q.Version == "review-queue/3" && SupportsRuleReview(q.TargetRule) && q.Population != nil &&
		q.Population.EligibleCandidates >= q.Candidates && q.Population.EligibleControls >= q.Controls
	if (!v2 && !v3) || q.Digest != ReviewQueueDigest(q) || q.LabelsCreated || q.PromotionEligible || len(q.Items) > 20000 {
		return q, errors.New("invalid frozen review queue")
	}
	seen := map[string]bool{}
	c, n := 0, 0
	for _, x := range q.Items {
		if q.NativeSourceRequired && (!x.NativeSourceAvailable || x.NativeSourceSHA256 == "") {
			return q, errors.New("review queue requires readable native sources")
		}
		if x.Session == "" || seen[x.Session] || x.Start < 0 || x.End < x.Start || x.SourceDigest == "" {
			return q, errors.New("invalid or duplicate review interval")
		}
		if (x.RecordedPrediction == "") != (x.RecordedEvaluator == "") ||
			x.RecordedPrediction != "" && !(v3 && ((x.Stratum == "candidate" && x.RecordedPrediction == "positive") ||
				(x.Stratum == "unreviewed_control" && x.RecordedPrediction == "negative"))) {
			return q, errors.New("invalid frozen rule prediction")
		}
		seen[x.Session] = true
		switch x.Stratum {
		case "candidate":
			c++
		case "unreviewed_control":
			n++
		default:
			return q, errors.New("invalid sampling stratum")
		}
	}
	if c != q.Candidates || n != q.Controls {
		return q, errors.New("review sample counts do not match")
	}
	return q, nil
}
