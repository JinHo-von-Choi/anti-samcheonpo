package adapter_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/claude"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/codex"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/mcode"
)

func BenchmarkPollUnchanged(b *testing.B) {
	path := filepath.Join(b.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		b.Fatal(err)
	}
	cl := claude.NewUsageTracker(path)
	cx := codex.NewTracker(path)
	mc := &mcode.LiveUsage{Path: path}
	for _, tc := range []struct {
		name string
		poll func() error
	}{
		{"claude", func() error { _, err := cl.Poll(); return err }},
		{"codex", func() error { _, err := cx.Poll(); return err }},
		{"mcode", func() error { _, _, err := mc.Poll(1 << 20); return err }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if err := tc.poll(); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := tc.poll(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestCodexPollWaitsForNewlineAcrossBuffers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	line := `{"type":"event_msg","pad":"` + strings.Repeat("a", (1<<20)+100) + `","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":19,"total_tokens":19}}}}`
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	tracker := codex.NewTracker(path)
	if tracker.Offset != 0 {
		t.Fatal("partial line consumed")
	}
	if err := os.WriteFile(path, []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := tracker.Poll()
	if err != nil || len(got) != 1 || got[0].In != 19 {
		t.Fatalf("first delta %v, %v", got, err)
	}
	if again, err := tracker.Poll(); err != nil || len(again) != 0 {
		t.Fatalf("duplicate delta %v, %v", again, err)
	}
}
