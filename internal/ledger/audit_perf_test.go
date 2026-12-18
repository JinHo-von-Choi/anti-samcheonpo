package ledger

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/analyze"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func auditRows(n int) *analyze.Result {
	s := &event.Session{ID: "audit", Agent: "claude", Mode: "audit", SourcePath: "test.jsonl"}
	for i := 1; i <= n; i++ {
		s.Events = append(s.Events, &event.Event{SessionID: s.ID, Seq: int64(i), TS: time.Unix(int64(i), 0), Kind: event.KindTool, Tool: event.ToolRead, Paths: []string{"src/f.py"}, Category: event.CatExplore, ResultObserved: true, Priced: true, Bucket: analyze.BucketExplore})
	}
	return &analyze.Result{Session: s, FormatOK: true}
}

func TestAuditBatchRollbackAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	var calls SQLCounter
	db, err := OpenCounted(path, &calls)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := auditRows(193)
	first, err := db.SaveAnalysis(r, 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER stop_batch BEFORE INSERT ON event_observation WHEN NEW.seq=133 BEGIN SELECT RAISE(ABORT, 'stop batch'); END`); err != nil {
		t.Fatal(err)
	}
	r.Session.Events[0].Summary = "changed"
	if _, err = db.SaveAnalysis(r, 2, 2, nil); err == nil {
		t.Fatal("injected write failure ignored")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, sealed, err := reopened.StoredResult(r.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sealed.Head != first.Head || got.Session.Events[0].Summary != "" || !reopened.NeedsAudit(r.Session.SourcePath, 2, 2) {
		t.Fatal("partial replacement survived rollback")
	}
	if _, err = reopened.Exec("DROP TRIGGER stop_batch"); err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.SaveAnalysis(r, 2, 2, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = reopened.QueryRow("SELECT count(*) FROM event_observation WHERE session_id=?", r.Session.ID).Scan(&n); err != nil || n != len(r.Session.Events) {
		t.Fatalf("tail rows missing: %d %v", n, err)
	}
	if calls.Load() < uint64(n) {
		t.Fatal("missing prepared statement executions")
	}
}

func BenchmarkAuditSave(b *testing.B) {
	db, err := Open(filepath.Join(b.TempDir(), "ledger.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	r := auditRows(1024)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := db.SaveAnalysis(r, 1, 1, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAuditSnapshot(b *testing.B) {
	r := auditRows(1024)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := encodeSnapshot(r); err != nil {
			b.Fatal(err)
		}
	}
}

func TestSnapshotWireFormatAtChunkBoundaries(t *testing.T) {
	for _, n := range []int{0, 1, 127, 128, 129, 256, 257} {
		r := auditRows(n)
		snap := receiptSnapshot{Result: *r}
		for _, ev := range r.Session.Events {
			ev.Summary = "경로 <&> \n \"quote\""
			row := snapshotEvent(ev)
			snap.Events = append(snap.Events, &row)
		}
		want, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		got, err := encodeSnapshot(r)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%d events, wire format changed: %v", n, err)
		}
	}
}
