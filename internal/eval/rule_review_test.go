package eval

import "testing"

func TestRuleReviewOnlyCountsIndependentBoundVotes(t *testing.T) {
	item := ReviewItem{Session: "s", Start: 1, End: 3, SourceDigest: "source"}
	const rule = "s5.unjustified_stop"
	a := Label{Session: "s", Start: 1, End: 3, Labeler: "a", ReviewRule: rule, RuleVote: "positive", ReviewSourceDigest: "source", ReviewQueueDigest: "queue"}
	b := a
	b.Labeler = "b"
	if state, _ := FrozenRuleConsensus(item, rule, "queue", []Label{a, a}); state != "unknown" {
		t.Fatal("one reviewer counted twice")
	}
	if state, _ := FrozenRuleConsensus(item, rule, "queue", []Label{a, b}); state != "positive" {
		t.Fatal("independent agreement lost")
	}
	b.ReviewRule = "s5.abandoned_verification"
	if state, _ := FrozenRuleConsensus(item, rule, "queue", []Label{a, b}); state != "unknown" {
		t.Fatal("another rule voted")
	}
	s := ScoreRuleReview([]RuleReviewCase{{"repo", "positive", "positive"}, {"repo", "negative", "positive"}, {"other", "positive", "unknown"}, {"other", "positive", "negative"}})
	if s.TP != 1 || s.FP != 1 || s.FN != 1 || s.Unknown != 1 || s.Groups != 2 || *s.Precision != .5 || *s.Recall != .5 {
		t.Fatalf("%+v", s)
	}
}
