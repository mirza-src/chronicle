package collector

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mirza-src/chronicle/internal/ghub"
	"github.com/mirza-src/chronicle/internal/gitx"
)

// gh returns the GitHub API client.
func (c *Collector) gh() (*ghub.Client, error) {
	if c.ghc != nil {
		return c.ghc, nil
	}
	g, err := ghub.New()
	if err != nil {
		return nil, err
	}
	c.ghc = g
	return g, nil
}

// blogGitHub returns the blog repository's owner and name.
func (c *Collector) blogGitHub() (owner, name string, err error) {
	repo := c.Cfg.BlogGitHub
	if repo == "" {
		repo = gitx.GitHubRepo(gitx.RemoteURL(c.Cfg.BlogRepo))
	}
	o, n, ok := strings.Cut(repo, "/")
	if !ok || o == "" || n == "" {
		return "", "", fmt.Errorf("blog repository on GitHub unknown: set blogGitHub")
	}
	return o, n, nil
}

func (c *Collector) blogURL() (string, error) {
	o, n, err := c.blogGitHub()
	if err != nil {
		return "", err
	}
	return "https://github.com/" + o + "/" + n + ".git", nil
}

// draftCopy returns the working copy for a draft, creating it on the blog
// branch (as branch chronicle/<slug>) if it doesn't exist yet.
func (c *Collector) draftCopy(slug string) (*gitx.Copy, error) {
	g, err := c.gh()
	if err != nil {
		return nil, err
	}
	dir := c.worktree(slug)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return gitx.Open(dir, gitx.TokenAuth(g.Token))
	}
	return c.freshCopy(slug)
}

// freshCopy (re)creates a draft's working copy at the tip of the blog
// branch.
func (c *Collector) freshCopy(slug string) (*gitx.Copy, error) {
	g, err := c.gh()
	if err != nil {
		return nil, err
	}
	url, err := c.blogURL()
	if err != nil {
		return nil, err
	}
	return gitx.Prepare(c.worktree(slug), url, c.Cfg.BlogBranch, branchFor(slug), gitx.TokenAuth(g.Token))
}

func (c *Collector) removeWorktree(_ context.Context, slug string) {
	_ = os.RemoveAll(c.worktree(slug))
}

// changedFiles lists the files changed in a working copy.
func changedFiles(wt string) []string {
	cp, err := gitx.Open(wt, nil)
	if err != nil {
		return nil
	}
	files, _ := cp.Changed()
	return files
}

// newPost finds a Markdown file under content/ that the checked-out commit
// doesn't have yet.
func newPost(wt string) string {
	cp, err := gitx.Open(wt, nil)
	if err != nil {
		return ""
	}
	head, err := cp.Head()
	if err != nil {
		return ""
	}
	files, _ := cp.Changed()
	for _, f := range files {
		if strings.HasPrefix(f, "content/") && strings.HasSuffix(f, ".md") {
			if _, ok, _ := cp.FileAt(head, f); !ok {
				return f
			}
		}
	}
	return ""
}

// runTool runs an external program chronicle can't replace with a library:
// the coding agent (agy or claude) and Node (npm/npx) for Quartz previews.
func runTool(ctx context.Context, dir string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// BlogGitHub returns the blog repository as "owner/name".
func (c *Collector) BlogGitHub() string {
	o, n, err := c.blogGitHub()
	if err != nil {
		return "<owner>/<repo>"
	}
	return o + "/" + n
}
