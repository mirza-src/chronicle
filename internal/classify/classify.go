// Package classify decides how much of a session may be used: in full, only
// as abstract findings, or not at all. It goes by the repository the
// session ran in.
package classify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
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
	Cache       Cache
	OwnAccounts []string
	// Lookup asks GitHub for a repository's visibility ("public",
	// "private" or "" if unknown). Defaults to the gh CLI.
	Lookup func(ctx context.Context, repo string) string
}

const cacheFor = 7 * 24 * time.Hour

func (c *Classifier) Classify(ctx context.Context, dir string) Result {
	if dir == "" {
		return Result{Full, "", "no directory (inbox)"}
	}
	if _, err := os.Stat(dir); err != nil {
		return Result{Unknown, "", "directory does not exist on this machine"}
	}
	root := repoRoot(dir)
	if root == "" {
		return Result{Full, "", "not in a repository"}
	}
	remote := remoteURL(ctx, root)
	if remote == "" {
		return Result{Full, "", "local repository without a remote"}
	}
	repo := githubRepo(remote)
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
	lookup := c.Lookup
	if lookup == nil {
		lookup = ghVisibility
	}
	v := lookup(ctx, repo)
	if v != "" && c.Cache != nil {
		_ = c.Cache.SetVisibility(ctx, repo, v)
	}
	return v
}

func ghVisibility(ctx context.Context, repo string) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "repos/"+repo, "--jq", ".visibility").Output()
	if err != nil {
		// 404 for a repo we can't see: treat as private (it exists for
		// someone, not publicly).
		if ee, ok := err.(*exec.ExitError); ok && strings.Contains(string(ee.Stderr), "Not Found") {
			return "private"
		}
		return ""
	}
	switch v := strings.TrimSpace(string(out)); v {
	case "public":
		return "public"
	case "private", "internal":
		return "private"
	}
	return ""
}

func repoRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if p := filepath.Dir(d); p == d {
			return ""
		}
	}
}

// remoteURL prefers "origin", else the first remote.
func remoteURL(ctx context.Context, root string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "remote").Output()
	if err != nil {
		return ""
	}
	remotes := strings.Fields(string(out))
	if len(remotes) == 0 {
		return ""
	}
	name := remotes[0]
	for _, r := range remotes {
		if r == "origin" {
			name = r
		}
	}
	u, err := exec.CommandContext(ctx, "git", "-C", root, "remote", "get-url", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(u))
}

var ghRe = regexp.MustCompile(`github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?/?$`)

func githubRepo(remote string) string {
	m := ghRe.FindStringSubmatch(remote)
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}
