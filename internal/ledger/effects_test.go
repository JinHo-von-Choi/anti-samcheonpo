package ledger

import (
	"path/filepath"
	"testing"
)

func TestEffectRestartAndRefusalScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	e := EffectDecision{ID: "first", Project: "p", Task: "task", Session: "sender", Kind: "erase", State: "reserved"}
	keys := []string{"device"}
	if err = db.DecideEffect(e, keys); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e.ID, e.Session = "retry", "receiver"
	if err = db.DecideEffect(e, keys); err == nil {
		t.Fatal("restart released reservation")
	}
	if err = db.FinishEffect("p", "first", "withdrawn"); err != nil {
		t.Fatal(err)
	}
	if err = db.DecideEffect(e, keys); err == nil {
		t.Fatal("rejection lost on handoff")
	}
	if err = db.ReconsiderEffect("p", "other", "first"); err == nil {
		t.Fatal("unrelated scope")
	}
	if err = db.ReconsiderEffect("p", "task", "first"); err != nil {
		t.Fatal(err)
	}
	if open, err := db.OpenEffects("p"); err != nil || len(open) != 0 {
		t.Fatal("reconsidered implied consent")
	}
	if err = db.DecideEffect(e, keys); err != nil {
		t.Fatal(err)
	}
	if err = db.FinishEffect("p", "first", "returned"); err == nil {
		t.Fatal("stale result cleared reservation")
	}
}
