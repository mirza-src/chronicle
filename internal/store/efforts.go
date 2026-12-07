package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

type Effort struct {
	Slug, Title, Summary, Status  string
	Created, LastActive, AskAfter time.Time
	PRURL, DraftPath              string
	Worth                         int
}

const effortCols = `slug, title, summary, status, created, last_active, ask_after, pr_url, draft_path, worth`

func scanEffort(sc interface{ Scan(...any) error }) (Effort, error) {
	var e Effort
	var c, l, a int64
	err := sc.Scan(&e.Slug, &e.Title, &e.Summary, &e.Status, &c, &l, &a, &e.PRURL, &e.DraftPath, &e.Worth)
	e.Created, e.LastActive, e.AskAfter = time.Unix(c, 0), time.Unix(l, 0), time.Unix(a, 0)
	return e, err
}

// Efforts returns efforts with one of the given statuses (all if none),
// most recently active first.
func (s *Store) Efforts(ctx context.Context, statuses ...string) ([]Effort, error) {
	q := `SELECT ` + effortCols + ` FROM efforts`
	var args []any
	if len(statuses) > 0 {
		q += ` WHERE status IN (?` + repeat(",?", len(statuses)-1) + `)`
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	q += ` ORDER BY last_active DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Effort
	for rows.Next() {
		e, err := scanEffort(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) Effort(ctx context.Context, slug string) (*Effort, error) {
	e, err := scanEffort(s.db.QueryRowContext(ctx, `SELECT `+effortCols+` FROM efforts WHERE slug=?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (s *Store) CreateEffort(ctx context.Context, slug, title, summary string, worth int, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO efforts (slug, title, summary, worth, created, last_active)
		VALUES (?, ?, ?, ?, ?, ?)`, slug, title, summary, worth, at.Unix(), at.Unix())
	return err
}

// LinkSession attaches a session to an effort and bumps its activity; a
// parked or quiet effort becomes open again.
func (s *Store) LinkSession(ctx context.Context, slug, key string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO effort_sessions(effort, session) VALUES(?,?)`, slug, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE efforts SET
		last_active = MAX(last_active, ?),
		status = CASE WHEN status IN ('parked','abandoned') THEN 'open' ELSE status END
		WHERE slug=?`, at.Unix(), slug); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpdateEffort(ctx context.Context, e *Effort) error {
	_, err := s.db.ExecContext(ctx, `UPDATE efforts SET title=?, summary=?, status=?, ask_after=?, pr_url=?, draft_path=? WHERE slug=?`,
		e.Title, e.Summary, e.Status, e.AskAfter.Unix(), e.PRURL, e.DraftPath, e.Slug)
	return err
}

// --- findings ------------------------------------------------------------

type Finding struct {
	ID                                  int64
	Worth                               int
	Session, Title, Body, Status, PRURL string
	Created                             time.Time
}

func (s *Store) AddFinding(ctx context.Context, sessionKey, title, body string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO findings(session, title, body, created) VALUES(?,?,?,?)`,
		sessionKey, title, body, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Findings(ctx context.Context, status string) ([]Finding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, session, title, body, status, pr_url, created, worth FROM findings WHERE status=? ORDER BY id`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Finding
	for rows.Next() {
		var f Finding
		var c int64
		if err := rows.Scan(&f.ID, &f.Session, &f.Title, &f.Body, &f.Status, &f.PRURL, &c, &f.Worth); err != nil {
			return nil, err
		}
		f.Created = time.Unix(c, 0)
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) Finding(ctx context.Context, id int64) (*Finding, error) {
	var f Finding
	var c int64
	err := s.db.QueryRowContext(ctx, `SELECT id, session, title, body, status, pr_url, created, worth FROM findings WHERE id=?`, id).
		Scan(&f.ID, &f.Session, &f.Title, &f.Body, &f.Status, &f.PRURL, &c, &f.Worth)
	if err != nil {
		return nil, err
	}
	f.Created = time.Unix(c, 0)
	return &f, nil
}

func (s *Store) SetFinding(ctx context.Context, id int64, status, prURL string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE findings SET status=?, pr_url=? WHERE id=?`, status, prURL, id)
	return err
}

// --- nudges --------------------------------------------------------------

type Nudge struct {
	ID       int64
	Kind     string
	Subject  string
	Question string
	Options  []string
	Payload  json.RawMessage
	Created  time.Time
	Answer   string
	Answered bool
}

// AddNudge queues a question unless the same kind+subject is already open.
// It reports whether a new nudge was created.
func (s *Store) AddNudge(ctx context.Context, kind, subject, question string, options []string, payload any) (bool, error) {
	opts, _ := json.Marshal(options)
	if payload == nil {
		payload = struct{}{}
	}
	pl, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO nudges(kind, subject, question, options, payload, created)
		VALUES(?,?,?,?,?,?)`, kind, subject, question, string(opts), string(pl), time.Now().Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) OpenNudges(ctx context.Context) ([]Nudge, error) {
	return s.nudges(ctx, `WHERE answered=0 ORDER BY id`)
}

// AnsweredNudges returns answered nudges not yet acted on (answer recorded,
// payload processed by the collector marks them done via MarkNudgeDone).
func (s *Store) AnsweredNudges(ctx context.Context) ([]Nudge, error) {
	return s.nudges(ctx, `WHERE answered=1 ORDER BY id`)
}

func (s *Store) Nudge(ctx context.Context, id int64) (*Nudge, error) {
	ns, err := s.nudges(ctx, `WHERE id=?`, id)
	if err != nil || len(ns) == 0 {
		return nil, err
	}
	return &ns[0], nil
}

func (s *Store) nudges(ctx context.Context, where string, args ...any) ([]Nudge, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, subject, question, options, payload, created, answer, answered FROM nudges `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Nudge
	for rows.Next() {
		var n Nudge
		var opts, pl string
		var c int64
		var answered int
		if err := rows.Scan(&n.ID, &n.Kind, &n.Subject, &n.Question, &opts, &pl, &c, &n.Answer, &answered); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(opts), &n.Options)
		n.Payload = json.RawMessage(pl)
		n.Created = time.Unix(c, 0)
		n.Answered = answered != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

// AnswerNudge records an answer; the collector acts on it on its next pass.
func (s *Store) AnswerNudge(ctx context.Context, id int64, answer string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE nudges SET answer=?, answered=1 WHERE id=? AND answered=0`, answer, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("no open nudge with that id")
	}
	return nil
}

// MarkNudgeDone moves an answered nudge out of the way (answered=2).
func (s *Store) MarkNudgeDone(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE nudges SET answered=2 WHERE id=?`, id)
	return err
}

// UnnotifiedCount returns open nudges no notification was sent for, and
// marks them notified.
func (s *Store) TakeUnnotified(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE nudges SET notified=1 WHERE answered=0 AND notified=0`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// --- scan allowlist / repo visibility -----------------------------------

func (s *Store) AllowScanValue(ctx context.Context, v string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO scan_allow(value) VALUES(?)`, v)
	return err
}

func (s *Store) ScanAllowed(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT value FROM scan_allow`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

func (s *Store) Visibility(ctx context.Context, repo string) (string, time.Time, error) {
	var v string
	var c int64
	err := s.db.QueryRowContext(ctx, `SELECT visibility, checked FROM repo_visibility WHERE repo=?`, repo).Scan(&v, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, nil
	}
	return v, time.Unix(c, 0), err
}

func (s *Store) SetVisibility(ctx context.Context, repo, vis string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO repo_visibility(repo, visibility, checked) VALUES(?,?,?)
		ON CONFLICT(repo) DO UPDATE SET visibility=excluded.visibility, checked=excluded.checked`, repo, vis, time.Now().Unix())
	return err
}

func repeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}

// AddFindingWorth stores a rated finding with the given status.
func (s *Store) AddFindingWorth(ctx context.Context, sessionKey, title, body string, worth int, status string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO findings(session, title, body, status, worth, created) VALUES(?,?,?,?,?,?)`,
		sessionKey, title, body, status, worth, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) SetFindingWorth(ctx context.Context, id int64, worth int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE findings SET worth=? WHERE id=?`, worth, id)
	return err
}

// FindingsByWorth lists findings with a status, best rated first.
func (s *Store) FindingsByWorth(ctx context.Context, status string) ([]Finding, error) {
	fs, err := s.Findings(ctx, status)
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].Worth > fs[j].Worth })
	return fs, err
}

// RaiseEffortWorth keeps an effort's rating at the best of its goals.
func (s *Store) RaiseEffortWorth(ctx context.Context, slug string, worth int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE efforts SET worth = MAX(worth, ?) WHERE slug=?`, worth, slug)
	return err
}
