package source

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/session"
)

// Agy reads Antigravity CLI conversations from
// ~/.gemini/antigravity-cli/conversations/*.db and optional metadata from
// ~/.gemini/antigravity-cli/conversation_summaries.db.
type Agy struct{}

func (Agy) Name() string { return "agy" }

const (
	agyStepUserInput       = 14
	agyStepPlannerResponse = 15
	agyStepToolExecution   = 132
)

type agySummary struct {
	title    string
	dir      string
	parentID string
}

func (a Agy) Scan(ctx context.Context, home, machine string, sink Sink) error {
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	convDir := filepath.Join(root, "conversations")
	entries, err := os.ReadDir(convDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}

	summaries := loadAgySummaries(ctx, filepath.Join(root, "conversation_summaries.db"))

	for _, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".db") || strings.Contains(name, ".sync-conflict-") {
			continue
		}
		convID := strings.TrimSuffix(name, ".db")
		dbPath := filepath.Join(convDir, name)
		fp, modTime, err := agyFingerprint(dbPath)
		if err != nil {
			continue
		}
		key := a.Name() + "/" + convID
		if known, err := sink.Known(ctx, key); err != nil {
			return err
		} else if known == fp {
			continue
		}
		s, err := parseAgyDB(ctx, dbPath, convID, summaries[convID], modTime)
		if err != nil {
			continue
		}
		s.Source, s.Machine = a.Name(), machine
		if err := sink.Put(ctx, s, fp); err != nil {
			return err
		}
	}
	return nil
}

// agyFingerprint hashes the db file and its optional WAL file's mtime/size so
// live WAL appends invalidate the fingerprint without opening SQLite.
func agyFingerprint(dbPath string) (string, time.Time, error) {
	info, err := os.Stat(dbPath)
	if err != nil {
		return "", time.Time{}, err
	}
	mod := info.ModTime()
	fp := fmt.Sprintf("%d-%d", info.Size(), mod.UnixNano())
	if wal, err := os.Stat(dbPath + "-wal"); err == nil {
		if wal.ModTime().After(mod) {
			mod = wal.ModTime()
		}
		fp += fmt.Sprintf(":%d-%d", wal.Size(), wal.ModTime().UnixNano())
	}
	return fp, mod, nil
}

func loadAgySummaries(ctx context.Context, path string) map[string]agySummary {
	out := map[string]agySummary{}
	db, err := openReadOnly(path)
	if err != nil {
		return out
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `
		SELECT conversation_id, COALESCE(title,''), COALESCE(workspace_uris,''), COALESCE(parent_conversation_id,'')
		FROM conversation_summaries`)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var id, title, uris, parent string
		if rows.Scan(&id, &title, &uris, &parent) != nil {
			continue
		}
		out[id] = agySummary{
			title:    strings.TrimSpace(title),
			dir:      parseAgyWorkspaceURIs(uris),
			parentID: strings.TrimSpace(parent),
		}
	}
	return out
}

func parseAgyWorkspaceURIs(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var list []string
	if json.Unmarshal([]byte(raw), &list) == nil {
		for _, u := range list {
			if p := agyURIToPath(u); p != "" {
				return p
			}
		}
		return ""
	}
	return agyURIToPath(raw)
}

func agyURIToPath(uri string) string {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return ""
	}
	if strings.HasPrefix(uri, "file://") {
		if u, err := url.Parse(uri); err == nil && u.Path != "" {
			return filepath.Clean(u.Path)
		}
		return filepath.Clean(strings.TrimPrefix(uri, "file://"))
	}
	return filepath.Clean(uri)
}

func parseAgyDB(ctx context.Context, dbPath, convID string, sum agySummary, fallbackMod time.Time) (*session.Session, error) {
	db, err := openReadOnly(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	s := &session.Session{
		ID:       convID,
		Title:    sum.title,
		Dir:      sum.dir,
		ParentID: sum.parentID,
	}

	var metaBlob []byte
	if err := db.QueryRowContext(ctx, `SELECT data FROM trajectory_metadata_blob LIMIT 1`).Scan(&metaBlob); err == nil && len(metaBlob) > 0 {
		if uri := decodeAgyWorkspace(metaBlob); uri != "" {
			s.Dir = agyURIToPath(uri)
		}
	}

	rows, err := db.QueryContext(ctx, `SELECT step_type, step_payload FROM steps WHERE step_type IN (14, 15, 132) ORDER BY idx ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var stepType int
		var payload []byte
		if rows.Scan(&stepType, &payload) != nil {
			continue
		}
		switch stepType {
		case agyStepUserInput:
			ts, text := decodeAgyUserStep(payload)
			text = stripAgyUserRequest(text)
			if strings.TrimSpace(text) == "" {
				continue
			}
			recordAgyTime(s, ts)
			if s.Title == "" {
				s.Title = truncate(strings.SplitN(text, "\n", 2)[0], 100)
			}
			s.Messages = append(s.Messages, session.Message{
				Role: session.RoleUser,
				Time: ts,
				Text: text,
			})

		case agyStepPlannerResponse:
			ts, text, calls := decodeAgyPlannerStep(payload)
			if strings.TrimSpace(text) == "" && len(calls) == 0 {
				continue
			}
			recordAgyTime(s, ts)
			s.Messages = append(s.Messages, session.Message{
				Role:      session.RoleAssistant,
				Time:      ts,
				Text:      text,
				ToolCalls: calls,
			})

		case agyStepToolExecution:
			ts, callID, out := decodeAgyToolResultStep(payload)
			if strings.TrimSpace(out) == "" {
				continue
			}
			recordAgyTime(s, ts)
			s.Messages = append(s.Messages, session.Message{
				Role:       session.RoleTool,
				Time:       ts,
				ToolCallID: callID,
				Text:       out,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if s.Start.IsZero() {
		s.Start = fallbackMod
	}
	if s.End.IsZero() {
		s.End = fallbackMod
	}
	return s, nil
}

func recordAgyTime(s *session.Session, ts time.Time) {
	if ts.IsZero() {
		return
	}
	if s.Start.IsZero() || ts.Before(s.Start) {
		s.Start = ts
	}
	if ts.After(s.End) {
		s.End = ts
	}
}

// --- minimal protobuf wire decoder (no external dependency) ---------------

const (
	pbVarint  = 0
	pbFixed64 = 1
	pbBytes   = 2
	pbFixed32 = 5
)

func pbConsumeTag(b []byte) (num int, typ int, n int) {
	v, m := binary.Uvarint(b)
	if m <= 0 {
		return 0, 0, -1
	}
	return int(v >> 3), int(v & 7), m
}

func pbConsumeBytes(b []byte) ([]byte, int) {
	v, m := binary.Uvarint(b)
	if m <= 0 || v > uint64(len(b)-m) {
		return nil, -1
	}
	end := m + int(v)
	return b[m:end], end
}

func pbSkipField(typ int, b []byte) int {
	switch typ {
	case pbVarint:
		_, m := binary.Uvarint(b)
		if m <= 0 {
			return -1
		}
		return m
	case pbFixed64:
		if len(b) < 8 {
			return -1
		}
		return 8
	case pbBytes:
		_, m := pbConsumeBytes(b)
		return m
	case pbFixed32:
		if len(b) < 4 {
			return -1
		}
		return 4
	default:
		return -1
	}
}

func pbBytesField(b []byte, target int) []byte {
	for len(b) > 0 {
		num, typ, n := pbConsumeTag(b)
		if n < 0 {
			return nil
		}
		b = b[n:]
		if typ == pbBytes {
			v, m := pbConsumeBytes(b)
			if m < 0 {
				return nil
			}
			b = b[m:]
			if num == target {
				return v
			}
		} else {
			m := pbSkipField(typ, b)
			if m < 0 {
				return nil
			}
			b = b[m:]
		}
	}
	return nil
}

func pbStringField(b []byte, target int) string {
	return string(pbBytesField(b, target))
}

func pbTimestamp(b []byte) time.Time {
	var sec, nsec int64
	for len(b) > 0 {
		num, typ, n := pbConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if typ == pbVarint {
			v, m := binary.Uvarint(b)
			if m <= 0 {
				return time.Time{}
			}
			b = b[m:]
			switch num {
			case 1:
				sec = int64(v)
			case 2:
				nsec = int64(v)
			}
		} else {
			m := pbSkipField(typ, b)
			if m < 0 {
				return time.Time{}
			}
			b = b[m:]
		}
	}
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, nsec).UTC()
}

func decodeAgyWorkspace(b []byte) string {
	var ws string
	for len(b) > 0 {
		num, typ, n := pbConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if typ == pbBytes {
			v, m := pbConsumeBytes(b)
			if m < 0 {
				break
			}
			b = b[m:]
			if num == 7 {
				ws = string(v)
			} else if num == 1 && ws == "" {
				ws = pbStringField(v, 1)
			}
		} else {
			m := pbSkipField(typ, b)
			if m < 0 {
				break
			}
			b = b[m:]
		}
	}
	return ws
}

func decodeAgyUserStep(payload []byte) (time.Time, string) {
	meta := pbBytesField(payload, 5)
	ts := pbTimestamp(pbBytesField(meta, 1))
	user := pbBytesField(payload, 19)

	var f2 string
	var items []string
	for len(user) > 0 {
		num, typ, n := pbConsumeTag(user)
		if n < 0 {
			break
		}
		user = user[n:]
		if typ == pbBytes {
			v, m := pbConsumeBytes(user)
			if m < 0 {
				break
			}
			user = user[m:]
			switch num {
			case 2:
				f2 = string(v)
			case 3:
				if s := pbStringField(v, 1); s != "" {
					items = append(items, s)
				}
			}
		} else {
			m := pbSkipField(typ, user)
			if m < 0 {
				break
			}
			user = user[m:]
		}
	}
	if strings.TrimSpace(f2) != "" {
		return ts, f2
	}
	return ts, strings.Join(items, "\n")
}

func decodeAgyPlannerStep(payload []byte) (time.Time, string, []session.ToolCall) {
	meta := pbBytesField(payload, 5)
	ts := pbTimestamp(pbBytesField(meta, 1))
	planner := pbBytesField(payload, 20)

	var f1, f8 string
	var calls []session.ToolCall
	for len(planner) > 0 {
		num, typ, n := pbConsumeTag(planner)
		if n < 0 {
			break
		}
		planner = planner[n:]
		if typ == pbBytes {
			v, m := pbConsumeBytes(planner)
			if m < 0 {
				break
			}
			planner = planner[m:]
			switch num {
			case 1:
				f1 = string(v)
			case 7:
				if tc, ok := decodeAgyToolCall(v); ok {
					calls = append(calls, tc)
				}
			case 8:
				f8 = string(v)
			}
		} else {
			m := pbSkipField(typ, planner)
			if m < 0 {
				break
			}
			planner = planner[m:]
		}
	}
	text := f1
	if strings.TrimSpace(f8) != "" {
		text = f8
	}
	return ts, text, calls
}

func decodeAgyToolCall(b []byte) (session.ToolCall, bool) {
	var tc session.ToolCall
	for len(b) > 0 {
		num, typ, n := pbConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if typ == pbBytes {
			v, m := pbConsumeBytes(b)
			if m < 0 {
				break
			}
			b = b[m:]
			switch num {
			case 1:
				tc.ID = string(v)
			case 2:
				tc.Name = string(v)
			case 3:
				tc.Input = string(v)
			}
		} else {
			m := pbSkipField(typ, b)
			if m < 0 {
				break
			}
			b = b[m:]
		}
	}
	if tc.Name == "" {
		return session.ToolCall{}, false
	}
	return tc, true
}

func decodeAgyToolResultStep(payload []byte) (time.Time, string, string) {
	meta := pbBytesField(payload, 5)
	ts := pbTimestamp(pbBytesField(meta, 1))
	callID := pbStringField(pbBytesField(meta, 4), 1)
	execBytes := pbBytesField(payload, 140)
	out := cleanAgyToolOutput(pbStringField(pbBytesField(execBytes, 2), 1))
	return ts, callID, out
}

func stripAgyUserRequest(s string) string {
	const startTag = "<USER_REQUEST>"
	const endTag = "</USER_REQUEST>"
	if i := strings.Index(s, startTag); i >= 0 {
		if j := strings.Index(s[i+len(startTag):], endTag); j >= 0 {
			return strings.TrimSpace(s[i+len(startTag) : i+len(startTag)+j])
		}
	}
	return strings.TrimSpace(s)
}

func cleanAgyToolOutput(s string) string {
	s = strings.TrimSpace(s)
	for {
		if strings.HasPrefix(s, "Created At: ") || strings.HasPrefix(s, "Completed At: ") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = strings.TrimSpace(s[idx+1:])
				continue
			}
		}
		break
	}
	return s
}
