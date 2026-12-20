package storekeep

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/NeoLabs-Systems/neolabs-go/diskspace"
)

// autoVacuumIncremental is SQLite's auto_vacuum mode 2.
const autoVacuumIncremental = 2

// Thresholds; variables so tests can use small databases.
var (
	// worthReclaiming is the least free space a pass bothers returning.
	worthReclaiming int64 = 16 << 20
	// worthCompacting is the least free space, and share of the file, that
	// justifies the one full rewrite an older database needs.
	worthCompacting      int64 = 64 << 20
	worthCompactingShare int64 = 4
	// stepPages is how many pages one incremental step frees.
	stepPages int64 = 4096
	// copyMargin is the room kept free beyond the copy a rewrite makes.
	copyMargin int64 = 256 << 20
)

// Reclaimed is what Reclaim did.
type Reclaimed struct {
	// Bytes is how much the file shrank.
	Bytes int64
	// Compacted is set when the database was rewritten once to switch it to
	// incremental vacuum.
	Compacted bool
	// Deferred says why a needed compaction did not run.
	Deferred string
}

type pages struct{ size, count, free, mode int64 }

func readPages(ctx context.Context, db *sql.DB) (pages, error) {
	var p pages
	for _, q := range []struct {
		pragma string
		into   *int64
	}{{"page_size", &p.size}, {"page_count", &p.count}, {"freelist_count", &p.free}, {"auto_vacuum", &p.mode}} {
		if err := db.QueryRowContext(ctx, "PRAGMA "+q.pragma).Scan(q.into); err != nil {
			return p, fmt.Errorf("storekeep: read %s: %w", q.pragma, err)
		}
	}
	return p, nil
}

// Reclaim returns free pages to the file system. A database in incremental
// mode gives them back in small steps. An older one needs a single full
// rewrite to switch modes: it runs only when quiet is true, the free space is
// worth it, and the disks have room for the copy SQLite makes.
func Reclaim(ctx context.Context, db *sql.DB, path string, quiet bool) (Reclaimed, error) {
	var out Reclaimed
	before, err := readPages(ctx, db)
	if err != nil {
		return out, err
	}
	wasted := before.free * before.size
	if before.mode == autoVacuumIncremental {
		if wasted < worthReclaiming {
			return out, nil
		}
		for remaining := before.free; remaining > 0; remaining -= stepPages {
			if _, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", stepPages)); err != nil {
				return out, fmt.Errorf("storekeep: incremental vacuum: %w", err)
			}
			if err := pause(ctx); err != nil {
				return out, err
			}
		}
	} else {
		if wasted < worthCompacting || before.free*worthCompactingShare < before.count {
			return out, nil
		}
		if !quiet {
			out.Deferred = "busy"
			return out, nil
		}
		if why := roomForCopy(path, (before.count-before.free)*before.size); why != "" {
			out.Deferred = why
			return out, nil
		}
		for _, stmt := range []string{"PRAGMA auto_vacuum = INCREMENTAL", "VACUUM"} {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return out, fmt.Errorf("storekeep: compact: %w", err)
			}
		}
		out.Compacted = true
	}
	// The freed pages leave the file once the write-ahead log is folded in.
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return out, fmt.Errorf("storekeep: checkpoint: %w", err)
	}
	after, err := readPages(ctx, db)
	if err != nil {
		return out, err
	}
	out.Bytes = max(0, before.count*before.size-after.count*after.size)
	return out, nil
}

// roomForCopy says why a full rewrite of live bytes would not fit, or "".
// SQLite builds the copy in the temp directory and then writes it through the
// write-ahead log next to the database.
func roomForCopy(path string, live int64) string {
	if free, _ := diskspace.Capacity(filepath.Dir(path)); free < 2*live+copyMargin {
		return "not enough disk space next to the database"
	}
	if free, _ := diskspace.Capacity(os.TempDir()); free < live+copyMargin {
		return "not enough disk space in the temp directory"
	}
	return ""
}
