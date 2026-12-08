// Package source holds the adapters that read each assistant's session store
// and convert sessions to the common format.
package source

import (
	"context"

	"github.com/mirza-src/chronicle/internal/session"
)

// Sink receives sessions from an adapter. Known returns the fingerprint
// stored for a key ("" if new) so adapters can skip unchanged sessions
// before parsing them.
type Sink interface {
	Known(ctx context.Context, key string) (string, error)
	Put(ctx context.Context, s *session.Session, fingerprint string) error
}

// Source reads one kind of session store under a home directory.
type Source interface {
	Name() string
	Scan(ctx context.Context, home, machine string, sink Sink) error
}

// All returns every adapter. The inbox is separate (it is not per home).
func All() []Source {
	return []Source{ClaudeCode{}, Agy{}, OpenCode{}, Zed{}, Zsh{}}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
