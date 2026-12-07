package collector

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/ghub"
)

// Review comments on draft PRs: Mirza comments as he reads, then writes
// "/chronicle" (in any comment or review) to have everything since the last
// round worked on. Comments are also feedback for the Voice Guide (see
// LearnVoice), whether or not a round ran.

const trigger = "/chronicle"

// WorkComments runs a round on each open draft PR that asked for one.
func (c *Collector) WorkComments(ctx context.Context) error {
	prs, err := c.openDraftPRs(ctx)
	if err != nil {
		return err
	}
	for _, p := range prs {
		if _, err := c.workComments(ctx, p.slug, p.url, false); err != nil {
			c.Log.Error("review comments", "slug", p.slug, "err", err)
		}
	}
	return nil
}

// WorkCommentsNow runs a round on one draft PR whether or not it asked.
func (c *Collector) WorkCommentsNow(ctx context.Context, slug string) (string, error) {
	url := c.prURL(ctx, slug)
	if url == "" {
		return "", fmt.Errorf("no open draft PR for %q", slug)
	}
	return c.workComments(ctx, slug, url, true)
}

// reviewComments are the PR's comments by people (chronicle's own and its
// old preview notices left out).
func (c *Collector) reviewComments(ctx context.Context, url string) ([]ghub.Comment, error) {
	g, err := c.gh()
	if err != nil {
		return nil, err
	}
	all, err := g.Comments(ctx, url)
	if err != nil {
		return nil, err
	}
	var out []ghub.Comment
	for _, cm := range all {
		if strings.HasPrefix(cm.Body, "Preview (tailnet only):") {
			continue // posted before chronicle marked its comments
		}
		out = append(out, cm)
	}
	return out, nil
}

const commentsPrompt = `Mirza reviewed a draft post on his tinkering blog and left the comments below. The post is %s in this repository; VOICE.md describes how he writes.

Address every comment by editing the post (and content/index.md only if a comment asks). Follow each comment's intent; where it is a question, answer it in the post if that is what he wants, otherwise just reply. Keep his voice, keep facts that no comment disputes, do not invent events or opinions. Line comments quote the part of the diff they refer to.

Do not commit. After editing, print one line per comment, exactly:
REPLY <id>: <one short sentence: what you changed, or why you did not change anything>

Comments:
%s`

var replyRe = regexp.MustCompile(`(?m)^REPLY (\d+): (.+)$`)

func (c *Collector) workComments(ctx context.Context, slug, url string, force bool) (string, error) {
	comments, err := c.reviewComments(ctx, url)
	if err != nil {
		return "", err
	}
	done, _ := c.Store.Get(ctx, "comments-done:"+slug)
	since, _ := time.Parse(time.RFC3339Nano, done)
	var fresh []ghub.Comment
	asked := force
	for _, cm := range comments {
		if !cm.At.After(since) {
			continue
		}
		fresh = append(fresh, cm)
		if strings.Contains(cm.Body, trigger) {
			asked = true
		}
	}
	if !asked {
		return "nothing asked", nil
	}
	// Comments that are only the trigger carry no request.
	var todo []ghub.Comment
	for _, cm := range fresh {
		if strings.TrimSpace(strings.ReplaceAll(cm.Body, trigger, "")) != "" {
			todo = append(todo, cm)
		}
	}
	latest := since
	for _, cm := range fresh {
		if cm.At.After(latest) {
			latest = cm.At
		}
	}
	markDone := func() { _ = c.Store.Set(ctx, "comments-done:"+slug, latest.Format(time.RFC3339Nano)) }
	if len(todo) == 0 {
		markDone()
		return "no comments to work on", nil
	}

	cp, err := c.syncDraftCopy(ctx, slug)
	if err != nil {
		return "", err
	}
	head, err := cp.Head()
	if err != nil {
		return "", err
	}
	path, _ := c.Store.Get(ctx, "draftpath:"+slug)
	if path == "" || !exists(filepath.Join(cp.Dir, path)) {
		return "", fmt.Errorf("draft post of %s not found", slug)
	}
	var b strings.Builder
	for _, cm := range todo {
		text := strings.TrimSpace(strings.ReplaceAll(cm.Body, trigger, ""))
		switch cm.Kind {
		case "line":
			fmt.Fprintf(&b, "\n[%d] on %s line %d:\n```diff\n%s\n```\n%s\n", cm.ID, cm.Path, cm.Line, cm.DiffHunk, text)
		default:
			fmt.Fprintf(&b, "\n[%d] general comment:\n%s\n", cm.ID, text)
		}
	}
	out, err := c.claude(ctx, cp.Dir, fmt.Sprintf(commentsPrompt, path, b.String()))
	if err != nil {
		return "", err
	}
	replies := map[int64]string{}
	for _, m := range replyRe.FindAllStringSubmatch(out, -1) {
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			replies[id] = strings.TrimSpace(m[2])
		}
	}

	title := frontmatterTitle(filepath.Join(cp.Dir, path))
	if pending, err := c.scanWorktree(ctx, slug, title, cp.Dir); err != nil {
		return "", err
	} else if pending > 0 {
		// Left uncommitted in the working copy; answering the scan
		// questions pushes it (publishDraft pushes to the open PR).
		markDone()
		return "edited, but held back until the scan questions are answered (chronicle nudges)", nil
	}
	committed, err := cp.CommitAll("content/", "edit: address review comments")
	if err != nil {
		return "", err
	}
	if committed {
		if err := cp.Push(branchFor(slug), false, head); err != nil {
			return "", fmt.Errorf("push %s: %w", branchFor(slug), err)
		}
		c.recordPush(ctx, slug, cp)
	}
	g, err := c.gh()
	if err != nil {
		return "", err
	}
	for _, cm := range todo {
		reply, ok := replies[cm.ID]
		if !ok {
			reply = "Worked on this together with the other comments."
			if !committed {
				reply = "Looked at this; nothing in the post changed."
			}
		}
		if err := g.Reply(ctx, url, cm, reply); err != nil {
			c.Log.Warn("reply to comment", "id", cm.ID, "err", err)
		}
	}
	markDone()
	if !committed {
		return fmt.Sprintf("%d comments answered, post unchanged", len(todo)), nil
	}
	return fmt.Sprintf("%d comments worked on and answered", len(todo)), nil
}

// commentsText lists a draft PR's review comments for the Voice Guide.
func (c *Collector) commentsText(ctx context.Context, slug string) string {
	url := ""
	var id int64
	if _, err := fmt.Sscanf(slug, "finding-%d", &id); err == nil {
		if f, err := c.Store.Finding(ctx, id); err == nil {
			url = f.PRURL
		}
	} else if e, err := c.Store.Effort(ctx, slug); err == nil && e != nil {
		url = e.PRURL
	}
	if url == "" {
		return "(none)"
	}
	comments, err := c.reviewComments(ctx, url)
	if err != nil || len(comments) == 0 {
		return "(none)"
	}
	var b strings.Builder
	for _, cm := range comments {
		text := strings.TrimSpace(strings.ReplaceAll(cm.Body, trigger, ""))
		if text == "" {
			continue
		}
		if cm.Kind == "line" {
			fmt.Fprintf(&b, "- on %s line %d: %s\n", cm.Path, cm.Line, text)
		} else {
			fmt.Fprintf(&b, "- %s\n", text)
		}
	}
	if b.Len() == 0 {
		return "(none)"
	}
	return b.String()
}
