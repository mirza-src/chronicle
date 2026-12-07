package collector

import (
	"context"
	"fmt"
	"github.com/mirza-src/chronicle/internal/notify"
	"time"
)

// Pass runs one full round: archive, process settled sessions, act on
// answers, check quiet efforts and pull requests, draft, notify.
func (c *Collector) Pass(ctx context.Context) error {
	if err := c.notes().Init(ctx); err != nil {
		return fmt.Errorf("notes repo: %w", err)
	}
	if n, err := c.Ingest(ctx); err != nil {
		c.Log.Warn("ingest", "err", err)
	} else if n > 0 {
		c.Log.Info("archived", "sessions", n)
	}
	if err := c.ApplyAnswers(ctx); err != nil {
		c.Log.Error("answers", "err", err)
	}
	if n, err := c.ProcessSettled(ctx, 20); err != nil {
		return err
	} else if n > 0 {
		c.Log.Info("processed", "sessions", n)
	}
	if err := c.ReviewFindings(ctx); err != nil {
		c.Log.Error("findings review", "err", err)
	}
	if err := c.CheckQuiet(ctx); err != nil {
		c.Log.Error("quiet efforts", "err", err)
	}
	if err := c.CheckPRs(ctx); err != nil {
		c.Log.Error("pull requests", "err", err)
	}
	if err := c.RefreshOutdated(ctx); err != nil {
		c.Log.Error("refreshing drafts", "err", err)
	}
	if err := c.WorkComments(ctx); err != nil {
		c.Log.Error("review comments", "err", err)
	}
	if err := c.Previews(ctx); err != nil {
		c.Log.Error("previews", "err", err)
	}
	if err := c.AutoDraft(ctx); err != nil {
		c.Log.Error("drafting", "err", err)
	}
	_ = c.Store.Set(ctx, "last-pass", time.Now().Format(time.RFC3339))
	c.notify(ctx)
	return nil
}

// Serve runs passes until ctx ends.
func (c *Collector) Serve(ctx context.Context) error {
	for {
		start := time.Now()
		if err := c.Pass(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			c.Log.Error("pass", "err", err)
		}
		wait := c.Cfg.Interval.Duration - time.Since(start)
		if wait < time.Minute {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

func (c *Collector) notify(ctx context.Context) {
	n, err := c.Store.TakeUnnotified(ctx)
	if err != nil || n == 0 || c.Cfg.Notify == "off" {
		return
	}
	open, _ := c.Store.OpenNudges(ctx)
	body := fmt.Sprintf("%d new, %d waiting. Answer with `chronicle nudges` or ask any agent.", n, len(open))
	_ = notify.Send("chronicle", "chronicle has questions", body)
}
