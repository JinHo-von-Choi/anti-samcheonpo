package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sync"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

// Worker phase times are cumulative. They can overlap when workers > 1.
type auditProfile struct {
	dir   string
	cpu   *os.File
	start uint64
	sql   ledger.SQLCounter
	mu    sync.Mutex
	times map[string]time.Duration
}

func startAuditProfile(dir string) (*auditProfile, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "cpu.pprof"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		f.Close()
		return nil, err
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return &auditProfile{dir: dir, cpu: f, start: m.TotalAlloc, times: map[string]time.Duration{}}, nil
}

func (p *auditProfile) stage(name string) func() {
	if p == nil {
		return func() {}
	}
	start := time.Now()
	return func() {
		d := time.Since(start)
		p.mu.Lock()
		p.times[name] += d
		p.mu.Unlock()
	}
}

func (p *auditProfile) finish() error {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	pprof.StopCPUProfile()
	if err := p.cpu.Close(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	data, err := json.Marshal(map[string]any{"phase_ns": p.times, "allocated_bytes": m.TotalAlloc - p.start, "sql_calls": p.sql.Load()})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(p.dir, "audit.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
