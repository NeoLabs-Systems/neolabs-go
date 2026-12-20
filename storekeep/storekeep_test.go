package storekeep

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// db stands in for dbx.Open (which imports this package): one writer
// connection in WAL mode, incremental unless legacy.
type db struct{ W *sql.DB }

func openAt(t *testing.T, path string, legacy bool) db {
	t.Helper()
	dsn := "file:" + path + "?_pragma=auto_vacuum(2)&_pragma=journal_mode(WAL)"
	if legacy {
		dsn = "file:" + path + "?_pragma=journal_mode(WAL)"
	}
	w, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	w.SetMaxOpenConns(1)
	t.Cleanup(func() { w.Close() })
	return db{W: w}
}

func openDB(t *testing.T, path string) db { return openAt(t, path, false) }

func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPruneDeletesOnlyOldRowsTheRuleAllows(t *testing.T) {
	d := openDB(t, filepath.Join(t.TempDir(), "a.db"))
	ctx := context.Background()
	d.W.Exec(`CREATE TABLE events (id INTEGER PRIMARY KEY, status TEXT, created_at TEXT, at_ms INTEGER)`)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	old, recent := now.Add(-40*24*time.Hour), now.Add(-time.Hour)
	tx, _ := d.W.Begin()
	// More old rows than one batch, in both text formats apps write.
	for i := range 4500 {
		stamp := old.Format("2006-01-02 15:04:05")
		if i%2 == 0 {
			stamp = old.Format("2006-01-02T15:04:05.000Z")
		}
		tx.Exec(`INSERT INTO events (status, created_at, at_ms) VALUES ('done', ?, ?)`, stamp, old.UnixMilli())
	}
	tx.Exec(`INSERT INTO events (status, created_at, at_ms) VALUES ('running', ?, ?)`, old.Format(time.RFC3339), old.UnixMilli())
	tx.Exec(`INSERT INTO events (status, created_at, at_ms) VALUES ('done', ?, ?)`, recent.Format(time.RFC3339), recent.UnixMilli())
	tx.Exec(`INSERT INTO events (status, created_at) VALUES ('done', NULL)`)
	tx.Commit()

	n, err := Prune(ctx, d.W, Table{Table: "events", Column: "created_at", Where: "status = 'done'", Keep: 30 * 24 * time.Hour}, now)
	if err != nil || n != 4500 {
		t.Fatalf("deleted %d, err %v", n, err)
	}
	if left := count(t, d.W, `SELECT COUNT(*) FROM events`); left != 3 {
		t.Fatalf("%d rows left, want the running, recent and undated ones", left)
	}
	d.W.Exec(`UPDATE events SET status = 'done'`)
	n, _ = Prune(ctx, d.W, Table{Table: "events", Column: "at_ms", Unit: UnixMillis, Keep: 30 * 24 * time.Hour}, now)
	if n != 1 {
		t.Fatalf("millisecond rule deleted %d", n)
	}
}

func TestEnvironmentOverridesOrDisablesARule(t *testing.T) {
	env := map[string]string{"APP_KEEP_DAYS_RUN_EVENTS": "0", "APP_KEEP_DAYS_LOGINS": "7", "APP_KEEP_DAYS_JOBS": "soon"}
	p := Plan{EnvPrefix: "APP", Getenv: func(k string) string { return env[k] }}
	month := 30 * 24 * time.Hour
	for table, want := range map[string]time.Duration{"run_events": 0, "logins": 7 * 24 * time.Hour, "jobs": month, "other": month} {
		if got := p.keep(Table{Table: table, Keep: month}, quietLog()); got != want {
			t.Errorf("%s: keep %v, want %v", table, got, want)
		}
	}
}

func TestKeepNewestRemovesOlderMatchingEntries(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i, name := range []string{"pre-update-a", "pre-update-b", "pre-update-c", "pre-install-x", "notes.txt"} {
		path := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".txt") {
			os.WriteFile(path, []byte("x"), 0o600)
		} else {
			os.Mkdir(path, 0o700)
		}
		at := base.Add(time.Duration(i) * time.Minute)
		os.Chtimes(path, at, at)
	}
	removed, err := KeepNewest(dir, func(n string) bool { return strings.HasPrefix(n, "pre-") }, 2)
	if err != nil || removed != 2 {
		t.Fatalf("removed %d, err %v", removed, err)
	}
	for _, name := range []string{"pre-update-c", "pre-install-x", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s should stay", name)
		}
	}
	if n, err := KeepNewest(filepath.Join(dir, "missing"), func(string) bool { return true }, 1); n != 0 || err != nil {
		t.Fatalf("missing dir: %d, %v", n, err)
	}
}

func fill(t *testing.T, db *sql.DB, rows int) {
	t.Helper()
	db.Exec(`CREATE TABLE IF NOT EXISTS blobs (id INTEGER PRIMARY KEY, data BLOB)`)
	payload := make([]byte, 64<<10)
	tx, _ := db.Begin()
	for range rows {
		tx.Exec(`INSERT INTO blobs (data) VALUES (?)`, payload)
	}
	tx.Commit()
	db.Exec(`DELETE FROM blobs`)
}

func fileSize(t *testing.T, path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}

func TestNewDatabasesGiveSpaceBackInSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	d := openDB(t, path)
	if mode := count(t, d.W, `PRAGMA auto_vacuum`); mode != autoVacuumIncremental {
		t.Fatalf("auto_vacuum %d", mode)
	}
	fill(t, d.W, 400) // ~25 MiB freed
	d.W.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	before := fileSize(t, path)
	got, err := Reclaim(context.Background(), d.W, path, false)
	if err != nil || got.Compacted || got.Bytes < 20<<20 {
		t.Fatalf("reclaimed %+v, err %v", got, err)
	}
	if after := fileSize(t, path); after >= before/2 {
		t.Fatalf("file %d -> %d", before, after)
	}
}

func TestOlderDatabasesAreCompactedOnceWhenQuiet(t *testing.T) {
	defer func(w, c int64) { worthCompacting, copyMargin = w, c }(worthCompacting, copyMargin)
	worthCompacting, copyMargin = 8<<20, 0
	path := filepath.Join(t.TempDir(), "old.db")
	d := openAt(t, path, true)
	d.W.Exec(`CREATE TABLE seed (id INTEGER)`)
	if mode := count(t, d.W, `PRAGMA auto_vacuum`); mode != 0 {
		t.Fatalf("an existing database changed mode on open: %d", mode)
	}
	fill(t, d.W, 200)
	ctx := context.Background()
	if got, _ := Reclaim(ctx, d.W, path, false); got.Deferred != "busy" || got.Compacted {
		t.Fatalf("busy pass: %+v", got)
	}
	got, err := Reclaim(ctx, d.W, path, true)
	if err != nil || !got.Compacted || got.Bytes < 10<<20 {
		t.Fatalf("quiet pass: %+v, err %v", got, err)
	}
	if mode := count(t, d.W, `PRAGMA auto_vacuum`); mode != autoVacuumIncremental {
		t.Fatalf("still mode %d after compaction", mode)
	}
}

func TestRunReportsWhatItDid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r.db")
	d := openDB(t, path)
	d.W.Exec(`CREATE TABLE logs (created_at TEXT)`)
	d.W.Exec(`INSERT INTO logs VALUES (datetime('now', '-100 days')), (datetime('now'))`)
	os.Mkdir(filepath.Join(dir, "backups"), 0o700)
	for _, n := range []string{"b1", "b2"} {
		os.Mkdir(filepath.Join(dir, "backups", n), 0o700)
	}
	r := Plan{DB: d.W, Path: path, Tables: []Table{{Table: "logs", Column: "created_at", Keep: 90 * 24 * time.Hour}},
		Backups: []Backups{{Dir: filepath.Join(dir, "backups"), Match: func(string) bool { return true }, Keep: 1}}, Log: quietLog()}.Run(context.Background())
	if r.Deleted["logs"] != 1 || r.BackupsRemoved != 1 {
		t.Fatalf("report %+v", r)
	}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
