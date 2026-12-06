package source

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/mirza-src/chronicle/internal/session"
)

// Zed reads agent threads from ~/.local/share/zed/threads/threads.db. Each
// row holds a whole thread as zstd-compressed JSON, rewritten on change.
type Zed struct{}

func (Zed) Name() string { return "zed" }

func (z Zed) Scan(ctx context.Context, home, machine string, sink Sink) error {
	db, err := openReadOnly(filepath.Join(home, ".local", "share", "zed", "threads", "threads.db"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return err
	}
	defer dec.Close()

	rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(summary,''), updated_at, COALESCE(created_at,''),
		data_type, data, COALESCE(parent_id,''), COALESCE(folder_paths,'') FROM threads`)
	if err != nil {
		return fmt.Errorf("zed threads: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, summary, updated, created, dataType, parent, folders string
		var data []byte
		if err := rows.Scan(&id, &summary, &updated, &created, &dataType, &data, &parent, &folders); err != nil {
			return err
		}
		key := z.Name() + "/" + id
		if known, err := sink.Known(ctx, key); err != nil {
			return err
		} else if known == updated {
			continue
		}
		if dataType == "zstd" {
			if data, err = dec.DecodeAll(data, nil); err != nil {
				continue
			}
		}
		s, err := parseZed(data)
		if err != nil {
			continue
		}
		s.Source, s.ID, s.Machine, s.ParentID = z.Name(), id, machine, parent
		if s.Title == "" {
			s.Title = summary
		}
		s.End, _ = time.Parse(time.RFC3339Nano, updated)
		s.Start, _ = time.Parse(time.RFC3339Nano, created)
		if s.Start.IsZero() {
			s.Start = s.End
		}
		if s.Dir == "" {
			s.Dir = strings.TrimSpace(strings.SplitN(folders, "\n", 2)[0])
		}
		if err := sink.Put(ctx, s, updated); err != nil {
			return err
		}
	}
	return rows.Err()
}

type zedThread struct {
	Title    string            `json:"title"`
	Messages []json.RawMessage `json:"messages"`
	Model    struct {
		Model string `json:"model"`
	} `json:"model"`
	Snapshot struct {
		Worktrees []struct {
			Path string `json:"worktree_path"`
		} `json:"worktree_snapshots"`
	} `json:"initial_project_snapshot"`
}

type zedContent struct {
	Text    *string `json:"Text"`
	ToolUse *struct {
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"ToolUse"`
}

func parseZed(data []byte) (*session.Session, error) {
	var t zedThread
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	s := &session.Session{Title: t.Title, Model: t.Model.Model}
	if len(t.Snapshot.Worktrees) > 0 {
		s.Dir = t.Snapshot.Worktrees[0].Path
	}
	for _, raw := range t.Messages {
		var m struct {
			User *struct {
				Content []zedContent `json:"content"`
			} `json:"User"`
			Agent *struct {
				Content     []zedContent `json:"content"`
				ToolResults map[string]struct {
					ToolUseID string          `json:"tool_use_id"`
					IsError   bool            `json:"is_error"`
					Content   json.RawMessage `json:"content"`
					Output    json.RawMessage `json:"output"`
				} `json:"tool_results"`
			} `json:"Agent"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch {
		case m.User != nil:
			var parts []string
			for _, c := range m.User.Content {
				if c.Text != nil {
					parts = append(parts, *c.Text)
				}
			}
			if txt := strings.TrimSpace(strings.Join(parts, "\n")); txt != "" {
				s.Messages = append(s.Messages, session.Message{Role: session.RoleUser, Text: txt})
			}
		case m.Agent != nil:
			msg := session.Message{Role: session.RoleAssistant}
			for _, c := range m.Agent.Content {
				if c.Text != nil {
					if msg.Text != "" {
						msg.Text += "\n\n"
					}
					msg.Text += *c.Text
				}
				if c.ToolUse != nil {
					msg.ToolCalls = append(msg.ToolCalls, session.ToolCall{ID: c.ToolUse.ID, Name: c.ToolUse.Name, Input: string(c.ToolUse.Input)})
				}
			}
			s.Messages = append(s.Messages, msg)
			for _, tc := range msg.ToolCalls {
				if r, ok := m.Agent.ToolResults[tc.ID]; ok {
					s.Messages = append(s.Messages, session.Message{
						Role: session.RoleTool, ToolCallID: tc.ID, IsError: r.IsError, Text: zedResult(r.Content, r.Output),
					})
				}
			}
		}
	}
	return s, nil
}

func zedResult(content, output json.RawMessage) string {
	var c struct {
		Text string `json:"Text"`
	}
	if json.Unmarshal(content, &c) == nil && c.Text != "" {
		return c.Text
	}
	if t := flattenContent(content); t != "" && t != "null" {
		return t
	}
	return flattenContent(output)
}
