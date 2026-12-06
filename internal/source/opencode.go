package source

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/session"
)

// OpenCode reads ~/.local/share/opencode/opencode.db (session_v2 and
// session_message). Account and credential tables are never touched.
type OpenCode struct{}

func (OpenCode) Name() string { return "opencode" }

func openReadOnly(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
}

func (o OpenCode) Scan(ctx context.Context, home, machine string, sink Sink) error {
	db, err := openReadOnly(filepath.Join(home, ".local", "share", "opencode", "opencode.db"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `
		SELECT s.id, COALESCE(s.parent_id,''), COALESCE(s.directory,''), COALESCE(s.title,''),
		       COALESCE(s.model,''), s.time_created, s.time_updated,
		       (SELECT COUNT(*) FROM session_message m WHERE m.session_id = s.id)
		FROM session_v2 s`)
	if err != nil {
		return fmt.Errorf("opencode sessions: %w", err)
	}
	type row struct {
		id, parent, dir, title, model string
		created, updated, count       int64
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.parent, &r.dir, &r.title, &r.model, &r.created, &r.updated, &r.count); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()

	for _, r := range all {
		key := o.Name() + "/" + r.id
		fp := fmt.Sprintf("%d-%d", r.updated, r.count)
		if known, err := sink.Known(ctx, key); err != nil {
			return err
		} else if known == fp {
			continue
		}
		s := &session.Session{
			Source: o.Name(), ID: r.id, Machine: machine, Dir: r.dir, Title: r.title,
			ParentID: r.parent, Start: time.UnixMilli(r.created), End: time.UnixMilli(r.updated),
		}
		var model struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(r.model), &model) == nil {
			s.Model = model.ID
		}
		if err := o.messages(ctx, db, s); err != nil {
			return err
		}
		if err := sink.Put(ctx, s, fp); err != nil {
			return err
		}
	}
	return nil
}

type ocContent struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	State struct {
		Status  string          `json:"status"`
		Input   json.RawMessage `json:"input"`
		Content json.RawMessage `json:"content"`
	} `json:"state"`
}

func (o OpenCode) messages(ctx context.Context, db *sql.DB, s *session.Session) error {
	rows, err := db.QueryContext(ctx, `SELECT type, time_created, data FROM session_message WHERE session_id=? ORDER BY seq`, s.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var typ, data string
		var created int64
		if err := rows.Scan(&typ, &created, &data); err != nil {
			return err
		}
		ts := time.UnixMilli(created)
		switch typ {
		case "user":
			var d struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(data), &d) == nil && strings.TrimSpace(d.Text) != "" {
				s.Messages = append(s.Messages, session.Message{Role: session.RoleUser, Time: ts, Text: d.Text})
			}
		case "assistant":
			var d struct {
				Model struct {
					ID string `json:"id"`
				} `json:"model"`
				Content []ocContent `json:"content"`
			}
			if json.Unmarshal([]byte(data), &d) != nil {
				continue
			}
			if d.Model.ID != "" {
				s.Model = d.Model.ID
			}
			msg := session.Message{Role: session.RoleAssistant, Time: ts}
			var results []session.Message
			for _, c := range d.Content {
				switch c.Type {
				case "text":
					if msg.Text != "" {
						msg.Text += "\n\n"
					}
					msg.Text += c.Text
				case "tool":
					msg.ToolCalls = append(msg.ToolCalls, session.ToolCall{ID: c.ID, Name: c.Name, Input: string(c.State.Input)})
					results = append(results, session.Message{
						Role: session.RoleTool, Time: ts, ToolCallID: c.ID,
						Text: flattenContent(c.State.Content), IsError: c.State.Status == "error",
					})
				}
			}
			s.Messages = append(s.Messages, msg)
			s.Messages = append(s.Messages, results...)
		}
	}
	return rows.Err()
}

// flattenContent turns a JSON string or array of {type,text} into text.
func flattenContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var items []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &items) == nil {
		var parts []string
		for _, it := range items {
			if it.Text != "" {
				parts = append(parts, it.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(raw)
}
