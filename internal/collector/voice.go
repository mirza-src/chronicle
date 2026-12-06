package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		out, err := exec.CommandContext(ctx, "gh", "pr", "view", p.url, "--json", "state").Output()
		if err != nil {
			continue // offline; next pass
		}
		var st struct{ State string }
		if json.Unmarshal(out, &st) != nil {
			continue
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

func (c *Collector) removeWorktree(ctx context.Context, slug string) {
	_ = run(ctx, c.Cfg.BlogRepo, "git", "worktree", "remove", "--force", c.worktree(slug))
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
	if err := run(ctx, c.Cfg.BlogRepo, "git", "fetch", "-q", "origin", c.Cfg.BlogBranch); err != nil {
		return err
	}
	published, err := exec.CommandContext(ctx, "git", "-C", c.Cfg.BlogRepo, "show", "origin/"+c.Cfg.BlogBranch+":"+path).Output()
	if err != nil {
		return fmt.Errorf("published post %s: %w", path, err)
	}
	if strings.TrimSpace(string(first)) == strings.TrimSpace(string(published)) {
		return nil
	}
	vslug := "voice-" + slug
	wt, err := c.ensureWorktree(ctx, vslug)
	if err != nil {
		return err
	}
	defer c.removeWorktree(ctx, vslug)
	out, err := c.claude(ctx, wt, fmt.Sprintf(voicePrompt, first, published))
	if err != nil {
		return err
	}
	if err := run(ctx, wt, "git", "diff", "--quiet", "--", "VOICE.md"); err == nil {
		return nil // unchanged
	}
	summary := "learn from " + slug
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "CHANGED: "); ok {
			summary = s
		}
	}
	branch := branchFor(vslug)
	for _, args := range [][]string{
		{"add", "VOICE.md"},
		{"commit", "-q", "-m", "voice: " + oneLine(summary, 60)},
		{"push", "-q", "-u", "origin", branch},
	} {
		if err := run(ctx, wt, "git", args...); err != nil {
			return err
		}
	}
	title, _ := c.Store.Get(ctx, "drafttitle:"+slug)
	body := fmt.Sprintf("What chronicle learned from how %q was edited before publishing:\n\n%s\n\nReject this PR if the conclusion is wrong.", title, summary)
	ghCmd := exec.CommandContext(ctx, "gh", "pr", "create", "--base", c.Cfg.BlogBranch, "--head", branch,
		"--title", "voice: "+oneLine(summary, 60), "--body", body)
	ghCmd.Dir = wt
	prOut, err := ghCmd.Output()
	if err != nil {
		return err
	}
	_, _ = c.Store.AddNudge(ctx, "voice", slug, "Voice Guide update proposed: "+strings.TrimSpace(string(prOut)), []string{"ok"}, nil)
	return nil
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// InterviewBrief is the instruction set for an editing interview, usable by
// any agent (Claude Code, OpenCode, Zed) via the CLI or MCP.
func (c *Collector) InterviewBrief(ctx context.Context, slug string) (string, error) {
	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	if path == "" {
		return "", fmt.Errorf("no draft for %q yet (chronicle draft %s)", slug, slug)
	}
	wt := c.worktree(slug)
	if _, err := os.Stat(wt); err != nil {
		if wt, err = c.ensureWorktree(ctx, slug); err != nil {
			return "", err
		}
	}
	notesText, _ := c.notes().Read(slug)
	return fmt.Sprintf(`Interview Mirza to improve a blog draft.

Draft: %s
(Working tree on branch %s; VOICE.md in that tree describes his voice.)

How to run the interview:
1. Read the draft and VOICE.md.
2. Ask Mirza short questions, one or a few at a time, about what only he knows: why he started, what he expected, how he felt at the dead ends, what he would do differently, opinions on the tools. Prefer questions that would fill neutral or vague passages in the draft.
3. Work his answers into the draft in his own words, lightly stitched, keeping his phrasing and humour. Do not invent opinions.
4. When he is happy, commit on that branch with a one-line message and push (git -C %s commit -am "post: edit after interview" && git -C %s push).

Effort notes for reference:
%s`, filepath.Join(wt, path), branchFor(slug), wt, wt, notesText), nil
}
