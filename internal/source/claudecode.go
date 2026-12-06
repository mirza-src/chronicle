package source

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/session"
)

// ClaudeCode reads ~/.claude/projects/<dir>/<session>.jsonl and the
// subagent transcripts under <dir>/<session>/subagents/.
type ClaudeCode struct{}

func (ClaudeCode) Name() string { return "claude-code" }

func (c ClaudeCode) Scan(ctx context.Context, home, machine string, sink Sink) error {
	root := filepath.Join(home, ".claude", "projects")
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			if d.Name() == "memory" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".jsonl") || strings.Contains(d.Name(), ".sync-conflict-") {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		id, parent := claudeIDs(root, path)
		key := c.Name() + "/" + id
		fp := fmt.Sprintf("%d-%d", info.Size(), info.ModTime().UnixNano())
		if known, err := sink.Known(ctx, key); err != nil {
			return err
		} else if known == fp {
			return nil
		}
		s, err := parseClaude(path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		s.Source, s.ID, s.Machine, s.ParentID = c.Name(), id, machine, parent
		if s.End.IsZero() {
			s.End = info.ModTime()
		}
		if s.Start.IsZero() {
			s.Start = s.End
		}
		return sink.Put(ctx, s, fp)
	})
}

// claudeIDs derives the session id (and parent id for subagents) from the
// file path.
func claudeIDs(root, path string) (id, parent string) {
	rel, _ := filepath.Rel(root, path)
	parts := strings.Split(rel, string(filepath.Separator))
	name := strings.TrimSuffix(parts[len(parts)-1], ".jsonl")
	// <dir>/<parent>/subagents/agent-<id>.jsonl
	if len(parts) >= 4 && parts[len(parts)-2] == "subagents" {
		parent = parts[len(parts)-3]
		return parent + "/" + name, parent
	}
	return name, ""
}

type ccRecord struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Cwd       string          `json:"cwd"`
	IsMeta    bool            `json:"isMeta"`
	AITitle   string          `json:"aiTitle"`
	Message   json.RawMessage `json:"message"`
}

type ccMessage struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type ccBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func parseClaude(path string) (*session.Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := &session.Session{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	lastAssistantID := ""
	for sc.Scan() {
		var r ccRecord
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		ts, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		if !ts.IsZero() {
			if s.Start.IsZero() || ts.Before(s.Start) {
				s.Start = ts
			}
			if ts.After(s.End) {
				s.End = ts
			}
		}
		if s.Dir == "" && r.Cwd != "" {
			s.Dir = r.Cwd
		}
		switch r.Type {
		case "ai-title":
			if r.AITitle != "" {
				s.Title = r.AITitle
			}
		case "user":
			if r.IsMeta {
				continue
			}
			var m ccMessage
			if json.Unmarshal(r.Message, &m) != nil {
				continue
			}
			lastAssistantID = ""
			var text string
			if json.Unmarshal(m.Content, &text) == nil {
				if text = strings.TrimSpace(text); text != "" {
					s.Messages = append(s.Messages, session.Message{Role: session.RoleUser, Time: ts, Text: text})
				}
				continue
			}
			var blocks []ccBlock
			if json.Unmarshal(m.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if t := strings.TrimSpace(b.Text); t != "" {
						s.Messages = append(s.Messages, session.Message{Role: session.RoleUser, Time: ts, Text: t})
					}
				case "tool_result":
					s.Messages = append(s.Messages, session.Message{
						Role: session.RoleTool, Time: ts, ToolCallID: b.ToolUseID,
						Text: toolResultText(b.Content), IsError: b.IsError,
					})
				}
			}
		case "assistant":
			var m ccMessage
			if json.Unmarshal(r.Message, &m) != nil {
				continue
			}
			if m.Model != "" && m.Model != "<synthetic>" {
				s.Model = m.Model
			}
			var blocks []ccBlock
			if json.Unmarshal(m.Content, &blocks) != nil {
				continue
			}
			// One API message is spread over several lines sharing its id.
			if m.ID == "" || m.ID != lastAssistantID || len(s.Messages) == 0 {
				s.Messages = append(s.Messages, session.Message{Role: session.RoleAssistant, Time: ts})
				lastAssistantID = m.ID
			}
			cur := &s.Messages[len(s.Messages)-1]
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if cur.Text != "" {
						cur.Text += "\n\n"
					}
					cur.Text += b.Text
				case "tool_use":
					cur.ToolCalls = append(cur.ToolCalls, session.ToolCall{ID: b.ID, Name: b.Name, Input: string(b.Input)})
				}
			}
		}
	}
	return s, sc.Err()
}

// toolResultText flattens a tool_result's content (string or blocks).
func toolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []ccBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw)
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		} else if b.Type != "" {
			parts = append(parts, "["+b.Type+"]")
		}
	}
	return strings.Join(parts, "\n")
}
