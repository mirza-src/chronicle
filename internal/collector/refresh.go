package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/mirza-src/chronicle/internal/ghub"
	"github.com/mirza-src/chronicle/internal/gitx"
)

// DraftSpec is the version of the drafting rules (prompts, title handling,
// target branch). Bump it when they change: open draft PRs written under an
// older version are refreshed to the new rules.
const DraftSpec = 2

// A refresh rebuilds an open draft PR on the current blog branch and, when
// nobody has edited it yet, revises the post to the current rules. A
// redraft writes the post again from scratch from the effort notes.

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

func (c *Collector) prInfo(ctx context.Context, url string) (*ghub.PR, error) {
	g, err := c.gh()
	if err != nil {
		return nil, err
	}
	return g.PR(ctx, url)
}

// RefreshOutdated refreshes open draft PRs written under older rules or
// aimed at another branch, and redrafts those marked for it once their
// effort's sessions are all processed.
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
		if want, _ := c.Store.Get(ctx, "redraft:"+p.slug); want != "" {
			if c.waitingSessions(ctx) > 0 {
				continue // regrouping still running: notes aren't final yet
			}
			if _, err := c.refresh(ctx, p.slug, true); err != nil {
				c.Log.Error("redrafting", "slug", p.slug, "err", err)
			}
			continue
		}
		if c.specOf(ctx, p.slug) >= DraftSpec && info.Base == c.Cfg.BlogBranch {
			continue
		}
		if _, err := c.refresh(ctx, p.slug, false); err != nil {
			c.Log.Error("refreshing draft", "slug", p.slug, "err", err)
		}
	}
	return nil
}

// waitingSessions counts full-detail or unclassified sessions not processed
// yet.
func (c *Collector) waitingSessions(ctx context.Context) int {
	var n int
	_ = c.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE state='new' AND source != 'zsh'`).Scan(&n)
	return n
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
func (c *Collector) recordPush(ctx context.Context, slug string, cp *gitx.Copy) {
	if h, err := cp.Head(); err == nil {
		_ = c.Store.Set(ctx, "pushed:"+slug, h.String())
	}
	_ = c.Store.Set(ctx, "spec:"+slug, strconv.Itoa(DraftSpec))
}

// edited reports whether the PR branch has commits chronicle did not push:
// anything after its recorded push, or for older drafts any commit to the
// posts whose message is not chronicle's own "post: <title>".
func (c *Collector) edited(ctx context.Context, cp *gitx.Copy, from, head plumbing.Hash, slug string) bool {
	if pushed, _ := c.Store.Get(ctx, "pushed:"+slug); pushed != "" {
		return pushed != head.String()
	}
	subjects, err := cp.Subjects(from, head, "content/")
	if err != nil {
		return true
	}
	for _, s := range subjects {
		if !strings.HasPrefix(s, "post: ") {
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

// Refresh rebuilds a draft PR on the current blog branch, revising it to
// the current rules unless Mirza has edited it.
func (c *Collector) Refresh(ctx context.Context, slug string) (string, error) {
	return c.refresh(ctx, slug, false)
}

// Redraft writes a draft PR's post again from the effort's notes (refused
// when Mirza has edited the PR).
func (c *Collector) Redraft(ctx context.Context, slug string) (string, error) {
	return c.refresh(ctx, slug, true)
}

func (c *Collector) refresh(ctx context.Context, slug string, redraft bool) (string, error) {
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

	// Fresh working copy at the tip of the blog branch; it also fetches the
	// PR's branch and old base.
	cp, err := c.freshCopy(slug)
	if err != nil {
		return "", err
	}
	head, err := cp.Resolve(info.HeadSHA)
	if err != nil {
		return "", err
	}
	tip, err := cp.Resolve("refs/remotes/origin/" + c.Cfg.BlogBranch)
	if err != nil {
		return "", err
	}
	oldBase, err := cp.Resolve("refs/remotes/origin/" + info.Base)
	if err != nil {
		return "", err
	}
	from, err := cp.MergeBase(oldBase, head)
	if err != nil {
		return "", err
	}
	editedByMirza := c.edited(ctx, cp, from, head, slug)
	if f, _ := c.Store.Get(ctx, "force-redraft:"+slug); f != "" && redraft {
		editedByMirza = false // asked for explicitly
		_ = c.Store.Set(ctx, "force-redraft:"+slug, "")
	}
	if redraft && editedByMirza {
		_ = c.Store.Set(ctx, "redraft:"+slug, "")
		_, _ = c.Store.AddNudge(ctx, "redraft-skipped", slug,
			fmt.Sprintf("The draft %s was regrouped, but you have edited it, so chronicle did not rewrite it. Run `chronicle redraft %s --force` to rewrite it anyway (your edits would be lost).", url, slug),
			[]string{"ok"}, nil)
		return "", fmt.Errorf("%s has your edits; not redrafted", url)
	}

	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	did := ""
	if redraft {
		// From scratch, as a new draft would be.
		_ = c.Store.Set(ctx, "draftpath:"+slug, "")
		prompt, err := c.draftPrompt(ctx, slug)
		if err != nil {
			return "", err
		}
		out, err := c.claude(ctx, cp.Dir, prompt)
		if err != nil {
			return "", err
		}
		if p := postPath(out); p != "" && exists(filepath.Join(cp.Dir, p)) {
			path = p
		} else if p := newPost(cp.Dir); p != "" {
			path = p
		}
		did = "redrafted from the effort notes"
	} else {
		// Carry the PR's changes to the posts over to the new base, file by
		// file: base (where the PR started), ours (the PR), theirs (now).
		files, err := cp.ChangedBetween(from, head, "content/")
		if err != nil {
			return "", err
		}
		if len(files) == 0 {
			return "", fmt.Errorf("%s changes nothing under content/", url)
		}
		for _, f := range files {
			base, _, err := cp.FileAt(from, f)
			if err != nil {
				return "", err
			}
			ours, inOurs, err := cp.FileAt(head, f)
			if err != nil {
				return "", err
			}
			theirs, _, err := cp.FileAt(tip, f)
			if err != nil {
				return "", err
			}
			dst := filepath.Join(cp.Dir, f)
			if !inOurs {
				_ = os.Remove(dst)
				continue
			}
			merged, err := gitx.Merge3(base, ours, theirs)
			if err != nil {
				return "", fmt.Errorf("carrying %s over to %s: %w", f, c.Cfg.BlogBranch, err)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(dst, []byte(merged), 0o644); err != nil {
				return "", err
			}
		}
		if path == "" || !exists(filepath.Join(cp.Dir, path)) {
			path = newPost(cp.Dir)
		}
		did = "rebased onto " + c.Cfg.BlogBranch
		if !editedByMirza && c.specOf(ctx, slug) < DraftSpec {
			notesText, _ := c.notes().Read(slug)
			out, err := c.claude(ctx, cp.Dir, fmt.Sprintf(revisePrompt, path, notesText))
			if err != nil {
				return "", err
			}
			if p := postPath(out); p != "" && exists(filepath.Join(cp.Dir, p)) {
				path = p
			}
			did += ", revised to the current drafting rules"
		} else if editedByMirza {
			did += " (your edits kept; not revised)"
		}
	}
	if path == "" {
		return "", fmt.Errorf("no post found for %s", url)
	}
	if !editedByMirza {
		// The new text is the first draft the Voice Guide learns from.
		if b, err := os.ReadFile(filepath.Join(cp.Dir, path)); err == nil {
			_ = os.MkdirAll(filepath.Join(c.Cfg.StateDir, "drafts"), 0o700)
			_ = os.WriteFile(filepath.Join(c.Cfg.StateDir, "drafts", slug+".md"), b, 0o600)
		}
	}
	if err := c.Store.Set(ctx, "draftpath:"+slug, path); err != nil {
		return "", err
	}
	title := frontmatterTitle(filepath.Join(cp.Dir, path))
	if title == "" {
		title, _ = c.Store.Get(ctx, "drafttitle:"+slug)
	}
	_ = c.Store.Set(ctx, "drafttitle:"+slug, title)

	st := refreshState{URL: url, Head: head.String(), HeadRef: info.Head, Path: path, Did: did, Edited: editedByMirza, Redraft: redraft}
	b, _ := json.Marshal(st)
	if err := c.Store.Set(ctx, "refresh:"+slug, string(b)); err != nil {
		return "", err
	}
	// The new text is scanned like a new draft before it is pushed.
	pending, err := c.scanWorktree(ctx, slug, title, cp.Dir)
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
	Edited, Redraft               bool
}

// finishRefresh commits the refreshed draft, replaces the PR branch and
// updates the PR.
func (c *Collector) finishRefresh(ctx context.Context, slug string) (string, error) {
	raw, _ := c.Store.Get(ctx, "refresh:"+slug)
	var st refreshState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return "", fmt.Errorf("no refresh in progress for %s", slug)
	}
	cp, err := c.draftCopy(slug)
	if err != nil {
		return "", err
	}
	title := frontmatterTitle(filepath.Join(cp.Dir, st.Path))
	if title == "" {
		title, _ = c.Store.Get(ctx, "drafttitle:"+slug)
	}
	msg := "post: " + title
	if st.Edited {
		msg += " (rebased)"
	}
	if _, err := cp.CommitAll("content/", msg); err != nil {
		return "", err
	}
	// The local branch is chronicle/<slug>; the PR's branch normally has the
	// same name. Replace it only if nobody pushed since we looked.
	branch := branchFor(slug)
	if st.HeadRef != branch {
		return "", fmt.Errorf("PR branch %s is not chronicle's %s", st.HeadRef, branch)
	}
	if err := cp.Push(branch, true, plumbing.NewHash(st.Head)); err != nil {
		return "", fmt.Errorf("push %s: %w", branch, err)
	}
	c.recordPush(ctx, slug, cp)
	_ = c.Store.Set(ctx, "refresh:"+slug, "")
	_ = c.Store.Set(ctx, "redraft:"+slug, "")
	g, err := c.gh()
	if err != nil {
		return "", err
	}
	body := fmt.Sprintf("Draft by chronicle: `%s`.\n\nPost: `%s`\n\nEdit on this branch (by hand, or `chronicle interview %s`), then merge to publish.", slug, st.Path, slug)
	if err := g.EditPR(ctx, st.URL, c.Cfg.BlogBranch, title, body); err != nil {
		return "", fmt.Errorf("update %s: %w", st.URL, err)
	}
	if e, err := c.Store.Effort(ctx, slug); err == nil && e != nil && title != "" {
		e.Title = title
		_ = c.Store.UpdateEffort(ctx, e)
	}
	return st.Did, nil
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
