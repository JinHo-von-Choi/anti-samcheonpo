package eval

import (
	"math/rand"
	"slices"
)

func ValidRuleVote(v string) bool { return v == "positive" || v == "negative" || v == "unsure" }

// FrozenRuleConsensus reads only human votes bound to the exact rule and source.
func FrozenRuleConsensus(item ReviewItem, rule, digest string, labels []Label) (string, string) {
	votes := map[string]string{}
	for _, l := range labels {
		if l.Session != item.Session || l.Start != item.Start || l.End != item.End || l.ReviewRule != rule ||
			l.ReviewQueueDigest != digest || l.ReviewSourceDigest != item.SourceDigest ||
			l.Labeler == "" || l.ValidateSource() != nil {
			continue
		}
		if old, ok := votes[l.Labeler]; ok && old != l.RuleVote {
			return "unknown", "contradictory_reviewer_votes"
		}
		votes[l.Labeler] = l.RuleVote
	}
	if len(votes) < 2 {
		return "unknown", "two_independent_human_reviews_required"
	}
	consensus := ""
	for _, vote := range votes {
		if vote == "unsure" {
			return "unknown", "uncertain_review"
		}
		if consensus != "" && consensus != vote {
			return "unknown", "reviewer_disagreement"
		}
		consensus = vote
	}
	return consensus, "matching_ids_human_identity_unverified"
}

type RuleReviewCase struct {
	Group, Consensus, Prediction string
}

type RuleReviewScore struct {
	TP          int       `json:"tp"`
	FP          int       `json:"fp"`
	FN          int       `json:"fn"`
	TN          int       `json:"tn"`
	Unknown     int       `json:"unknown"`
	Groups      int       `json:"evaluated_groups"`
	Precision   *float64  `json:"sample_precision,omitempty"`
	Recall      *float64  `json:"sample_recall,omitempty"`
	PrecisionCI *Interval `json:"group_bootstrap_precision_ci95,omitempty"`
	RecallCI    *Interval `json:"group_bootstrap_recall_ci95,omitempty"`
}

type ruleReviewCounts struct{ tp, fp, fn, tn int }

func (a *ruleReviewCounts) add(b ruleReviewCounts) {
	a.tp += b.tp
	a.fp += b.fp
	a.fn += b.fn
	a.tn += b.tn
}

func ratio(n, denominator int) *float64 {
	if denominator == 0 {
		return nil
	}
	result := float64(n) / float64(denominator)
	return &result
}

// ScoreRuleReview summarizes only the sampled, independently scorable windows.
// The intervals resample complete repository groups rather than individual votes.
func ScoreRuleReview(rows []RuleReviewCase) RuleReviewScore {
	var out RuleReviewScore
	groups := map[string]ruleReviewCounts{}
	var totals ruleReviewCounts
	for _, r := range rows {
		var n ruleReviewCounts
		switch {
		case r.Consensus == "positive" && r.Prediction == "positive":
			n.tp = 1
		case r.Consensus == "negative" && r.Prediction == "positive":
			n.fp = 1
		case r.Consensus == "positive" && r.Prediction == "negative":
			n.fn = 1
		case r.Consensus == "negative" && r.Prediction == "negative":
			n.tn = 1
		default:
			out.Unknown++
			continue
		}
		totals.add(n)
		g := groups[r.Group]
		g.add(n)
		groups[r.Group] = g
	}
	out.TP, out.FP, out.FN, out.TN, out.Groups = totals.tp, totals.fp, totals.fn, totals.tn, len(groups)
	out.Precision = ratio(out.TP, out.TP+out.FP)
	out.Recall = ratio(out.TP, out.TP+out.FN)
	if len(groups) < 2 {
		return out
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var precision, recall []float64
	rng := rand.New(rand.NewSource(73129))
	for range 1000 {
		var n ruleReviewCounts
		for range keys {
			n.add(groups[keys[rng.Intn(len(keys))]])
		}
		if v := ratio(n.tp, n.tp+n.fp); v != nil {
			precision = append(precision, *v)
		}
		if v := ratio(n.tp, n.tp+n.fn); v != nil {
			recall = append(recall, *v)
		}
	}
	out.PrecisionCI = reviewInterval(precision)
	out.RecallCI = reviewInterval(recall)
	return out
}

func reviewInterval(sample []float64) *Interval {
	if len(sample) < 950 {
		return nil
	}
	slices.Sort(sample)
	return &Interval{Lo: sample[int(.025*float64(len(sample)-1))], Hi: sample[int(.975*float64(len(sample)-1))]}
}
