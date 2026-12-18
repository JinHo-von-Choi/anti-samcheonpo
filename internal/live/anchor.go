package live

import (
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/alignment"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/correction"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/hookclient"
)

// markCompaction notes that the conversation was compacted, so the next
// response the agent can read carries the contract anchor once. A normal turn
// injects nothing: the anchor exists only to survive the loss of context.
// Called with s.mu held.
func (s *Session) markCompaction() { s.anchorDue = true }

// anchorInfo is the state worth repeating after compaction: the goal, the
// limits the user set in their own messages, and for an accepted contract
// its boundaries and remaining conditions.
// Called with s.mu held.
func (s *Session) anchorInfo() hookclient.ContractAnchorInfo {
	info := hookclient.ContractAnchorInfo{}
	switch {
	case s.c != nil && s.c.Goal != "":
		info.Goal = s.c.Goal
	default:
		info.Goal = s.eng.RequestText()
		if _, missing := s.eng.TargetStatus(info.Goal); len(missing) > 0 {
			info.Goal += lang.T(" / 아직 변경 없음: ") + strings.Join(missing, ", ")
		}
	}
	s.userLimits(&info)
	if s.c == nil || s.acc.State != contract.StateAccepted {
		return info
	}
	info.AllowPatterns = s.c.Scope.Allow
	info.ProtectPatterns = s.c.Scope.Protect
	if s.c.Budget.KRW > 0 {
		info.BudgetRemainingKRW = max(0, s.c.Budget.KRW-cost.Won(s.eng.St.TotalMicro))
	}
	info.PassedChecks, info.TotalChecks = s.criteria()
	return info
}

// takeAnchor returns the anchor line if one is due and the hook can carry it,
// and clears the debt. A hook that cannot inject leaves the debt standing for
// the next one that can. Called with s.mu held.
func (s *Session) takeAnchor(canInject bool) string {
	if !s.anchorDue || !canInject {
		return ""
	}
	info := s.anchorInfo()
	if info.Goal == "" {
		// nothing to anchor to; the debt is void, not deferred
		s.anchorDue = false
		return ""
	}
	s.anchorDue = false
	return hookclient.FormatAnchorHeader(info)
}

// userLimits adds what the user set in their messages: the actions they
// forbade, the results they asked for and have not got, the corrections
// they approved, the language they write in, and whether the last check
// did not finish. A limit stated once in an early message is the first
// thing a compacted conversation loses. Called with s.mu held.
func (s *Session) userLimits(info *hookclient.ContractAnchorInfo) {
	if s.currentBoundary() != freeAction || s.impact.waiting() {
		info.Forbidden = appendOnce(info.Forbidden, s.pick("중단·승인 대기 작업 재개", "resuming paused or unapproved work"))
	}
	for _, d := range s.book.Items {
		if d.Forbidden && d.State != alignment.StateWithdrawn {
			info.Forbidden = appendOnce(info.Forbidden, s.itemText(d.Action, d.Target))
		}
	}
	for _, d := range s.book.Owed() {
		info.Owed = appendOnce(info.Owed, s.itemText(d.Action, d.Target))
	}
	for _, r := range s.corrections {
		if r.State == correction.StateActive {
			info.Corrections = appendOnce(info.Corrections, correction.Statement(r.Correction, s.language()))
		}
	}
	if s.unfinishedCheck() != 0 {
		info.CheckState = hookclient.CheckUnfinished
	}
	if s.lastRequestText != "" && lang.Detect(s.lastRequestText) == lang.Korean && !alignment.WantsEnglish(s.lastRequestText) {
		info.Language = "ko"
	}
}
