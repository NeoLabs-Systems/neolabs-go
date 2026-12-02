package dbx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/runtimecfg"
)

const defaultSnapshotKeep = 3

var migrationSnapshotName = regexp.MustCompile(`^pre-migration-v\d+-.+\.db$`)

// SnapshotOptions configures pre-migration SQLite snapshots.
type SnapshotOptions struct {
	// Dir is the private directory where pre-migration snapshots are written.
	// If empty, MigrateWithSnapshot skips snapshotting and behaves like Migrate.
	Dir string
	// Keep is the maximum number of snapshots retained (defaults to 3).
	Keep int
}

// BaselineSteps builds a migration slice for apps that transitioned from an
// existing baseline SQL schema at legacyVersion, appending Go-era steps after.
func BaselineSteps(baselineSQL string, legacyVersion int, goSteps ...Step) []Step {
	steps := make([]Step, 0, legacyVersion+len(goSteps))
	if legacyVersion > 0 {
		steps = append(steps, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, baselineSQL)
			return err
		})
		for i := 1; i < legacyVersion; i++ {
			steps = append(steps, func(context.Context, *sql.Tx) error { return nil })
		}
	}
	steps = append(steps, goSteps...)
	return steps
}

// MigrateWithSnapshot backs up an existing older database via VACUUM INTO
// before applying pending migrations, refusing unversioned non-empty databases
// after saving a snapshot so no data is altered blindly.
func MigrateWithSnapshot(ctx context.Context, db *sql.DB, steps []Step, opts SnapshotOptions) error {
	var current int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return fmt.Errorf("dbx: read user_version: %w", err)
	}
	if current > len(steps) {
		return fmt.Errorf("dbx: database schema version %d is newer than this build supports (%d); upgrade the app", current, len(steps))
	}
	if opts.Dir != "" {
		keep := opts.Keep
		if keep <= 0 {
			keep = defaultSnapshotKeep
		}
		if current == 0 {
			var appObjects int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
				WHERE name NOT LIKE 'sqlite_%' AND type IN ('table','view','trigger')`).Scan(&appObjects); err != nil {
				return fmt.Errorf("dbx: inspect unversioned database: %w", err)
			}
			if appObjects != 0 {
				if err := snapshotBeforeMigration(ctx, db, current, opts.Dir, keep); err != nil {
					return err
				}
				return errors.New("dbx: database contains tables but reports user_version 0; a private pre-migration snapshot was saved and no changes were made")
			}
		}
		if current > 0 && current < len(steps) {
			if err := snapshotBeforeMigration(ctx, db, current, opts.Dir, keep); err != nil {
				return err
			}
		}
	}
	return Migrate(ctx, db, steps)
}

func snapshotBeforeMigration(ctx context.Context, db *sql.DB, current int, snapshotDir string, keep int) error {
	if err := runtimecfg.EnsurePrivateDir(snapshotDir); err != nil {
		return fmt.Errorf("dbx: create snapshot dir %s: %w", snapshotDir, err)
	}
	stamp := time.Now().UTC().Format("2006-01-02T15-04-05Z")
	path := filepath.Join(snapshotDir, fmt.Sprintf("pre-migration-v%d-%s.db", current, stamp))
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("dbx: snapshot database into %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("dbx: secure snapshot %s: %w", path, err)
	}
	return pruneSnapshots(snapshotDir, keep)
}

func pruneSnapshots(snapshotDir string, keep int) error {
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return err
	}
	type snap struct {
		name    string
		modTime time.Time
	}
	var snaps []snap
	for _, entry := range entries {
		if entry.IsDir() || !migrationSnapshotName.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		snaps = append(snaps, snap{name: entry.Name(), modTime: info.ModTime()})
	}
	sort.Slice(snaps, func(i, j int) bool {
		if snaps[i].modTime.Equal(snaps[j].modTime) {
			return snaps[i].name > snaps[j].name
		}
		return snaps[i].modTime.After(snaps[j].modTime)
	})
	if len(snaps) > keep {
		for _, stale := range snaps[keep:] {
			if err := os.Remove(filepath.Join(snapshotDir, stale.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
