package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mirza-src/chronicle/internal/scan"
	"github.com/mirza-src/chronicle/internal/store"
)

// A draft lives on its own branch in a worktree of the blog repo until it is
// scanned clean and opened as a pull request.

type job struct {
	Slug   string // effort slug, or finding-<id>
	Title  string
	Prompt string
}

func (c *Collector) worktree(slug string) string {
	return filepath.Join(c.Cfg.StateDir, "worktrees", slug)
}

func branchFor(slug string) string { return "chronicle/" + slug }

// openDrafts counts draft pull requests that are still open.
func (c *Collector) openDrafts(ctx context.Context) (int, error) {
	var n, m int
	if err := c.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM efforts WHERE status='drafted'`).Scan(&n); err != nil {
		return 0, err
	}
	if err := c.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM findings WHERE status='drafted'`).Scan(&m); err != nil {
		return 0, err
	}
	return n + m, nil
}

// AutoDraft drafts finished efforts and approved findings while fewer than
// MaxOpenDrafts pull requests are open.
func (c *Collector) AutoDraft(ctx context.Context) error {
	es, err := c.Store.Efforts(ctx, "finished")
	if err != nil {
		return err
	}
	for _, e := range es {
		if _, err := c.DraftEffort(ctx, e.Slug, false); err != nil {
			return err
		}
	}
	fs, err := c.Store.Findings(ctx, "approved")
	if err != nil {
		return err
	}
	for _, f := range fs {
		if _, err := c.DraftFinding(ctx, f.ID, false); err != nil {
			return err
		}
	}
	return nil
}

// DraftEffort writes an effort post. manual drafts ignore the cap. It
// returns the pull request URL once one is open ("" while waiting on scan
// answers or the cap).
func (c *Collector) DraftEffort(ctx context.Context, slug string, manual bool) (string, error) {
	e, err := c.Store.Effort(ctx, slug)
	if err != nil {
		return "", err
	}
	if e == nil {
		return "", fmt.Errorf("no effort %q", slug)
	}
	if e.PRURL != "" {
		return e.PRURL, nil
	}
	if !manual && !c.underCap(ctx, "finished", slug, e.Title) {
		return "", nil
	}
	notesText, err := c.notes().Read(slug)
	if err != nil {
		return "", fmt.Errorf("notes for %s: %w", slug, err)
	}
	var digests strings.Builder
	keys, err := c.Store.SessionKeysForEffort(ctx, slug)
	if err != nil {
		return "", err
	}
	budget := 150000
	for _, k := range keys {
		var class string
		_ = c.Store.DB().QueryRowContext(ctx, `SELECT class FROM sessions WHERE key=?`, k).Scan(&class)
		if class != "full" { // only full-detail sessions go to the drafter
			continue
		}
		s, err := c.Store.Session(ctx, k)
		if err != nil {
			continue
		}
		d := Digest(s, 40000)
		if digests.Len()+len(d) > budget {
			break
		}
		digests.WriteString(d + "\n\n=====\n\n")
	}
	prompt := fmt.Sprintf(effortPrompt, e.Title, e.Summary, notesText, digests.String())
	return c.runDraft(ctx, job{Slug: slug, Title: e.Title, Prompt: prompt})
}

// DraftFinding writes a short finding post.
func (c *Collector) DraftFinding(ctx context.Context, id int64, manual bool) (string, error) {
	f, err := c.Store.Finding(ctx, id)
	if err != nil {
		return "", err
	}
	if f.PRURL != "" {
		return f.PRURL, nil
	}
	slug := fmt.Sprintf("finding-%d", id)
	if !manual && !c.underCap(ctx, "cap-finding", slug, f.Title) {
		return "", nil
	}
	prompt := fmt.Sprintf(findingPrompt, f.Title, f.Body)
	return c.runDraft(ctx, job{Slug: slug, Title: f.Title, Prompt: prompt})
}

func (c *Collector) underCap(ctx context.Context, kind, subject, title string) bool {
	n, err := c.openDrafts(ctx)
	if err != nil || n < c.Cfg.MaxOpenDrafts {
		return err == nil
	}
	_, _ = c.Store.AddNudge(ctx, "cap", subject,
		fmt.Sprintf("%q is ready to draft, but %d draft PRs are already open (cap %d). Draft it anyway with `chronicle draft %s`, or merge/close some.", title, n, c.Cfg.MaxOpenDrafts, subject),
		[]string{"ok"}, nil)
	return false
}

const effortPrompt = `You are drafting a blog post for Mirza's tinkering blog (a Quartz site; posts are Markdown files under content/).

First read VOICE.md in this repository and follow it closely: it describes how Mirza writes. Then read one or two existing posts under content/ (not index.md) as examples of structure and tone.

Write ONE new effort post about this effort:

Title: %s
Goal: %s

Write it as the story of the effort in the order things happened, dead ends included, with the real commands and error messages (from the notes and sessions below) in code blocks. Do not invent events, results or opinions that are not supported by the material; where Mirza's opinion or motivation is unknown, keep it neutral and short so he can add it in editing. Never include secrets, tokens, private IP addresses or tailnet hostnames; use placeholders.

Save it as content/<Topic>/<Title>.md (pick a short Topic folder, reuse an existing one if it fits). Frontmatter:
---
title: <title>
description: <one sentence>
date: <YYYY-MM-DD of the last session>
tags: [<3-6 lowercase tags>]
---

If the homepage content/index.md has a "Recent" list, add a wiki-link to the new post at its top.

Do not commit. When done, print only the path of the new post on the last line, prefixed with "POST: ".

=== Effort notes ===
%s

=== Session digests (raw material, chronological) ===
%s`

const findingPrompt = `You are drafting a short "finding" post for Mirza's tinkering blog (a Quartz site; posts are Markdown files under content/).

First read VOICE.md in this repository and follow it, but keep this post short (300-600 words): the lesson, a minimal invented example, the fix or takeaway.

The finding comes from private work, so it must stay general: do not add any company, customer, product, project, colleague, host or repository names, only public open-source tools. Use the invented example as given or invent a similar one.

Finding: %s

%s

Save it as content/Findings/<Title>.md with frontmatter:
---
title: <title>
description: <one sentence>
date: <today, YYYY-MM-DD>
tags: [finding, <2-4 lowercase tags>]
---

Do not commit. When done, print only the path of the new post on the last line, prefixed with "POST: ".`

// runDraft prepares the worktree, runs the drafter (Claude Code, headless)
// and then tries to publish.
func (c *Collector) runDraft(ctx context.Context, j job) (string, error) {
	wt, err := c.ensureWorktree(ctx, j.Slug)
	if err != nil {
		return "", err
	}
	if path, _ := c.Store.Get(ctx, "draftpath:"+j.Slug); path == "" {
		out, err := c.claude(ctx, wt, j.Prompt)
		if err != nil {
			return "", err
		}
		path = postPath(out)
		if path == "" {
			path = newPost(ctx, wt)
		}
		if path == "" {
			return "", fmt.Errorf("drafter wrote no post for %s: %.500s", j.Slug, out)
		}
		if err := c.Store.Set(ctx, "draftpath:"+j.Slug, path); err != nil {
			return "", err
		}
		// Keep the first draft: the Voice Guide learns from how it was edited.
		if b, err := os.ReadFile(filepath.Join(wt, path)); err == nil {
			first := filepath.Join(c.Cfg.StateDir, "drafts", j.Slug+".md")
			_ = os.MkdirAll(filepath.Dir(first), 0o700)
			_ = os.WriteFile(first, b, 0o600)
		}
		if err := c.Store.Set(ctx, "drafttitle:"+j.Slug, j.Title); err != nil {
			return "", err
		}
	}
	return c.publishDraft(ctx, j.Slug)
}

func (c *Collector) ensureWorktree(ctx context.Context, slug string) (string, error) {
	wt := c.worktree(slug)
	if _, err := os.Stat(filepath.Join(wt, ".git")); err == nil {
		return wt, nil
	}
	if err := run(ctx, c.Cfg.BlogRepo, "git", "fetch", "-q", "origin", c.Cfg.BlogBranch); err != nil {
		return "", err
	}
	_ = os.MkdirAll(filepath.Dir(wt), 0o700)
	branch := branchFor(slug)
	if err := run(ctx, c.Cfg.BlogRepo, "git", "worktree", "add", "-q", "-B", branch, wt, "origin/"+c.Cfg.BlogBranch); err != nil {
		return "", err
	}
	return wt, nil
}

func (c *Collector) claude(ctx context.Context, dir, prompt string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Cfg.Claude, "-p",
		"--permission-mode", "acceptEdits",
		"--allowedTools", "Read,Write,Edit,Glob,Grep",
		"--output-format", "text")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("claude: %w: %.1000s", err, out)
	}
	return string(out), nil
}

func postPath(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if p, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "POST: "); ok {
			return strings.Trim(strings.TrimSpace(p), "`")
		}
	}
	return ""
}

// newPost finds an added Markdown file under content/ in the worktree.
func newPost(ctx context.Context, wt string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", wt, "status", "--porcelain", "--untracked-files=all", "content").Output()
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "?? ") && strings.HasSuffix(l, ".md") {
			return strings.Trim(strings.TrimPrefix(l, "?? "), `"`)
		}
	}
	return ""
}

// privateNames are owners and names of repositories classified
// findings-only; they must not appear in a public post.
func (c *Collector) privateNames(ctx context.Context) []string {
	rows, err := c.Store.DB().QueryContext(ctx, `SELECT DISTINCT repo FROM sessions WHERE class IN ('findings','unknown') AND repo != ''`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var repo string
		_ = rows.Scan(&repo)
		for _, p := range strings.Split(repo, "/") {
			if p != "" && !strings.EqualFold(p, "mirza-src") {
				set[p] = true
			}
		}
	}
	var out []string
	for n := range set {
		out = append(out, n)
	}
	return out
}

type scanPayload struct {
	Slug, Kind, Value, Placeholder string
}

// publishDraft scans the changed files; with no unresolved hits it commits,
// pushes and opens the pull request.
func (c *Collector) publishDraft(ctx context.Context, slug string) (string, error) {
	wt := c.worktree(slug)
	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	title, _ := c.Store.Get(ctx, "drafttitle:"+slug)
	pending, err := c.scanWorktree(ctx, slug, title, wt)
	if err != nil || pending > 0 {
		return "", err
	}
	// The post's own title beats the effort's working title.
	if t := frontmatterTitle(filepath.Join(wt, path)); t != "" {
		title = t
	}
	branch := branchFor(slug)
	if err := run(ctx, wt, "git", "add", "-A", "content"); err != nil {
		return "", err
	}
	if err := run(ctx, wt, "git", "diff", "--cached", "--quiet"); err != nil {
		if err := run(ctx, wt, "git", "commit", "-q", "-m", "post: "+title); err != nil {
			return "", err
		}
	}
	return c.pushAndOpen(ctx, slug, wt, branch, path, title)
}

// scanWorktree scans the changed files of a draft's worktree. Hits already
// decided are applied (redacted or replaced); undecided ones become nudges
// and are counted in pending.
func (c *Collector) scanWorktree(ctx context.Context, slug, title, wt string) (int, error) {
	files := changedFiles(ctx, wt)
	allowed, err := c.Store.ScanAllowed(ctx)
	if err != nil {
		return 0, err
	}
	// Apply decisions already made, then rescan.
	repl := map[string]string{}
	pending := 0
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(wt, f))
		if err != nil {
			continue
		}
		for _, h := range scan.Scan(string(b), c.privateNames(ctx), allowed) {
			decision, _ := c.Store.Get(ctx, "scan:"+slug+":"+h.Value)
			switch decision {
			case "redact":
				repl[h.Value] = "[redacted]"
			case "placeholder":
				repl[h.Value] = h.Placeholder()
			case "":
				pending++
				_, err := c.Store.AddNudge(ctx, "scan", slug+":"+h.Value,
					fmt.Sprintf("The draft %q (%s line %d) contains a %s: %q. What should happen to it?", title, f, h.Line, h.Kind, h.Value),
					[]string{"placeholder (" + h.Placeholder() + ")", "redact", "allow (remember)"},
					scanPayload{slug, h.Kind, h.Value, h.Placeholder()})
				if err != nil {
					return 0, err
				}
			}
		}
	}
	if pending > 0 {
		return pending, nil
	}
	if len(repl) > 0 {
		for _, f := range files {
			p := filepath.Join(wt, f)
			if b, err := os.ReadFile(p); err == nil {
				_ = os.WriteFile(p, []byte(scan.Apply(string(b), repl)), 0o644)
			}
		}
	}
	return 0, nil
}

// pushAndOpen pushes a new draft branch and opens its pull request.
func (c *Collector) pushAndOpen(ctx context.Context, slug, wt, branch, path, title string) (string, error) {
	if err := run(ctx, wt, "git", "push", "-q", "-u", "origin", branch); err != nil {
		return "", err
	}
	c.recordPush(ctx, slug, wt)
	body := fmt.Sprintf("Draft by chronicle: `%s`.\n\nPost: `%s`\n\nEdit on this branch (by hand, or `chronicle interview %s`), then merge to publish.", slug, path, slug)
	ghCmd := exec.CommandContext(ctx, "gh", "pr", "create", "--base", c.Cfg.BlogBranch, "--head", branch, "--title", title, "--body", body)
	ghCmd.Dir = wt // gh finds the repository from the working directory
	out, err := ghCmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("gh pr create: %s", ee.Stderr)
		}
		return "", err
	}
	url := strings.TrimSpace(string(out))
	if err := c.setPR(ctx, slug, url); err != nil {
		return "", err
	}
	_, _ = c.Store.AddNudge(ctx, "draft-ready", slug, fmt.Sprintf("Draft ready for review: %q %s", title, url), []string{"ok"}, nil)
	return url, nil
}

func (c *Collector) setPR(ctx context.Context, slug, url string) error {
	var id int64
	if _, err := fmt.Sscanf(slug, "finding-%d", &id); err == nil {
		return c.Store.SetFinding(ctx, id, "drafted", url)
	}
	e, err := c.Store.Effort(ctx, slug)
	if err != nil || e == nil {
		return err
	}
	e.Status, e.PRURL = "drafted", url
	e.DraftPath, _ = c.Store.Get(ctx, "draftpath:"+slug)
	return c.Store.UpdateEffort(ctx, e)
}

func changedFiles(ctx context.Context, wt string) []string {
	out, err := exec.CommandContext(ctx, "git", "-C", wt, "status", "--porcelain", "--untracked-files=all").Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, l := range strings.Split(string(out), "\n") {
		if len(l) > 3 {
			files = append(files, strings.Trim(l[3:], `"`))
		}
	}
	return files
}

func (c *Collector) applyScanAnswer(ctx context.Context, n store.Nudge) error {
	var p scanPayload
	if err := json.Unmarshal(n.Payload, &p); err != nil {
		return err
	}
	decision := "placeholder"
	switch {
	case strings.HasPrefix(n.Answer, "redact"):
		decision = "redact"
	case strings.HasPrefix(n.Answer, "allow"):
		decision = "allow"
		if err := c.Store.AllowScanValue(ctx, p.Value); err != nil {
			return err
		}
	}
	if err := c.Store.Set(ctx, "scan:"+p.Slug+":"+p.Value, decision); err != nil {
		return err
	}
	// Once every hit of this draft is decided, publish.
	open, err := c.Store.OpenNudges(ctx)
	if err != nil {
		return err
	}
	for _, o := range open {
		if o.Kind == "scan" && strings.HasPrefix(o.Subject, p.Slug+":") {
			return nil
		}
	}
	if st, _ := c.Store.Get(ctx, "refresh:"+p.Slug); st != "" {
		// A refresh waiting on these answers: apply them, then finish it.
		title, _ := c.Store.Get(ctx, "drafttitle:"+p.Slug)
		if pending, err := c.scanWorktree(ctx, p.Slug, title, c.worktree(p.Slug)); err != nil || pending > 0 {
			return err
		}
		_, err = c.finishRefresh(ctx, p.Slug)
		return err
	}
	_, err = c.publishDraft(ctx, p.Slug)
	return err
}

func run(ctx context.Context, dir string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// frontmatterTitle reads the title: field of a Markdown file's frontmatter.
func frontmatterTitle(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	s := string(b)
	if !strings.HasPrefix(s, "---\n") {
		return ""
	}
	end := strings.Index(s[4:], "\n---")
	if end < 0 {
		return ""
	}
	for _, line := range strings.Split(s[4:4+end], "\n") {
		if v, ok := strings.CutPrefix(line, "title:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
