package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/mirza-src/chronicle/internal/gitx"
)

// CheckPRs follows open draft pull requests: a merged one is published and
// teaches the Voice Guide; a closed one releases its effort.
func (c *Collector) CheckPRs(ctx context.Context) error {
	type pr struct{ slug, url string }
	var prs []pr
	es, err := c.Store.Efforts(ctx, "drafted")
	if err != nil {
		return err
	}
	for _, e := range es {
		prs = append(prs, pr{e.Slug, e.PRURL})
	}
	fs, err := c.Store.Findings(ctx, "drafted")
	if err != nil {
		return err
	}
	for _, f := range fs {
		prs = append(prs, pr{fmt.Sprintf("finding-%d", f.ID), f.PRURL})
	}
	for _, p := range prs {
		st, err := c.prInfo(ctx, p.url)
		if err != nil {
			continue // offline; next pass
		}
		switch st.State {
		case "MERGED":
			if err := c.markPublished(ctx, p.slug, "published"); err != nil {
				return err
			}
			if err := c.LearnVoice(ctx, p.slug); err != nil {
				c.Log.Error("voice guide", "slug", p.slug, "err", err)
			}
			c.removeWorktree(ctx, p.slug)
		case "CLOSED":
			if err := c.markPublished(ctx, p.slug, "closed"); err != nil {
				return err
			}
			c.removeWorktree(ctx, p.slug)
		}
	}
	return nil
}

func (c *Collector) markPublished(ctx context.Context, slug, status string) error {
	var id int64
	if _, err := fmt.Sscanf(slug, "finding-%d", &id); err == nil {
		f, err := c.Store.Finding(ctx, id)
		if err != nil {
			return err
		}
		return c.Store.SetFinding(ctx, id, status, f.PRURL)
	}
	e, err := c.Store.Effort(ctx, slug)
	if err != nil || e == nil {
		return err
	}
	if status == "closed" {
		status = "abandoned"
	}
	e.Status = status
	return c.Store.UpdateEffort(ctx, e)
}

const voicePrompt = `VOICE.md in this repository describes how Mirza writes his blog posts. Below is a first draft written by an AI from that guide, and the version Mirza actually published after editing it.

Study what he changed: wording, tone, structure, length, what he added or cut, recurring corrections. Update VOICE.md so the next draft needs fewer of these edits:
- Add or sharpen rules only for patterns visible in this diff; keep each rule short and concrete, with a tiny example when it helps.
- Do not remove existing rules unless the edits clearly contradict them.
- Ignore pure fact corrections (wrong command, wrong date): those are not about voice.
If nothing about voice can be learned, leave VOICE.md unchanged.

Do not commit. When done, print one line summarising what you changed, prefixed with "CHANGED: " (or "CHANGED: nothing").

=== First draft ===
%s

=== Published version ===
%s

=== Mirza's review comments on the draft (often the clearest statement of what he wants) ===
%s`

// LearnVoice proposes Voice Guide changes learned from how a draft was
// edited before publishing, as a separate pull request.
func (c *Collector) LearnVoice(ctx context.Context, slug string) error {
	first, err := os.ReadFile(filepath.Join(c.Cfg.StateDir, "drafts", slug+".md"))
	if err != nil {
		return nil // nothing to learn from
	}
	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	if path == "" {
		return nil
	}
	vslug := "voice-" + slug
	cp, err := c.freshCopy(vslug)
	if err != nil {
		return err
	}
	defer c.removeWorktree(ctx, vslug)
	head, err := cp.Head()
	if err != nil {
		return err
	}
	published, ok, err := cp.FileAt(head, path)
	if err != nil || !ok {
		return fmt.Errorf("published post %s not found on %s", path, c.Cfg.BlogBranch)
	}
	if strings.TrimSpace(string(first)) == strings.TrimSpace(published) {
		return nil
	}
	out, err := c.claude(ctx, cp.Dir, fmt.Sprintf(voicePrompt, first, published, c.commentsText(ctx, slug)))
	if err != nil {
		return err
	}
	summary := "learn from " + slug
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "CHANGED: "); ok {
			summary = s
		}
	}
	committed, err := cp.CommitAll("VOICE.md", "voice: "+oneLine(summary, 60))
	if err != nil || !committed {
		return err // unchanged: nothing learned
	}
	branch := branchFor(vslug)
	if err := cp.Push(branch, true, plumbing.ZeroHash); err != nil {
		return fmt.Errorf("push %s: %w", branch, err)
	}
	g, err := c.gh()
	if err != nil {
		return err
	}
	owner, name, err := c.blogGitHub()
	if err != nil {
		return err
	}
	title, _ := c.Store.Get(ctx, "drafttitle:"+slug)
	body := fmt.Sprintf("What chronicle learned from how %q was edited before publishing:\n\n%s\n\nReject this PR if the conclusion is wrong.", title, summary)
	url, err := g.CreatePR(ctx, owner, name, c.Cfg.BlogBranch, branch, "voice: "+oneLine(summary, 60), body)
	if err != nil {
		return err
	}
	_, _ = c.Store.AddNudge(ctx, "voice", slug, "Voice Guide update proposed: "+url, []string{"ok"}, nil)
	return nil
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// syncDraftCopy brings a draft's working copy to the PR branch as it is on
// GitHub, so edits made elsewhere are not lost.
func (c *Collector) syncDraftCopy(ctx context.Context, slug string) (*gitx.Copy, error) {
	cp, err := c.draftCopy(slug)
	if err != nil {
		return nil, err
	}
	if err := cp.Fetch(); err != nil {
		return nil, err
	}
	branch := branchFor(slug)
	h, err := cp.Resolve("refs/remotes/origin/" + branch)
	if err != nil {
		return cp, nil // not pushed yet: the local branch is all there is
	}
	if local, err := cp.Head(); err == nil && local == h {
		return cp, nil
	}
	if files, _ := cp.Changed(); len(files) > 0 {
		return nil, fmt.Errorf("%s has uncommitted changes; commit them first (chronicle push %s)", cp.Dir, slug)
	}
	return cp, cp.CheckoutAt(branch, h)
}

// PushDraft pushes commits made in a draft's working copy (e.g. after an
// interview) to its PR branch.
func (c *Collector) PushDraft(ctx context.Context, slug string) (string, error) {
	cp, err := c.draftCopy(slug)
	if err != nil {
		return "", err
	}
	if _, err := cp.CommitAll("", "edit: "+slug); err != nil {
		return "", err
	}
	branch := branchFor(slug)
	if err := cp.Push(branch, false, plumbing.ZeroHash); err != nil {
		return "", fmt.Errorf("push %s: %w (if the PR changed on GitHub meanwhile, run chronicle brief %s to update the copy)", branch, err, slug)
	}
	return c.prURL(ctx, slug), nil
}

// InterviewBrief is the instruction set for an editing interview, usable by
// any agent (Claude Code, OpenCode, Zed) via the CLI or MCP.
func (c *Collector) InterviewBrief(ctx context.Context, slug string) (string, error) {
	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	if path == "" {
		return "", fmt.Errorf("no draft for %q yet (chronicle draft %s)", slug, slug)
	}
	cp, err := c.syncDraftCopy(ctx, slug)
	if err != nil {
		return "", err
	}
	wt := cp.Dir
	notesText, _ := c.notes().Read(slug)
	return fmt.Sprintf(`Interview Mirza to improve a blog draft.

Draft: %s
(Working copy of branch %s; VOICE.md in it describes his voice.)

How to run the interview:
1. Read the draft and VOICE.md.
2. Ask Mirza short questions, one or a few at a time, about what only he knows: why he started, what he expected, how he felt at the dead ends, what he would do differently, opinions on the tools. Prefer questions that would fill neutral or vague passages in the draft.
3. Work his answers into the draft in his own words, lightly stitched, keeping his phrasing and humour. Do not invent opinions.
4. When he is happy, publish the edit to the pull request with the chronicle MCP tool push_draft (slug %q), or the command: chronicle push %s

Effort notes for reference:
%s`, filepath.Join(wt, path), branchFor(slug), slug, slug, notesText), nil
}
