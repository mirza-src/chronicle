// Package store is chronicle's local state: the archive of sessions and the
// bookkeeping around efforts, findings and nudges. One SQLite file in the
// state directory; it never leaves this machine.
package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mirza-src/chronicle/internal/session"
)

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	key         TEXT PRIMARY KEY,     -- source/id
	source      TEXT NOT NULL,
	machine     TEXT NOT NULL,
	dir         TEXT NOT NULL,
	start       INTEGER NOT NULL,     -- unix seconds
	end         INTEGER NOT NULL,
	fingerprint TEXT NOT NULL,        -- changes when the source changes
	body        BLOB NOT NULL,        -- gzip JSON session.Session
	class       TEXT NOT NULL DEFAULT '',   -- full | findings | denied
	repo        TEXT NOT NULL DEFAULT '',
	state       TEXT NOT NULL DEFAULT 'new' -- new | processed | skipped
);
CREATE INDEX IF NOT EXISTS sessions_state ON sessions(state, end);

CREATE TABLE IF NOT EXISTS efforts (
	slug        TEXT PRIMARY KEY,
	title       TEXT NOT NULL,
	summary     TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL DEFAULT 'open', -- open | parked | finished | abandoned | drafted | published
	created     INTEGER NOT NULL,
	last_active INTEGER NOT NULL,
	ask_after   INTEGER NOT NULL DEFAULT 0,   -- parked: when to ask again
	pr_url      TEXT NOT NULL DEFAULT '',
	draft_path  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS effort_sessions (
	effort      TEXT NOT NULL,
	session     TEXT NOT NULL,
	PRIMARY KEY (effort, session)
);

CREATE TABLE IF NOT EXISTS findings (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	session     TEXT NOT NULL,
	title       TEXT NOT NULL,
	body        TEXT NOT NULL,
	status      TEXT NOT NULL DEFAULT 'pending', -- pending | approved | rejected | drafted
	created     INTEGER NOT NULL,
	pr_url      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS nudges (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	kind        TEXT NOT NULL,
	subject     TEXT NOT NULL,        -- effort slug, session key, finding id, ...
	question    TEXT NOT NULL,
	options     TEXT NOT NULL,        -- JSON []string
	payload     TEXT NOT NULL DEFAULT '{}',
	created     INTEGER NOT NULL,
	answer      TEXT NOT NULL DEFAULT '',
	answered    INTEGER NOT NULL DEFAULT 0,
	notified    INTEGER NOT NULL DEFAULT 0,
	UNIQUE (kind, subject, answered)
);

CREATE TABLE IF NOT EXISTS scan_allow (
	value       TEXT PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS repo_visibility (
	repo        TEXT PRIMARY KEY,     -- owner/name
	visibility  TEXT NOT NULL,        -- public | private | unknown
	checked     INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS kv (
	key         TEXT PRIMARY KEY,
	value       TEXT NOT NULL
);
`

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "chronicle.db")+
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	// Columns added after the first release; "duplicate column" means done.
	for _, m := range []string{
		`ALTER TABLE findings ADD COLUMN worth INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE efforts ADD COLUMN worth INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) DB() *sql.DB { return s.db }

// --- sessions ------------------------------------------------------------

// Fingerprint returns the stored fingerprint for key, or "".
func (s *Store) Fingerprint(ctx context.Context, key string) (string, error) {
	var fp string
	err := s.db.QueryRowContext(ctx, `SELECT fingerprint FROM sessions WHERE key=?`, key).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return fp, err
}

// PutSession archives a session. A changed session (new fingerprint) goes
// back to state 'new' so it is processed again; its effort links stay.
func (s *Store) PutSession(ctx context.Context, ss *session.Session, fingerprint string) error {
	body, err := encode(ss)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO sessions (key, source, machine, dir, start, end, fingerprint, body)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			machine=excluded.machine, dir=excluded.dir, start=excluded.start,
			end=excluded.end, fingerprint=excluded.fingerprint, body=excluded.body,
			state='new'`,
		ss.Key(), ss.Source, ss.Machine, ss.Dir, ss.Start.Unix(), ss.End.Unix(), fingerprint, body)
	return err
}

// SessionRow is a session's bookkeeping without its body.
type SessionRow struct {
	Key, Source, Machine, Dir, Class, Repo, State string
	Start, End                                    time.Time
}

// SettledSessions returns unprocessed sessions that ended before cutoff,
// newest first: recent work matters most, the backlog follows.
func (s *Store) SettledSessions(ctx context.Context, cutoff time.Time, limit int) ([]SessionRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT key, source, machine, dir, class, repo, state, start, end
		FROM sessions WHERE state='new' AND end < ? ORDER BY end DESC LIMIT ?`, cutoff.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRow
	for rows.Next() {
		var r SessionRow
		var start, end int64
		if err := rows.Scan(&r.Key, &r.Source, &r.Machine, &r.Dir, &r.Class, &r.Repo, &r.State, &start, &end); err != nil {
			return nil, err
		}
		r.Start, r.End = time.Unix(start, 0), time.Unix(end, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Session(ctx context.Context, key string) (*session.Session, error) {
	var body []byte
	if err := s.db.QueryRowContext(ctx, `SELECT body FROM sessions WHERE key=?`, key).Scan(&body); err != nil {
		return nil, err
	}
	return decode(body)
}

func (s *Store) SetSessionClass(ctx context.Context, key, class, repo string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET class=?, repo=? WHERE key=?`, class, repo, key)
	return err
}

func (s *Store) SetSessionState(ctx context.Context, key, state string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET state=? WHERE key=?`, state, key)
	return err
}

// SessionsInRange returns sessions of a source on a machine overlapping a
// time range; used to attach shell and git activity to efforts.
func (s *Store) SessionKeysForEffort(ctx context.Context, slug string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT es.session FROM effort_sessions es JOIN sessions s ON s.key = es.session
		WHERE es.effort=? ORDER BY s.start`, slug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func encode(ss *session.Session) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(ss); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decode(body []byte) (*session.Session, error) {
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	var ss session.Session
	return &ss, json.Unmarshal(b, &ss)
}

// --- key/value -----------------------------------------------------------

func (s *Store) Get(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) Set(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
