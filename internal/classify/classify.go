// Package classify decides how much of a session may be used: in full, only
// as abstract findings, or not at all. It goes by the repository the
// session ran in.
package classify

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/gitx"
)

type Class string

const (
	// Full: may be written up in detail (effort notes, effort posts).
	Full Class = "full"
	// Findings: only abstract lessons may leave, via the local model.
	Findings Class = "findings"
	// Unknown visibility; treated as Findings and raises a nudge.
	Unknown Class = "unknown"
)

// Result of classifying a directory.
type Result struct {
	Class Class
	// Repo is "owner/name" for GitHub repositories, the remote URL for
	// others, or "" when the directory is not in a repository.
	Repo string
	// Reason is a short human explanation.
	Reason string
}

// Cache stores repository visibility lookups.
type Cache interface {
	Visibility(ctx context.Context, repo string) (string, time.Time, error)
	SetVisibility(ctx context.Context, repo, vis string) error
}

type Classifier struct {
	// Roots are searched for directories that have moved.
	Roots       Roots
	Cache       Cache
	OwnAccounts []string
	// Lookup asks GitHub for a repository's visibility ("public",
	// "private" or "" if unknown); without it visibility is unknown.
	Lookup func(ctx context.Context, repo string) string
}

const cacheFor = 7 * 24 * time.Hour

func (c *Classifier) Classify(ctx context.Context, dir string) Result {
	if dir == "" {
		return Result{Full, "", "no directory (inbox)"}
	}
	if _, err := os.Stat(dir); err != nil {
		if strings.HasPrefix(dir, os.TempDir()+"/") || strings.HasPrefix(dir, "/tmp/") {
			return Result{Full, "", "temporary directory, not in a repository"}
		}
		if moved := c.Roots.Relocate(dir); moved != "" {
			res := c.Classify(ctx, moved)
			res.Reason += " (moved to " + moved + ")"
			return res
		}
		return Result{Unknown, "", "directory does not exist on this machine"}
	}
	if !gitx.IsRepo(dir) {
		return Result{Full, "", "not in a repository"}
	}
	remote := gitx.RemoteURL(dir)
	if remote == "" {
		return Result{Full, "", "local repository without a remote"}
	}
	repo := gitx.GitHubRepo(remote)
	if repo == "" {
		return Result{Unknown, remote, "remote is not on GitHub"}
	}
	vis := c.visibility(ctx, repo)
	owner := strings.ToLower(strings.SplitN(repo, "/", 2)[0])
	switch {
	case vis == "public":
		return Result{Full, repo, "public repository"}
	case vis == "private" && c.own(owner):
		return Result{Full, repo, "own private repository"}
	case vis == "private":
		return Result{Findings, repo, "private repository of " + owner}
	default:
		return Result{Unknown, repo, "visibility could not be determined"}
	}
}

func (c *Classifier) own(owner string) bool {
	for _, a := range c.OwnAccounts {
		if strings.EqualFold(a, owner) {
			return true
		}
	}
	return false
}

func (c *Classifier) visibility(ctx context.Context, repo string) string {
	if c.Cache != nil {
		if v, at, err := c.Cache.Visibility(ctx, repo); err == nil && v != "" && time.Since(at) < cacheFor {
			return v
		}
	}
	if c.Lookup == nil {
		return ""
	}
	v := c.Lookup(ctx, repo)
	if v != "" && c.Cache != nil {
		_ = c.Cache.SetVisibility(ctx, repo, v)
	}
	return v
}
