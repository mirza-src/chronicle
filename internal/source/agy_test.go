package source

import (
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mirza-src/chronicle/internal/session"
)

func pbAppendTag(b []byte, num, typ int) []byte {
	return binary.AppendUvarint(b, uint64(num<<3|typ))
}

func pbAppendVarint(b []byte, num int, v uint64) []byte {
	b = pbAppendTag(b, num, pbVarint)
	return binary.AppendUvarint(b, v)
}

func pbAppendBytes(b []byte, num int, v []byte) []byte {
	b = pbAppendTag(b, num, pbBytes)
	b = binary.AppendUvarint(b, uint64(len(v)))
	return append(b, v...)
}

func pbAppendString(b []byte, num int, s string) []byte {
	return pbAppendBytes(b, num, []byte(s))
}

func TestParseAgyDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conv-1.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE trajectory_metadata_blob (id TEXT PRIMARY KEY, data BLOB);
		CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, step_payload BLOB);
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Workspace URI in field 7 of trajectory_metadata_blob.
	metaBlob := pbAppendString(nil, 7, "file:///home/me/proj")
	if _, err := db.Exec(`INSERT INTO trajectory_metadata_blob VALUES ('main', ?)`, metaBlob); err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Second)
	t3 := t1.Add(8 * time.Second)

	mkMeta := func(ts time.Time, callID string) []byte {
		tsPB := pbAppendVarint(nil, 1, uint64(ts.Unix()))
		m := pbAppendBytes(nil, 1, tsPB)
		if callID != "" {
			tc := pbAppendString(nil, 1, callID)
			m = pbAppendBytes(m, 4, tc)
		}
		return m
	}

	// User step (14)
	userMsg := pbAppendString(nil, 2, "<USER_REQUEST>\nfix the build\n</USER_REQUEST>")
	userPayload := pbAppendBytes(pbAppendBytes(nil, 5, mkMeta(t1, "")), 19, userMsg)

	// Planner step (15) with text + tool call
	tcPB := pbAppendString(pbAppendString(pbAppendString(nil, 1, "call-1"), 2, "run_command"), 3, `{"CommandLine":"make"}`)
	plannerMsg := pbAppendBytes(pbAppendString(nil, 8, "Running make."), 7, tcPB)
	plannerPayload := pbAppendBytes(pbAppendBytes(nil, 5, mkMeta(t2, "")), 20, plannerMsg)

	// Tool execution step (132)
	toolOut := pbAppendString(nil, 1, "Created At: 2026-12-08\nCompleted At: 2026-12-08\nall good")
	execMsg := pbAppendBytes(nil, 2, toolOut)
	toolPayload := pbAppendBytes(pbAppendBytes(nil, 5, mkMeta(t3, "call-1")), 140, execMsg)

	for i, row := range []struct {
		typ int
		b   []byte
	}{
		{agyStepUserInput, userPayload},
		{agyStepPlannerResponse, plannerPayload},
		{agyStepToolExecution, toolPayload},
	} {
		if _, err := db.Exec(`INSERT INTO steps VALUES (?, ?, ?)`, i, row.typ, row.b); err != nil {
			t.Fatal(err)
		}
	}

	s, err := parseAgyDB(context.Background(), dbPath, "conv-1", agySummary{title: "Fix build"}, t1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Dir != "/home/me/proj" || s.Title != "Fix build" {
		t.Fatalf("metadata = %+v", s)
	}
	if len(s.Messages) != 3 {
		t.Fatalf("want 3 messages, got %d: %+v", len(s.Messages), s.Messages)
	}
	if s.Messages[0].Role != session.RoleUser || s.Messages[0].Text != "fix the build" {
		t.Errorf("user msg = %+v", s.Messages[0])
	}
	if s.Messages[1].Role != session.RoleAssistant || s.Messages[1].Text != "Running make." || len(s.Messages[1].ToolCalls) != 1 || s.Messages[1].ToolCalls[0].Name != "run_command" {
		t.Errorf("assistant msg = %+v", s.Messages[1])
	}
	if s.Messages[2].Role != session.RoleTool || s.Messages[2].ToolCallID != "call-1" || s.Messages[2].Text != "all good" {
		t.Errorf("tool msg = %+v", s.Messages[2])
	}
	if !s.Start.Equal(t1) || !s.End.Equal(t3) {
		t.Errorf("start/end = %v / %v", s.Start, s.End)
	}
}

func TestAgyScanSkipsSyncConflicts(t *testing.T) {
	home := t.TempDir()
	convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "abc.sync-conflict-123.db"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got int
	sink := &testSink{put: func(*session.Session) { got++ }}
	if err := (Agy{}).Scan(context.Background(), home, "legion", sink); err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("expected 0 sessions, got %d", got)
	}
}

type testSink struct {
	put func(*session.Session)
}

func (*testSink) Known(context.Context, string) (string, error) { return "", nil }
func (t *testSink) Put(_ context.Context, s *session.Session, _ string) error {
	if t.put != nil {
		t.put(s)
	}
	return nil
}
