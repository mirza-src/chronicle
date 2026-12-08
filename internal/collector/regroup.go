package collector

import (
	"context"
	"os"
	"path/filepath"
)

// Regroup discards the efforts and their notes and queues every session
// for processing again, so they are grouped under the current rules.
// Efforts with an open or merged draft PR are kept (without sessions) so
// their PRs stay linked; open ones are redrafted from their new notes once
// regrouping is done. Findings-only sessions are left alone (they feed no
// efforts); unknown ones are classified again (moved directories).
func (c *Collector) Regroup(ctx context.Context) (int, error) {
	db := c.Store.DB()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var keep []string
	rows, err := tx.QueryContext(ctx, `SELECT slug FROM efforts WHERE status IN ('drafted','published')`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		keep = append(keep, s)
	}
	rows.Close()
	for _, q := range []string{
		`DELETE FROM kv WHERE key LIKE 'processed-msgs:%' AND substr(key, 16) IN (SELECT key FROM sessions WHERE class IN ('full','unknown',''))`,
		`DELETE FROM kv WHERE key LIKE 'processed-users:%' AND substr(key, 17) IN (SELECT key FROM sessions WHERE class IN ('full','unknown',''))`,
		`DELETE FROM effort_sessions`,
		`DELETE FROM efforts WHERE status NOT IN ('drafted','published')`,
		`DELETE FROM nudges WHERE answered=0 AND kind IN ('assign','finished','quiet','visibility','cap')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET state='new' WHERE source != 'zsh' AND state IN ('processed','new','duplicate') AND class IN ('full','unknown','')`)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, slug := range keep {
		e, err := c.Store.Effort(ctx, slug)
		if err == nil && e != nil && e.Status == "drafted" {
			_ = c.Store.Set(ctx, "redraft:"+slug, "1")
		}
	}
	// Notes start over too; git keeps the old ones in history.
	dir := filepath.Join(c.Cfg.NotesRepo, "efforts")
	if entries, err := os.ReadDir(dir); err == nil {
		var paths []string
		for _, e := range entries {
			if !e.IsDir() {
				_ = os.Remove(filepath.Join(dir, e.Name()))
				paths = append(paths, filepath.Join("efforts", e.Name()))
			}
		}
		if len(paths) > 0 {
			if err := c.notes().CommitRemoved(ctx, "notes: regroup all sessions", paths...); err != nil {
				return 0, err
			}
		}
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
