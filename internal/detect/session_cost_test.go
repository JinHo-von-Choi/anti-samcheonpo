package detect

import (
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func BenchmarkObserveReads(b *testing.B) {
	cfg := config.Default()
	start := time.Unix(1800000000, 0)
	b.ReportAllocs()
	for b.Loop() {
		eng := NewEngine(cfg, nil, false, "audit", "/p", "s", "패키지의 설정을 점검하고 정리해 줘")
		for i := range 3000 {
			eng.Observe(&event.Event{
				Kind: event.KindTool, Tool: event.ToolRead, Category: event.CatExplore,
				Seq: int64(i + 1), TS: start.Add(time.Duration(i) * 6 * time.Second),
				Paths: []string{"config.go"}, Text: "package config", CostMicroKRW: int64(1_000_000 + i),
			})
		}
	}
}

func TestVelocityFloorAndCooldown(t *testing.T) {
	cfg := config.Default()
	cfg.Detectors.S8.VelocityFloorKRWPerMin = 300
	cfg.Detectors.S8.VelocityMultiplier = 2
	e := NewEngine(cfg, nil, false, "audit", "/p", "s", "")
	start := time.Unix(1800000000, 0)
	var seq int64
	observe := func(minute, won int64) *Signal {
		seq++
		return fired(e.Observe(&event.Event{Seq: seq, Kind: event.KindMessage, TS: start.Add(time.Duration(minute) * time.Minute), CostMicroKRW: won * 1_000_000}), "s8.velocity")
	}
	for i := int64(0); i < 6; i++ {
		observe(i, 10*(1+i))
	}
	if observe(15, 1500) != nil {
		t.Fatal("exactly at the floor")
	}
	v := observe(15, 5)
	if v == nil || v.Facts["median_krw"] != int64(40) || v.Facts["per_min_krw"] != int64(301) {
		t.Fatalf("unexpected rate or median: %+v", v)
	}
	if observe(16, 2100) != nil || observe(20, 2100) != nil {
		t.Fatal("rate fired during cooldown")
	}
	if observe(25, 2100) == nil {
		t.Fatal("rate did not fire after cooldown")
	}
}

func TestUsageSummaryOutOfOrderProgress(t *testing.T) {
	s := &State{LastProgress: -1}
	for _, seq := range []int64{2, 9, 5, 12} {
		s.Events = append(s.Events, &event.Event{Seq: seq, Usage: event.Usage{In: seq}})
		s.LastProgress = seq
		assertUsage(t, s)
	}
	s.LastProgress = 5
	assertUsage(t, s)
	s.Events[1].Usage.Out = 30
	s.invalidateUsage(s.Events[1])
	assertUsage(t, s)
}
