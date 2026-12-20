// Package storekeep keeps an app's storage from growing without bound. An app
// describes what may go: rows of log-like tables past their age, backups past
// the newest few. A pass deletes them and returns the freed database pages to
// the file system. Everything is declared by the app; nothing here knows any
// app's schema.
package storekeep

import (
	"context"
	"database/sql"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Plan is one app's storage policy.
type Plan struct {
	// DB is the database's writer pool; Path is its file.
	DB   *sql.DB
	Path string
	// Tables are the row rules, Backups the folders whose newest entries stay.
	Tables  []Table
	Backups []Backups
	// EnvPrefix and Getenv let an operator change a rule without a build:
	// <EnvPrefix>_KEEP_DAYS_<TABLE> sets its age in days, and 0 turns it off.
	EnvPrefix string
	Getenv    func(string) string
	// Quiet says whether the database may be locked for a while now. The one
	// full compaction an older database needs waits for it; nil means always.
	Quiet func() bool
	// Every is the time between passes (default a day), Delay the wait before
	// the first one (default ten minutes, so startup stays quick).
	Every, Delay time.Duration
	Log          *slog.Logger
}

// Report is what one pass did.
type Report struct {
	Deleted        map[string]int64
	BackupsRemoved int
	Space          Reclaimed
}

// Start runs passes in the background until ctx ends.
func Start(ctx context.Context, p Plan) {
	every, delay := p.Every, p.Delay
	if every <= 0 {
		every = 24 * time.Hour
	}
	if delay <= 0 {
		delay = 10 * time.Minute
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				p.Run(ctx)
				timer.Reset(every)
			}
		}
	}()
}

// Run makes one pass: rows, then backups, then free pages. A failing step is
// logged and the others still run.
func (p Plan) Run(ctx context.Context) Report {
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	report := Report{Deleted: map[string]int64{}}
	now := time.Now()
	for _, t := range p.Tables {
		t.Keep = p.keep(t, log)
		if t.Keep <= 0 {
			continue
		}
		n, err := Prune(ctx, p.DB, t, now)
		if n > 0 {
			report.Deleted[t.Table] += n
		}
		if err != nil {
			log.Warn("storekeep: pruning failed", "table", t.Table, "error", err)
		}
	}
	for _, b := range p.Backups {
		n, err := KeepNewest(b.Dir, b.Match, b.Keep)
		report.BackupsRemoved += n
		if err != nil {
			log.Warn("storekeep: backup rotation failed", "dir", b.Dir, "error", err)
		}
	}
	quiet := p.Quiet == nil || p.Quiet()
	space, err := Reclaim(ctx, p.DB, p.Path, quiet)
	report.Space = space
	if err != nil {
		log.Warn("storekeep: reclaiming space failed", "error", err)
	}
	if len(report.Deleted) > 0 || report.BackupsRemoved > 0 || space.Bytes > 0 || space.Deferred != "" {
		log.Info("storekeep: pass done", "deleted", report.Deleted, "backupsRemoved", report.BackupsRemoved,
			"reclaimedBytes", space.Bytes, "compacted", space.Compacted, "deferred", space.Deferred)
	}
	return report
}

// keep is the rule's age after any operator override.
func (p Plan) keep(t Table, log *slog.Logger) time.Duration {
	if p.Getenv == nil || p.EnvPrefix == "" {
		return t.Keep
	}
	name := p.EnvPrefix + "_KEEP_DAYS_" + envName(t.Table)
	raw := strings.TrimSpace(p.Getenv(name))
	if raw == "" {
		return t.Keep
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		log.Warn("storekeep: ignoring invalid retention", "env", name, "value", raw)
		return t.Keep
	}
	return time.Duration(days) * 24 * time.Hour
}

func envName(table string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, table)
}
