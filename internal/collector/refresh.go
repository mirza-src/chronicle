package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// DraftSpec is the version of the drafting rules (prompts, title handling,
// target branch). Bump it when they change: open draft PRs written under an
// older version are refreshed to the new rules.
const DraftSpec = 2

// A refresh rebuilds an open draft PR on the current blog branch and, when
// nobody has edited it yet, revises the post to the current rules.

type openPR struct {
	slug, url string
}

func (c *Collector) openDraftPRs(ctx context.Context) ([]openPR, error) {
	var prs []openPR
	es, err := c.Store.Efforts(ctx, "drafted")
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		prs = append(prs, openPR{e.Slug, e.PRURL})
	}
	fs, err := c.Store.Findings(ctx, "drafted")
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		prs = append(prs, openPR{fmt.Sprintf("finding-%d", f.ID), f.PRURL})
	}
	return prs, nil
}

// RefreshOutdated refreshes open draft PRs written under older rules or
// aimed at another branch.
func (c *Collector) RefreshOutdated(ctx context.Context) error {
	prs, err := c.openDraftPRs(ctx)
	if err != nil {
		return err
	}
	for _, p := range prs {
		info, err := c.prInfo(ctx, p.url)
		if err != nil || info.State != "OPEN" {
			continue
		}
		if c.specOf(ctx, p.slug) >= DraftSpec && info.BaseRefName == c.Cfg.BlogBranch {
			continue
		}
		if _, err := c.Refresh(ctx, p.slug); err != nil {
			c.Log.Error("refreshing draft", "slug", p.slug, "err", err)
		}
	}
	return nil
}

// RefreshAll refreshes every open draft PR, whatever its rules version.
func (c *Collector) RefreshAll(ctx context.Context) ([]string, error) {
	prs, err := c.openDraftPRs(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range prs {
		msg, err := c.Refresh(ctx, p.slug)
		if err != nil {
			msg = "error: " + err.Error()
		}
		out = append(out, p.slug+": "+msg)
	}
	return out, nil
}

type prInfo struct {
	State       string `json:"state"`
	BaseRefName string `json:"baseRefName"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
}

func (c *Collector) prInfo(ctx context.Context, url string) (*prInfo, error) {
	out, err := exec.CommandContext(ctx, "gh", "pr", "view", url, "--json", "state,baseRefName,headRefName,headRefOid").Output()
	if err != nil {
		return nil, err
	}
	var p prInfo
	return &p, json.Unmarshal(out, &p)
}

func (c *Collector) specOf(ctx context.Context, slug string) int {
	v, _ := c.Store.Get(ctx, "spec:"+slug)
	n, err := strconv.Atoi(v)
	if err != nil {
		return 1 // drafted before versions were recorded
	}
	return n
}

// recordPush remembers what chronicle last pushed, so later commits on the
// branch can be recognised as Mirza's edits, and under which rules.
func (c *Collector) recordPush(ctx context.Context, slug, wt string) {
	if out, err := exec.CommandContext(ctx, "git", "-C", wt, "rev-parse", "HEAD").Output(); err == nil {
		_ = c.Store.Set(ctx, "pushed:"+slug, strings.TrimSpace(string(out)))
	}
	_ = c.Store.Set(ctx, "spec:"+slug, strconv.Itoa(DraftSpec))
}

// edited reports whether the PR branch has commits chronicle did not push:
// anything after its recorded push, or for older drafts any commit whose
// message is not chronicle's own "post: <title>".
func (c *Collector) edited(ctx context.Context, wt, base, head, slug string) bool {
	if pushed, _ := c.Store.Get(ctx, "pushed:"+slug); pushed != "" {
		return pushed != head
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wt, "log", "--format=%s", base+".."+head, "--", "content").Output()
	if err != nil {
		return true
	}
	for _, s := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if s != "" && !strings.HasPrefix(s, "post: ") {
			return true
		}
	}
	return false
}

const revisePrompt = `This is an existing draft post on Mirza's tinkering blog: %s

Revise it in place to follow the current drafting rules:
- Follow VOICE.md in this repository closely.
- The frontmatter title must be a real, readable post title (words with spaces, like a headline), never a slug. Frontmatter: title, description, date, tags.
- Keep every fact, command, error and link from the draft; do not invent events or opinions. Restructure and reword freely otherwise.
- If content/index.md links to the post, keep that link pointing at the post (update it if you rename the file; prefer keeping the file name).

Effort notes, for checking facts:
%s

Do not commit. When done, print only the post's path on the last line, prefixed with "POST: ".`

// Refresh rebuilds a draft PR on the current blog branch: it carries the
// PR's content changes over to a fresh branch, revises the post to the
// current rules unless Mirza has edited it, force-pushes, and points the PR
// at the blog branch with the post's title.
func (c *Collector) Refresh(ctx context.Context, slug string) (string, error) {
	url := c.prURL(ctx, slug)
	if url == "" {
		return "", fmt.Errorf("no open draft PR for %q", slug)
	}
	info, err := c.prInfo(ctx, url)
	if err != nil {
		return "", err
	}
	if info.State != "OPEN" {
		return "", fmt.Errorf("%s is %s", url, strings.ToLower(info.State))
	}
	repo := c.Cfg.BlogRepo
	if err := run(ctx, repo, "git", "fetch", "-q", "origin", c.Cfg.BlogBranch, info.BaseRefName, info.HeadRefName); err != nil {
		return "", err
	}
	head := info.HeadRefOid
	oldBase := "origin/" + info.BaseRefName
	mb, err := exec.CommandContext(ctx, "git", "-C", repo, "merge-base", oldBase, head).Output()
	if err != nil {
		return "", fmt.Errorf("merge-base: %w", err)
	}
	from := strings.TrimSpace(string(mb))
	// The PR's changes to the posts, independent of what the base did.
	patch, err := exec.CommandContext(ctx, "git", "-C", repo, "diff", "--binary", from, head, "--", "content").Output()
	if err != nil {
		return "", err
	}
	if len(strings.TrimSpace(string(patch))) == 0 {
		return "", fmt.Errorf("%s changes nothing under content/", url)
	}
	editedByMirza := c.edited(ctx, repo, from, head, slug)

	// Fresh worktree on the current blog branch.
	c.removeWorktree(ctx, slug)
	_ = os.RemoveAll(c.worktree(slug))
	wt, err := c.ensureWorktree(ctx, slug)
	if err != nil {
		return "", err
	}
	apply := exec.CommandContext(ctx, "git", "-C", wt, "apply", "--3way", "--whitespace=nowarn", "-")
	apply.Stdin = strings.NewReader(string(patch))
	if out, err := apply.CombinedOutput(); err != nil {
		return "", fmt.Errorf("carrying the draft over to %s failed (conflict?): %s", c.Cfg.BlogBranch, out)
	}
	_ = run(ctx, wt, "git", "reset", "-q") // apply --3way stages; keep it as plain changes

	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	if path == "" || !exists(filepath.Join(wt, path)) {
		path = newPost(ctx, wt)
	}
	if path == "" {
		return "", fmt.Errorf("no post found in %s", url)
	}

	did := "rebased onto " + c.Cfg.BlogBranch
	if !editedByMirza && c.specOf(ctx, slug) < DraftSpec {
		notesText, _ := c.notes().Read(slug)
		out, err := c.claude(ctx, wt, fmt.Sprintf(revisePrompt, path, notesText))
		if err != nil {
			return "", err
		}
		if p := postPath(out); p != "" && exists(filepath.Join(wt, p)) {
			path = p
		}
		did += ", revised to the current drafting rules"
		// The revision is the new first draft the Voice Guide learns from.
		if b, err := os.ReadFile(filepath.Join(wt, path)); err == nil {
			_ = os.WriteFile(filepath.Join(c.Cfg.StateDir, "drafts", slug+".md"), b, 0o600)
		}
	} else if editedByMirza {
		did += " (your edits kept; not revised)"
	}
	if err := c.Store.Set(ctx, "draftpath:"+slug, path); err != nil {
		return "", err
	}
	title := frontmatterTitle(filepath.Join(wt, path))
	if title == "" {
		title, _ = c.Store.Get(ctx, "drafttitle:"+slug)
	}
	_ = c.Store.Set(ctx, "drafttitle:"+slug, title)

	st := refreshState{URL: url, Head: head, HeadRef: info.HeadRefName, Path: path, Did: did, Edited: editedByMirza}
	b, _ := json.Marshal(st)
	if err := c.Store.Set(ctx, "refresh:"+slug, string(b)); err != nil {
		return "", err
	}
	// The revised text is scanned like a new draft before it is pushed.
	pending, err := c.scanWorktree(ctx, slug, title, wt)
	if err != nil {
		return "", err
	}
	if pending > 0 {
		return did + "; held back until the scan questions are answered (chronicle nudges)", nil
	}
	return c.finishRefresh(ctx, slug)
}

// refreshState carries a refresh across scan nudges.
type refreshState struct {
	URL, Head, HeadRef, Path, Did string
	Edited                        bool
}

// finishRefresh commits the refreshed draft, replaces the PR branch and
// updates the PR.
func (c *Collector) finishRefresh(ctx context.Context, slug string) (string, error) {
	raw, _ := c.Store.Get(ctx, "refresh:"+slug)
	var st refreshState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return "", fmt.Errorf("no refresh in progress for %s", slug)
	}
	wt, url, path, did := c.worktree(slug), st.URL, st.Path, st.Did
	title := frontmatterTitle(filepath.Join(wt, path))
	if title == "" {
		title, _ = c.Store.Get(ctx, "drafttitle:"+slug)
	}
	if err := run(ctx, wt, "git", "add", "-A", "content"); err != nil {
		return "", err
	}
	msg := "post: " + title
	if st.Edited {
		msg = "post: " + title + " (rebased)"
	}
	if err := run(ctx, wt, "git", "commit", "-q", "-m", msg); err != nil {
		return "", err
	}
	// Replace the branch, but only if nobody pushed since we looked.
	if err := run(ctx, wt, "git", "push", "-q", "--force-with-lease="+st.HeadRef+":"+st.Head, "origin", "HEAD:"+st.HeadRef); err != nil {
		return "", err
	}
	c.recordPush(ctx, slug, wt)
	_ = c.Store.Set(ctx, "refresh:"+slug, "")
	body := fmt.Sprintf("Draft by chronicle: `%s`.\n\nPost: `%s`\n\nEdit on this branch (by hand, or `chronicle interview %s`), then merge to publish.", slug, path, slug)
	gh := exec.CommandContext(ctx, "gh", "pr", "edit", url, "--base", c.Cfg.BlogBranch, "--title", title, "--body", body)
	gh.Dir = wt
	if out, err := gh.CombinedOutput(); err != nil {
		return "", fmt.Errorf("gh pr edit: %s", out)
	}
	if e, err := c.Store.Effort(ctx, slug); err == nil && e != nil && title != "" {
		e.Title = title
		_ = c.Store.UpdateEffort(ctx, e)
	}
	return did, nil
}

func (c *Collector) prURL(ctx context.Context, slug string) string {
	var id int64
	if _, err := fmt.Sscanf(slug, "finding-%d", &id); err == nil {
		if f, err := c.Store.Finding(ctx, id); err == nil && f.Status == "drafted" {
			return f.PRURL
		}
		return ""
	}
	if e, err := c.Store.Effort(ctx, slug); err == nil && e != nil && e.Status == "drafted" {
		return e.PRURL
	}
	return ""
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
