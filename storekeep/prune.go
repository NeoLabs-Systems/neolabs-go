package storekeep

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Unit is how a table stores its timestamps.
type Unit int

const (
	// Text is SQLite date text: datetime('now'), or ISO 8601 with T and Z.
	Text Unit = iota
	UnixSeconds
	UnixMillis
)

// Table deletes the rows of Table whose Column is older than Keep. Where, raw
// SQL from the app, narrows the rule, for example to finished runs only. Rows
// with no timestamp are never deleted. The table must have a rowid, and rows
// other tables still reference must either cascade or be excluded by Where.
type Table struct {
	Table, Column string
	Unit          Unit
	Where         string
	Keep          time.Duration
}

// batch is how many rows one statement deletes: small enough that the app's
// own writes get the lock between batches.
const batch = 2000

// Prune deletes what rule t allows as of now, in batches, and returns how many
// rows went.
func Prune(ctx context.Context, db *sql.DB, t Table, now time.Time) (int64, error) {
	if t.Table == "" || t.Column == "" || t.Keep <= 0 {
		return 0, nil
	}
	cutoff := now.Add(-t.Keep).UTC()
	var arg any
	cond := fmt.Sprintf("%s < ?", quote(t.Column))
	switch t.Unit {
	case UnixSeconds:
		arg = cutoff.Unix()
	case UnixMillis:
		arg = cutoff.UnixMilli()
	default:
		cond = fmt.Sprintf("julianday(%s) < julianday(?)", quote(t.Column))
		arg = cutoff.Format("2006-01-02 15:04:05")
	}
	if strings.TrimSpace(t.Where) != "" {
		cond += " AND (" + t.Where + ")"
	}
	table := quote(t.Table)
	stmt := fmt.Sprintf("DELETE FROM %s WHERE rowid IN (SELECT rowid FROM %s WHERE %s LIMIT %d)", table, table, cond, batch)
	var total int64
	for {
		res, err := db.ExecContext(ctx, stmt, arg)
		if err != nil {
			return total, fmt.Errorf("storekeep: prune %s: %w", t.Table, err)
		}
		n, _ := res.RowsAffected()
		total += n
		if n < batch {
			return total, nil
		}
		if err := pause(ctx); err != nil {
			return total, err
		}
	}
}

// pause lets other writers in between two long steps.
func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(25 * time.Millisecond):
		return nil
	}
}

func quote(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
