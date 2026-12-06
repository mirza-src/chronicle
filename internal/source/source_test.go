package source

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mirza-src/chronicle/internal/session"
)

func TestParseClaude(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	lines := `{"type":"user","timestamp":"2026-12-01T10:00:00Z","cwd":"/home/me/proj","message":{"role":"user","content":"make it work"}}
{"type":"assistant","timestamp":"2026-12-01T10:00:05Z","cwd":"/home/me/proj","message":{"id":"m1","model":"claude-x","role":"assistant","content":[{"type":"text","text":"Running it."}]}}
{"type":"assistant","timestamp":"2026-12-01T10:00:06Z","message":{"id":"m1","model":"claude-x","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make"}}]}}
{"type":"user","timestamp":"2026-12-01T10:00:09Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"error: boom","is_error":true}]}}
{"type":"user","isMeta":true,"timestamp":"2026-12-01T10:00:10Z","message":{"role":"user","content":"injected"}}
{"type":"ai-title","aiTitle":"Make it work"}
not json
`
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := parseClaude(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Dir != "/home/me/proj" || s.Title != "Make it work" || s.Model != "claude-x" {
		t.Fatalf("metadata: %+v", s)
	}
	if len(s.Messages) != 3 {
		t.Fatalf("want 3 messages (user, merged assistant, tool result), got %d: %+v", len(s.Messages), s.Messages)
	}
	a := s.Messages[1]
	if a.Role != session.RoleAssistant || a.Text != "Running it." || len(a.ToolCalls) != 1 || a.ToolCalls[0].Name != "Bash" {
		t.Errorf("assistant message not merged: %+v", a)
	}
	if r := s.Messages[2]; r.Role != session.RoleTool || !r.IsError || r.Text != "error: boom" {
		t.Errorf("tool result: %+v", r)
	}
	if s.End.Sub(s.Start).Seconds() != 10 {
		t.Errorf("start/end: %v %v", s.Start, s.End)
	}
}

func TestClaudeIDs(t *testing.T) {
	root := "/r"
	if id, p := claudeIDs(root, "/r/-home-me/abc.jsonl"); id != "abc" || p != "" {
		t.Errorf("got %q %q", id, p)
	}
	if id, p := claudeIDs(root, "/r/-home-me/abc/subagents/agent-x.jsonl"); id != "abc/agent-x" || p != "abc" {
		t.Errorf("got %q %q", id, p)
	}
}
