package dbx

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateWithSnapshotAndBaselineSteps(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	snapDir := filepath.Join(dir, "snapshots")

	db, err := Open(ctx, dbPath, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	stepsV1 := BaselineSteps(`CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT);`, 2)
	if err := MigrateWithSnapshot(ctx, db.W, stepsV1, SnapshotOptions{Dir: snapDir, Keep: 2}); err != nil {
		t.Fatalf("initial migrate: %v", err)
	}
	// Fresh DB should not create a snapshot.
	if _, err := os.Stat(snapDir); !os.IsNotExist(err) {
		t.Fatalf("expected no snapshot dir on fresh db")
	}

	// Now add a v3 step; should snapshot before migrating.
	stepsV3 := BaselineSteps(`CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT);`, 2,
		func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `ALTER TABLE items ADD COLUMN extra TEXT;`)
			return err
		},
	)
	if err := MigrateWithSnapshot(ctx, db.W, stepsV3, SnapshotOptions{Dir: snapDir, Keep: 2}); err != nil {
		t.Fatalf("upgrade migrate: %v", err)
	}
	entries, err := os.ReadDir(snapDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 snapshot, got %d (err=%v)", len(entries), err)
	}
}
