package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAuditProfileIsPrivateAndDoesNotOverwrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	p, err := startAuditProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			defer p.stage("parse")()
			p.sql.Add(1)
			// An atomic increment alone can finish within one Windows clock tick.
			time.Sleep(time.Millisecond)
		})
	}
	wg.Wait()
	if err = p.finish(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metrics struct {
		SQL    int              `json:"sql_calls"`
		Phases map[string]int64 `json:"phase_ns"`
	}
	if err = json.Unmarshal(data, &metrics); err != nil || metrics.SQL != 4 || metrics.Phases["parse"] <= 0 {
		t.Fatalf("metrics %s %v", data, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "cpu.pprof")); err != nil || info.Size() == 0 {
		t.Fatalf("missing CPU profile %v", err)
	}
	if _, err = startAuditProfile(dir); err == nil {
		t.Fatal("existing directory replaced")
	}
}
