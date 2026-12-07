// Package mcpserver exposes chronicle's nudge queue and drafting to coding
// agents over MCP (stdio).
package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mirza-src/chronicle/internal/collector"
	"github.com/mirza-src/chronicle/internal/notes"
)

type empty struct{}

type nudgeView struct {
	ID       int64    `json:"id"`
	Kind     string   `json:"kind"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

type nudgesOut struct {
	Nudges []nudgeView `json:"nudges"`
}

type answerIn struct {
	ID     int64  `json:"id" jsonschema:"the nudge id"`
	Answer string `json:"answer" jsonschema:"one of the nudge's options, verbatim"`
}

type effortView struct {
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	LastActive string `json:"lastActive"`
	PR         string `json:"pr,omitempty"`
}

type effortsOut struct {
	Efforts []effortView `json:"efforts"`
}

type slugIn struct {
	Slug string `json:"slug" jsonschema:"effort slug, or finding-<id>"`
}

type textOut struct {
	Text string `json:"text"`
}

// Run serves MCP over stdio until the client disconnects.
func Run(ctx context.Context, c *collector.Collector, version string) error {
	s := mcp.NewServer(&mcp.Implementation{Name: "chronicle", Version: version}, nil)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_nudges",
		Description: "List chronicle's open questions (nudges) about Mirza's tinkering blog: session assignments, finished efforts, findings to approve, scan hits in drafts. Ask Mirza each question with its options, then call answer_nudge.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, nudgesOut, error) {
		ns, err := c.Store.OpenNudges(ctx)
		var out nudgesOut
		for _, n := range ns {
			out.Nudges = append(out.Nudges, nudgeView{n.ID, n.Kind, n.Question, n.Options})
		}
		return nil, out, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "answer_nudge",
		Description: "Record Mirza's answer to a chronicle nudge. Only call with an answer Mirza actually gave.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in answerIn) (*mcp.CallToolResult, textOut, error) {
		n, err := c.Store.Nudge(ctx, in.ID)
		if err != nil || n == nil {
			return nil, textOut{}, fmt.Errorf("no nudge %d", in.ID)
		}
		ans, err := matchOption(n.Options, in.Answer)
		if err != nil {
			return nil, textOut{}, err
		}
		if err := c.Store.AnswerNudge(ctx, in.ID, ans); err != nil {
			return nil, textOut{}, err
		}
		return nil, textOut{"Recorded; chronicle acts on it in its next pass."}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_efforts",
		Description: "List chronicle's efforts (pieces of tinkering that become blog posts) with their status.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, effortsOut, error) {
		es, err := c.Store.Efforts(ctx)
		var out effortsOut
		for _, e := range es {
			out.Efforts = append(out.Efforts, effortView{e.Slug, e.Title, e.Status, e.LastActive.Format("2006-01-02"), e.PRURL})
		}
		return nil, out, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "effort_notes",
		Description: "Read the private effort notes chronicle keeps for one effort.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, textOut, error) {
		text, err := readNotes(c, in.Slug)
		return nil, textOut{text}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "start_draft",
		Description: "Draft a blog post for an effort (or finding-<id>) now, ignoring the open-draft cap. Takes minutes; returns the pull request URL, or a note that scan hits need answers first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, textOut, error) {
		url, err := draft(ctx, c, in.Slug)
		if err != nil {
			return nil, textOut{}, err
		}
		if url == "" {
			return nil, textOut{"Draft written but held back: answer the scan nudges (list_nudges) to publish the PR."}, nil
		}
		return nil, textOut{url}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "refresh_draft",
		Description: "Rebuild an open draft PR (effort slug or finding-<id>) on the blog's current branch and, if Mirza hasn't edited it, revise it to chronicle's current drafting rules. Takes minutes. Only when Mirza asks.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, textOut, error) {
		msg, err := c.Refresh(ctx, in.Slug)
		return nil, textOut{msg}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "work_comments",
		Description: "Work on the new review comments of a draft PR now (edit the post, push, reply to each comment). Normally chronicle does this when Mirza writes /chronicle on the PR. Takes minutes. Only when Mirza asks.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, textOut, error) {
		msg, err := c.WorkCommentsNow(ctx, in.Slug)
		return nil, textOut{msg}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "push_draft",
		Description: "Commit and push edits made in a draft's working copy (e.g. after an interview) to its pull request.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, textOut, error) {
		url, err := c.PushDraft(ctx, in.Slug)
		return nil, textOut{"pushed: " + url}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "interview_brief",
		Description: "Get instructions for interviewing Mirza about a draft and working his answers into it. Follow the returned brief yourself.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, textOut, error) {
		b, err := c.InterviewBrief(ctx, in.Slug)
		return nil, textOut{b}, err
	})

	return s.Run(ctx, &mcp.StdioTransport{})
}

func readNotes(c *collector.Collector, slug string) (string, error) {
	return notes.Repo{Dir: c.Cfg.NotesRepo}.Read(slug)
}

func draft(ctx context.Context, c *collector.Collector, slug string) (string, error) {
	var id int64
	if _, err := fmt.Sscanf(slug, "finding-%d", &id); err == nil {
		return c.DraftFinding(ctx, id, true)
	}
	return c.DraftEffort(ctx, slug, true)
}

// matchOption accepts an option verbatim, by prefix, or by 1-based number.
func matchOption(opts []string, ans string) (string, error) {
	a := strings.TrimSpace(ans)
	var n int
	if _, err := fmt.Sscanf(a, "%d", &n); err == nil && n >= 1 && n <= len(opts) && fmt.Sprint(n) == a {
		return opts[n-1], nil
	}
	for _, o := range opts {
		if strings.EqualFold(o, a) {
			return o, nil
		}
	}
	var match []string
	for _, o := range opts {
		if strings.HasPrefix(strings.ToLower(o), strings.ToLower(a)) {
			match = append(match, o)
		}
	}
	if len(match) == 1 {
		return match[0], nil
	}
	return "", fmt.Errorf("answer must be one of: %s", strings.Join(opts, " | "))
}

// MatchOption is exported for the CLI.
var MatchOption = matchOption
