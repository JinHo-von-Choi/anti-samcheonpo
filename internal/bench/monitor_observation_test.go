package bench

import (
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

func TestMonitorAttachmentRequiresMatchingSessionEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	db, err := ledger.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.UpsertLive("observed", "codex", t.TempDir(), "", "model"); err != nil {
		t.Fatal(err)
	}
	if err = db.InsertLiveEvent("observed", &event.Event{Kind: event.KindTool, Tool: event.ToolShell, TS: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if n, _, _, problem := monitorObservation(path, "missing", ""); n != 0 || problem == "" {
		t.Fatal("unrelated session accepted")
	}
	v := detect.Signal{ID: "stop-v", Rule: "s5.unjustified_stop", Level: 1}
	if err := db.RecordInterventionDetailed(v, "observed", "agent", true, ledger.InterventionMetadata{Phase: "stop"}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkInterventionOutput("observed", v.ID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, d, actions, problem := monitorObservation(path, "observed", v.Rule); n != 1 || d != 1 || actions == nil ||
		actions.TargetDeliveries == nil || *actions.TargetDeliveries != 1 || actions.PrintedStopHolds != 1 || actions.UserReproaches != 0 || problem != "" {
		t.Fatal(n, d, actions, problem)
	}
}
