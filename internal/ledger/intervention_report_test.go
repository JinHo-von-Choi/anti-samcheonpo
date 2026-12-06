package ledger

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func TestInterventionSummaryKeepsCohortsAndDeduplicatesOutput(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	since := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	during := since.Add(500 * time.Millisecond)
	for id, started := range map[string]time.Time{"old": since.Add(-time.Second), "new": during} {
		if err := db.UpsertLive(id, "codex", t.TempDir(), "", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("UPDATE session SET started_at=? WHERE id=?", ts(started), id); err != nil {
			t.Fatal(err)
		}
	}
	const rule = "s5.unjustified_stop"
	v := detect.Signal{ID: "old-v", Rule: rule, Primary: true, Level: 1, Seq: 2}
	if err := db.InsertLiveVerdict("old", v, "", ""); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.RecordInterventionDetailed(v, "old", "agent", true, InterventionMetadata{Phase: "stop"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.MarkInterventionOutput("old", v.ID, true, during); err != nil {
		t.Fatal(err)
	}
	v.ID = "new-v"
	if err := db.InsertLiveVerdict("new", v, "", ""); err != nil {
		t.Fatal(err)
	}
	ev := &event.Event{Seq: 2, Decisions: []event.Decision{{Rule: rule, Code: "stop_already_held"}}}
	if err := db.SaveEventObservation("new", ev); err != nil {
		t.Fatal(err)
	}
	unlinked := &event.Event{Seq: 3, Decisions: []event.Decision{{Rule: "s3.drift", Code: "semantic_unknown"}}}
	if err := db.SaveEventObservation("new", unlinked); err != nil {
		t.Fatal(err)
	}
	payload := `{"agent":"codex","rule":"s5.unjustified_stop","stage":"effect_observed","created_at":"2026-11-30T00:00:00.5Z","observation":"recurrence_observed"}`
	if _, err := db.Exec("INSERT INTO recovery_attempt(id,agent,session_id,revision,payload) VALUES(?,?,?,?,?)", "attempt", "codex", "old", 1, payload); err != nil {
		t.Fatal(err)
	}
	report, err := db.InterventionSummary(t.Context(), since, "codex", "live", false)
	if err != nil || len(report.Rows) != 2 {
		t.Fatalf("summary: %+v %v", report, err)
	}
	if got := report.Rows[0]; got.Rule != "s3.drift" || got.Verdicts != 0 || got.DecisionReasons["semantic_unknown"] != 1 {
		t.Fatalf("unlinked decision was lost: %+v", got)
	}
	r := report.Rows[1]
	if r.Verdicts != 1 || r.EmittedVerdicts != 1 || r.PrintedVerdicts != 1 || r.StopHolds != 1 || r.RecordedBlocks != 0 ||
		r.UnknownHostReceipts != 1 || r.Attempts != 1 || r.ObservedAttempts != 1 ||
		r.RecoveryReasons["recurrence_observed"] != 1 || r.DecisionReasons["stop_already_held"] != 1 {
		t.Fatalf("wrong cohort or duplicate: %+v", r)
	}
}
