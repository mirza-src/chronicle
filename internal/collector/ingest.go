// Package collector ties the pieces together: it archives sessions from
// every source, classifies them, assigns them to efforts, keeps effort
// notes, raises nudges and drafts posts.
package collector

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mirza-src/chronicle/internal/config"
	"github.com/mirza-src/chronicle/internal/ghub"
	"github.com/mirza-src/chronicle/internal/session"
	"github.com/mirza-src/chronicle/internal/source"
	"github.com/mirza-src/chronicle/internal/store"
)

type Collector struct {
	Cfg   *config.Config
	Store *store.Store
	Log   *slog.Logger

	ghc *ghub.Client // GitHub API client, created on first use
}

type sink struct {
	c     *Collector
	added int
}

func (s *sink) Known(ctx context.Context, key string) (string, error) {
	return s.c.Store.Fingerprint(ctx, key)
}

func (s *sink) Put(ctx context.Context, ss *session.Session, fp string) error {
	if s.c.denied(ss.Dir) {
		return nil // never read, never archived
	}
	s.added++
	return s.c.Store.PutSession(ctx, ss, fp)
}

// Ingest archives new and changed sessions from every source and home.
func (c *Collector) Ingest(ctx context.Context) (int, error) {
	sk := &sink{c: c}
	var errs []string
	for machine, home := range c.Cfg.Homes {
		for _, src := range source.All() {
			if err := src.Scan(ctx, home, machine, sk); err != nil {
				if ctx.Err() != nil {
					return sk.added, ctx.Err()
				}
				errs = append(errs, fmt.Sprintf("%s on %s: %v", src.Name(), machine, err))
			}
		}
	}
	if err := (source.Inbox{Dir: c.Cfg.Inbox}).Scan(ctx, "", c.Cfg.Machine, sk); err != nil {
		errs = append(errs, "inbox: "+err.Error())
	}
	if len(errs) > 0 {
		return sk.added, fmt.Errorf("ingest: %s", strings.Join(errs, "; "))
	}
	return sk.added, nil
}

func (c *Collector) denied(dir string) bool {
	if sd := strings.TrimSuffix(c.Cfg.StateDir, "/"); sd != "" {
		if dir == sd || strings.HasPrefix(dir, sd+"/") {
			return true // never ingest chronicle's own drafting/interview worktrees
		}
	}
	for _, p := range c.Cfg.Denylist {
		p = strings.TrimSuffix(p, "/")
		if dir == p || strings.HasPrefix(dir, p+"/") {
			return true
		}
	}
	return false
}
