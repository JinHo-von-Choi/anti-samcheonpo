package live

import (
	"fmt"
	"strings"
	"time"
)

// EffectContext is optional host metadata. It can narrow the allowed action
// and describe an estimate, but cannot establish consent or completion.
type EffectContext struct {
	Version         string `json:"target_version,omitempty"`
	EstimateSeconds int64  `json:"estimated_seconds,omitempty"`
	EstimateBasis   string `json:"estimate_basis,omitempty"`
	Exclusive       bool   `json:"requires_exclusive,omitempty"`
	CostMinor       *int64 `json:"cost_minor,omitempty"`
	Currency        string `json:"currency,omitempty"`
	Uninterruptible bool   `json:"uninterruptible,omitempty"`
	Irreversible    bool   `json:"irreversible,omitempty"`
}

func (p *effectPlan) describe(s *Session, c *EffectContext) {
	p.notice = fmt.Sprintf("%s · %s. ", p.target, effectDescription(p.kind, s.language() == "ko"))
	if c == nil {
		c = &EffectContext{}
	}
	if c.EstimateSeconds > 0 && c.EstimateSeconds <= 365*24*3600 {
		p.estimate = time.Duration(c.EstimateSeconds) * time.Second
		basis := s.pick("근거 미확인", "basis unknown")
		switch c.EstimateBasis {
		case "measurement":
			basis = s.pick("관측값 기준", "from observations")
		case "schedule":
			basis = s.pick("작업표 기준", "from schedule")
		}
		p.notice += fmt.Sprintf(s.pick("예상 %s (%s). ", "Estimate %s (%s). "), p.estimate, basis)
	} else {
		p.notice += s.pick("소요 시간 미상. ", "Duration unknown. ")
	}
	if c.CostMinor != nil && *c.CostMinor >= 0 && (c.Currency == "KRW" || c.Currency == "USD" || c.Currency == "EUR") {
		amount := fmt.Sprint(*c.CostMinor)
		if c.Currency != "KRW" {
			amount = fmt.Sprintf("%d.%02d", *c.CostMinor/100, *c.CostMinor%100)
		}
		p.notice += fmt.Sprintf(s.pick("예상 비용 %s %s. ", "Estimated cost %s %s. "), amount, c.Currency)
	} else if strings.Contains(p.kind, "charge") {
		p.notice += s.pick("비용 미확인. ", "Cost unverified. ")
	}
	switch {
	case c.Uninterruptible:
		p.notice += s.pick("호스트 보고상 시작 후 중단 불가. ", "Host reports no interruption after launch. ")
	case p.long:
		p.notice += s.pick("시작 후 중단하지 못할 수 있습니다. ", "May be uninterruptible after launch. ")
	default:
		p.notice += s.pick("중단 가능 여부 미확인. ", "Interruption unverified. ")
	}
	if c.Irreversible {
		p.notice += s.pick("호스트가 복구 불가로 보고했습니다. ", "Host reports irreversible change. ")
	} else {
		p.notice += s.pick("복구 가능 여부 미확인. ", "Recovery unverified. ")
	}
	if p.localSource {
		p.notice += s.pick("이 세션에서 변경한 파일이 전송됩니다. ", "This sends a file changed during this session. ")
	}
	if p.remote {
		p.notice += s.pick("예약 범위는 같은 원장으로 한정됩니다. ", "Reservation covers only this ledger. ")
	}
	switch {
	case p.long:
		p.notice += s.pick("보류하면 기존 용량이 유지됩니다. 별도 장치로 이전할 수 있는지 먼저 확인하세요.", "Deferring preserves capacity. Check whether migration to a separate device is feasible.")
	case strings.Contains(p.kind, "publish"):
		p.notice += s.pick("보류하면 전송되지 않습니다. 전송 대상과 공개 범위를 먼저 확인하세요.", "Defer to avoid transmission. Check the destination and visibility.")
	default:
		p.notice += s.pick("보류하면 이 변경은 적용되지 않습니다. 먼저 조회로 범위를 확인하세요.", "Deferring leaves this change unapplied. Inspect the scope first.")
	}
}
