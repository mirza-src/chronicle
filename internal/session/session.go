// Package session defines the common format every source is converted to
// before it is archived.
package session

import "time"

// Role of a message author.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool" // a tool call's result
	RoleSystem    Role = "system"
)

// Session is one conversation with an AI assistant, or for the shell and git
// sources one machine-day of activity in one directory.
type Session struct {
	// Source names the adapter, e.g. "claude-code", "opencode", "zed".
	Source string `json:"source"`
	// ID is unique within Source.
	ID      string `json:"id"`
	Machine string `json:"machine"`
	// Dir is the working directory the session ran in, as an absolute path
	// on Machine.
	Dir   string `json:"dir"`
	Title string `json:"title,omitempty"`
	Model string `json:"model,omitempty"`

	Start time.Time `json:"start"`
	End   time.Time `json:"end"`

	Messages []Message `json:"messages"`

	// ParentID links a subagent's session to the one that spawned it.
	ParentID string `json:"parentId,omitempty"`
}

// Message is one turn, or part of a turn, in a session.
type Message struct {
	Role Role      `json:"role"`
	Time time.Time `json:"time,omitzero"`
	Text string    `json:"text,omitempty"`
	// ToolCalls made in this message (assistant only).
	ToolCalls []ToolCall `json:"toolCalls,omitempty"`
	// ToolCallID is set on RoleTool messages: the call this is the result of.
	ToolCallID string `json:"toolCallId,omitempty"`
	IsError    bool   `json:"isError,omitempty"`
}

// ToolCall is a tool invocation by the assistant.
type ToolCall struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Input string `json:"input,omitempty"` // JSON or plain text
}

// Key is the archive key of a session.
func (s *Session) Key() string { return s.Source + "/" + s.ID }

// Empty reports whether the session holds nothing worth processing.
func (s *Session) Empty() bool {
	for _, m := range s.Messages {
		if m.Role == RoleUser && m.Text != "" {
			return false
		}
	}
	return true
}
