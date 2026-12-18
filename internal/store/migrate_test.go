package store

import (
	"path/filepath"
	"testing"
)

// A database migrated by the branch whose v4 added runs.escalated_at must
// still open, and must gain the indexes that the other v4 created.
func TestMigrateReconcilesDivergentV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reeve.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP INDEX idx_runs_status`,
		`DELETE FROM schema_migrations WHERE version = 5`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_runs_status'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("idx_runs_status was not recreated")
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('runs') WHERE name = 'escalated_at'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("runs.escalated_at columns = %d, want 1", n)
	}
}
