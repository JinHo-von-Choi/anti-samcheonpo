package ledger

import (
	"database/sql"
	"testing"
)

func TestFreshLedgerRollsBackAllPendingVersions(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// A name conflict in version 3 must also roll back versions 1 and 2.
	if _, err := db.Exec("CREATE TABLE intent_revision (conflict TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err == nil {
		t.Fatal("expected a schema conflict")
	}
	var tables, versions int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='session'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_version").Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if tables != 0 || versions != 0 {
		t.Fatalf("partial schema: tables=%d versions=%d", tables, versions)
	}
}
