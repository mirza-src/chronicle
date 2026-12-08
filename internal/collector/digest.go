package collector

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/session"
)

// Digest renders a session as compact text for a model: the user's words in
// full, the assistant's prose, tool calls with their inputs shortened, and
// tool results cut to their first lines (errors get more room). It is cut to
// max characters, keeping the start and the end.
func Digest(s *session.Session, max int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Session %s (%s) in %s, %s to %s\n", s.Key(), s.Title, s.Dir,
		s.Start.Local().Format("2006-01-02 15:04"), s.End.Local().Format("15:04"))
	for _, m := range s.Messages {
		switch m.Role {
		case session.RoleUser:
			fmt.Fprintf(&b, "\n[USER] %s\n", m.Text)
		case session.RoleAssistant:
			if t := strings.TrimSpace(m.Text); t != "" {
				fmt.Fprintf(&b, "\n[ASSISTANT] %s\n", t)
			}
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "[TOOL %s] %s\n", tc.Name, shorten(toolInput(tc), 400))
			}
		case session.RoleTool:
			n := 300
			label := "[RESULT]"
			if m.IsError {
				n, label = 800, "[ERROR]"
			}
			if t := strings.TrimSpace(m.Text); t != "" {
				fmt.Fprintf(&b, "%s %s\n", label, shorten(t, n))
			}
		}
	}
	return clip(b.String(), max)
}

// toolInput shows the most telling field of common tools' JSON input.
func toolInput(tc session.ToolCall) string {
	in := tc.Input
	for _, field := range []string{`"command":`, `"CommandLine":`, `"file_path":`, `"Path":`, `"pattern":`, `"path":`, `"url":`, `"query":`} {
		if i := strings.Index(in, field); i >= 0 {
			return in[i:]
		}
	}
	return in
}

func shorten(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + fmt.Sprintf(" …(%d more chars)", len(s)-n)
}

func clip(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	head := max * 2 / 3
	tail := max - head
	return s[:head] + "\n\n…(middle of the session omitted)…\n\n" + s[len(s)-tail:]
}

// shellDuring returns shell commands typed on the session's machine while it
// ran (with a little slack), from the archived zsh days.
func (c *Collector) shellDuring(ctx context.Context, s *session.Session) string {
	from, to := s.Start.Add(-10*time.Minute), s.End.Add(10*time.Minute)
	var lines []string
	for d := from; !d.After(to.Add(24 * time.Hour)); d = d.Add(24 * time.Hour) {
		day, err := c.Store.Session(ctx, "zsh/"+s.Machine+"/"+d.Format("2006-01-02"))
		if err != nil {
			continue
		}
		for _, m := range day.Messages {
			if !m.Time.Before(from) && !m.Time.After(to) {
				lines = append(lines, m.Time.Local().Format("15:04 ")+m.Text)
			}
		}
		if d.Format("2006-01-02") == to.Format("2006-01-02") {
			break
		}
	}
	return strings.Join(lines, "\n")
}
