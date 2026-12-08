package collector

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mirza-src/chronicle/internal/config"
	"github.com/mirza-src/chronicle/internal/session"
	"github.com/mirza-src/chronicle/internal/store"
)

func setupAgentSyncDB(t *testing.T, links [][4]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE session_links (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			left_provider TEXT NOT NULL,
			left_id TEXT NOT NULL,
			right_provider TEXT NOT NULL,
			right_id TEXT NOT NULL
		)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range links {
		if _, err := db.Exec(`INSERT INTO session_links (left_provider, left_id, right_provider, right_id) VALUES (?, ?, ?, ?)`, l[0], l[1], l[2], l[3]); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func mkTestSession(src, id string, userTurns int, extraAssistantMsgs int) *session.Session {
	now := time.Now().Add(-2 * time.Hour)
	s := &session.Session{
		Source: src, ID: id, Machine: "legion", Dir: "/home/me/proj",
		Start: now, End: now.Add(time.Minute),
	}
	for i := range userTurns {
		s.Messages = append(s.Messages,
			session.Message{Role: session.RoleUser, Time: now, Text: "prompt"},
			session.Message{Role: session.RoleAssistant, Time: now, Text: "reply"},
		)
		_ = i
	}
	for range extraAssistantMsgs {
		s.Messages = append(s.Messages, session.Message{Role: session.RoleTool, Time: now, Text: "tool output"})
	}
	return s
}

func TestDedupDecision(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	asDB := setupAgentSyncDB(t, [][4]string{
		{"agy", "a1", "claude", "c1"},
		{"agy", "a1", "opencode", "o1"},
	})
	c := &Collector{
		Cfg:   &config.Config{AgentSyncDB: asDB},
		Store: st,
	}
	links := loadAgentSyncLinks(ctx, asDB)

	// Case 1: claude-code/c1 already processed with 2 user turns; agy/a1 and opencode/o1 have 2 user turns.
	sClaude := mkTestSession("claude-code", "c1", 2, 2)
	sAgy := mkTestSession("agy", "a1", 2, 0)
	sOpen := mkTestSession("opencode", "o1", 2, 0)
	for _, s := range []*session.Session{sClaude, sAgy, sOpen} {
		if err := st.PutSession(ctx, s, "fp1"); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.SetSessionState(ctx, "claude-code/c1", "processed")

	skip, prior := c.dedupDecision(ctx, links, store.SessionRow{Key: "agy/a1", Source: "agy", State: "new"}, sAgy)
	if !skip || prior != 0 {
		t.Fatalf("expected agy/a1 to be skipped when claude-code/c1 already processed 2 turns; got skip=%v prior=%d", skip, prior)
	}
	skip, _ = c.dedupDecision(ctx, links, store.SessionRow{Key: "opencode/o1", Source: "opencode", State: "new"}, sOpen)
	if !skip {
		t.Fatal("expected opencode/o1 to be skipped")
	}

	// Case 2: agy/a1 is resumed with 2 more turns (total 4), while claude-code/c1 stays at 2 (one-way sync).
	sAgyMore := mkTestSession("agy", "a1", 4, 1)
	if err := st.PutSession(ctx, sAgyMore, "fp2"); err != nil {
		t.Fatal(err)
	}
	skip, prior = c.dedupDecision(ctx, links, store.SessionRow{Key: "agy/a1", Source: "agy", State: "new"}, sAgyMore)
	if skip || prior != 2 {
		t.Fatalf("expected agy/a1 to process only turns after 2; got skip=%v prior=%d", skip, prior)
	}
	tail := sliceAfterUserMessages(sAgyMore.Messages, prior)
	if got := userMessageCount(&session.Session{Messages: tail}); got != 2 {
		t.Fatalf("expected 2 remaining user turns in tail, got %d", got)
	}

	// Case 3: draftPrompt deduplication picks agy/a1 (4 turns) over claude-code/c1 (2 turns).
	gotKeys := c.dedupSessionKeys(ctx, links, []string{"claude-code/c1", "agy/a1", "opencode/o1"})
	if len(gotKeys) != 1 || gotKeys[0] != "agy/a1" {
		t.Fatalf("dedupSessionKeys = %v, want [agy/a1]", gotKeys)
	}
}

func TestDedupPicksNativeOverSynthesizedWhenUnprocessed(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	asDB := setupAgentSyncDB(t, [][4]string{
		{"agy", "a2", "claude", "c2"},
	})
	c := &Collector{
		Cfg:   &config.Config{AgentSyncDB: asDB},
		Store: st,
	}
	links := loadAgentSyncLinks(ctx, asDB)

	// Neither processed yet; both have 3 user turns, but claude-code/c2 has tool results (native).
	sClaude := mkTestSession("claude-code", "c2", 3, 4)
	sAgy := mkTestSession("agy", "a2", 3, 0)
	_ = st.PutSession(ctx, sClaude, "fp1")
	_ = st.PutSession(ctx, sAgy, "fp1")

	if skip, _ := c.dedupDecision(ctx, links, store.SessionRow{Key: "claude-code/c2", Source: "claude-code", State: "new"}, sClaude); skip {
		t.Fatal("expected native claude-code/c2 (more messages) to win")
	}
	if skip, _ := c.dedupDecision(ctx, links, store.SessionRow{Key: "agy/a2", Source: "agy", State: "new"}, sAgy); !skip {
		t.Fatal("expected synthesized agy/a2 (fewer messages) to be skipped")
	}
}

func TestDeniedExcludesStateDir(t *testing.T) {
	c := &Collector{Cfg: &config.Config{StateDir: "/home/mirza/.local/share/chronicle"}}
	if !c.denied("/home/mirza/.local/share/chronicle/worktrees/my-post") {
		t.Fatal("expected worktree inside StateDir to be denied")
	}
	if c.denied("/home/mirza/src/personal/chronicle") {
		t.Fatal("expected chronicle source repo NOT to be denied")
	}
}
