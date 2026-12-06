package mcode

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveUsageBindsManifestAndReadsAppendsOnce(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	dir := filepath.Join(root, now.Format("2006/01/02"), "native")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"sessionId":"session-1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	record := `{"message":{"role":"assistant","timestamp":1796533898000,"model":"model","usage":{"input":12,"output":3,"cacheRead":7,"cacheWrite":2}}}`
	path := filepath.Join(dir, "messages.jsonl")
	if err := os.WriteFile(path, []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	if got := UsageSource(root, path, "another-session", now); got != "" {
		t.Fatalf("matched a different session: %q", got)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := UsageSource(root, filepath.Join(root, "compatible.jsonl"), "session-1", now); got != canonical {
		t.Fatalf("compatible reference did not resolve to the matching native stream: %q", got)
	}
	tracker := &LiveUsage{Path: path}
	if got, pending, err := tracker.Poll(1 << 20); err != nil || !pending || len(got) != 0 {
		t.Fatalf("partial record: %+v %v %v", got, pending, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n" + record + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got, pending, err := tracker.Poll(1 << 20)
	if err != nil || pending || len(got) != 2 || got[0].Usage.Total() != 24 || got[0].Ref == got[1].Ref {
		t.Fatalf("append accounting: %+v %v %v", got, pending, err)
	}
	if again, _, err := tracker.Poll(1 << 20); err != nil || len(again) != 0 {
		t.Fatalf("duplicate poll: %+v %v", again, err)
	}
	restart := &LiveUsage{Path: path}
	again, _, err := restart.Poll(1 << 20)
	if err != nil || len(again) != 2 || again[0].Ref != got[0].Ref {
		t.Fatalf("restart lost record identity: %+v %v", again, err)
	}
}
