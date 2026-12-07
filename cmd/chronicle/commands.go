package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mirza-src/chronicle/internal/collector"
	"github.com/mirza-src/chronicle/internal/mcpserver"
)

var version = "dev"

type command struct {
	usage   string
	summary string
	run     func(ctx context.Context, c *collector.Collector, args []string) error
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"serve":     {"", "run the collector continuously", func(ctx context.Context, c *collector.Collector, _ []string) error { return c.Serve(ctx) }},
		"pass":      {"", "run one collector pass and exit", func(ctx context.Context, c *collector.Collector, _ []string) error { return c.Pass(ctx) }},
		"ingest":    {"", "archive new and changed sessions once", cmdIngest},
		"sessions":  {"[n]", "list archived sessions (newest first)", cmdSessions},
		"efforts":   {"", "list efforts", cmdEfforts},
		"notes":     {"<slug>", "show an effort's notes", cmdNotes},
		"nudges":    {"", "answer open questions interactively", cmdNudges},
		"answer":    {"<id> <option>", "answer one question", cmdAnswer},
		"findings":  {"", "list findings", cmdFindings},
		"draft":     {"<slug|finding-id>", "draft a post now (ignores the cap)", cmdDraft},
		"interview": {"<slug>", "edit a draft through an interview (Claude Code)", cmdInterview},
		"brief":     {"<slug>", "print the interview brief (for any agent)", cmdBrief},
		"mcp": {"", "serve MCP over stdio", func(ctx context.Context, c *collector.Collector, _ []string) error {
			return mcpserver.Run(ctx, c, version)
		}},
		"status":   {"", "what chronicle is doing: efforts, drafts, questions", cmdStatus},
		"refresh":  {"<slug|finding-id> | --all", "rebuild open draft PRs on the blog branch under the current rules", cmdRefresh},
		"comments": {"<slug|finding-id>", "work on a draft PR's new review comments now (without /chronicle)", cmdComments},
		"push":     {"<slug|finding-id>", "commit and push edits made in a draft's working copy", cmdPush},
		"redraft":  {"<slug|finding-id> [--force]", "write an open draft PR again from its notes", cmdRedraft},
		"regroup":  {"--yes", "discard efforts and group all sessions again", cmdRegroup},
		"rescore":  {"", "rate and deduplicate pending findings", cmdRescore},
		"preview":  {"<slug|finding-id>", "build an open draft PR's preview now and print its URL", cmdPreview},
		"version":  {"", "print the version", func(context.Context, *collector.Collector, []string) error { fmt.Println(version); return nil }},
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: chronicle <command> [args]\n\ncommands:")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(os.Stderr, "  %-28s %s\n", strings.TrimSpace(n+" "+commands[n].usage), commands[n].summary)
	}
}

func cmdIngest(ctx context.Context, c *collector.Collector, _ []string) error {
	n, err := c.Ingest(ctx)
	fmt.Printf("archived %d new or changed sessions\n", n)
	return err
}

func cmdSessions(ctx context.Context, c *collector.Collector, args []string) error {
	limit := 50
	if len(args) > 0 {
		limit, _ = strconv.Atoi(args[0])
	}
	rows, err := c.Store.DB().QueryContext(ctx, `SELECT key, dir, end, class, state FROM sessions
		WHERE source != 'zsh' ORDER BY end DESC LIMIT ?`, limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "ENDED\tSTATE\tCLASS\tKEY\tDIR")
	for rows.Next() {
		var key, dir, class, state string
		var end int64
		if err := rows.Scan(&key, &dir, &end, &class, &state); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", time.Unix(end, 0).Format("2006-01-02 15:04"), state, class, key, dir)
	}
	return w.Flush()
}

func cmdEfforts(ctx context.Context, c *collector.Collector, _ []string) error {
	es, err := c.Store.Efforts(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "ACTIVE\tSTATUS\tSLUG\tTITLE\tPR")
	for _, e := range es {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.LastActive.Format("2006-01-02"), e.Status, e.Slug, e.Title, e.PRURL)
	}
	return w.Flush()
}

func cmdNotes(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle notes <slug>")
	}
	b, err := os.ReadFile(c.Cfg.NotesRepo + "/efforts/" + args[0] + ".md")
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(b)
	return err
}

func cmdFindings(ctx context.Context, c *collector.Collector, _ []string) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tWORTH\tTITLE\tPR")
	for _, st := range []string{"pending", "approved", "drafted", "published", "rejected", "dropped"} {
		fs, err := c.Store.Findings(ctx, st)
		if err != nil {
			return err
		}
		for _, f := range fs {
			fmt.Fprintf(w, "%d\t%s\t%d\t%s\t%s\n", f.ID, f.Status, f.Worth, f.Title, f.PRURL)
		}
	}
	return w.Flush()
}

func cmdNudges(ctx context.Context, c *collector.Collector, _ []string) error {
	ns, err := c.Store.OpenNudges(ctx)
	if err != nil {
		return err
	}
	if len(ns) == 0 {
		fmt.Println("No open questions.")
		return nil
	}
	in := bufio.NewReader(os.Stdin)
	for i, n := range ns {
		fmt.Printf("\n[%d/%d] #%d %s\n%s\n", i+1, len(ns), n.ID, n.Kind, n.Question)
		for j, o := range n.Options {
			fmt.Printf("  %d) %s\n", j+1, o)
		}
		for {
			fmt.Print("answer (number, Enter to skip, q to quit): ")
			line, err := in.ReadString('\n')
			line = strings.TrimSpace(line)
			if err != nil || line == "q" {
				return nil
			}
			if line == "" {
				break
			}
			ans, err := mcpserver.MatchOption(n.Options, line)
			if err != nil {
				fmt.Println(err)
				continue
			}
			if err := c.Store.AnswerNudge(ctx, n.ID, ans); err != nil {
				return err
			}
			break
		}
	}
	fmt.Println("\nRecorded. Applying answers…")
	return c.ApplyAnswers(ctx)
}

func cmdAnswer(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: chronicle answer <id> <option>")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return err
	}
	n, err := c.Store.Nudge(ctx, id)
	if err != nil || n == nil {
		return fmt.Errorf("no nudge %d", id)
	}
	ans, err := mcpserver.MatchOption(n.Options, strings.Join(args[1:], " "))
	if err != nil {
		return err
	}
	if err := c.Store.AnswerNudge(ctx, id, ans); err != nil {
		return err
	}
	return c.ApplyAnswers(ctx)
}

func cmdDraft(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle draft <slug|finding-id>")
	}
	var url string
	var err error
	var id int64
	if _, e := fmt.Sscanf(args[0], "finding-%d", &id); e == nil {
		url, err = c.DraftFinding(ctx, id, true)
	} else {
		url, err = c.DraftEffort(ctx, args[0], true)
	}
	if err != nil {
		return err
	}
	if url == "" {
		fmt.Println("Draft written but held back by the scan: answer with `chronicle nudges`.")
		return nil
	}
	fmt.Println(url)
	return nil
}

func cmdBrief(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle brief <slug>")
	}
	b, err := c.InterviewBrief(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(b)
	return nil
}

func cmdInterview(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle interview <slug>")
	}
	b, err := c.InterviewBrief(ctx, args[0])
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, c.Cfg.Claude, b)
	cmd.Dir = c.Cfg.StateDir + "/worktrees/" + args[0]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func cmdStatus(ctx context.Context, c *collector.Collector, _ []string) error {
	db := c.Store.DB()
	last, _ := c.Store.Get(ctx, "last-pass")
	if t, err := time.Parse(time.RFC3339, last); err == nil {
		fmt.Printf("Last pass: %s (%s ago)\n", t.Local().Format("Jan 2 15:04"), time.Since(t).Round(time.Minute))
	} else {
		fmt.Println("Last pass: never")
	}

	var waiting, done, skipped int
	_ = db.QueryRowContext(ctx, `SELECT
		COUNT(*) FILTER (WHERE state='new'),
		COUNT(*) FILTER (WHERE state='processed'),
		COUNT(*) FILTER (WHERE state='skipped')
		FROM sessions WHERE source != 'zsh'`).Scan(&waiting, &done, &skipped)
	fmt.Printf("Sessions: %d processed, %d waiting, %d skipped (subagents, empty)\n\n", done, waiting, skipped)

	es, err := c.Store.Efforts(ctx)
	if err != nil {
		return err
	}
	fmt.Println("Efforts:")
	if len(es) == 0 {
		fmt.Println("  none yet")
	}
	for _, e := range es {
		line := fmt.Sprintf("  %-9s %d/5  %s", e.Status, e.Worth, e.Title)
		if e.PRURL != "" {
			line += "  " + e.PRURL
			if p, _ := c.Store.Get(ctx, "preview-url:"+e.Slug); p != "" {
				line += "\n            preview: " + p
			}
		} else if p, _ := c.Store.Get(ctx, "draftpath:"+e.Slug); p != "" {
			line += "  (draft written, PR not open yet)"
		}
		fmt.Println(line)
	}

	ns, err := c.Store.OpenNudges(ctx)
	if err != nil {
		return err
	}
	kinds := map[string]int{}
	for _, n := range ns {
		kinds[n.Kind]++
	}
	fmt.Printf("\nQuestions waiting: %d", len(ns))
	if len(ns) > 0 {
		var parts []string
		for k, v := range kinds {
			parts = append(parts, fmt.Sprintf("%d %s", v, k))
		}
		sort.Strings(parts)
		fmt.Printf(" (%s): answer with `chronicle nudges`", strings.Join(parts, ", "))
	}
	fmt.Println()

	fmt.Printf("\nDraft PRs: https://github.com/%s/pulls?q=is%%3Apr+head%%3Achronicle%%2F\n", blogRepoSlug(c))
	return nil
}

func blogRepoSlug(c *collector.Collector) string { return c.BlogGitHub() }

func cmdRefresh(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) == 1 && args[0] != "--all" {
		msg, err := c.Refresh(ctx, args[0])
		if err != nil {
			return err
		}
		fmt.Println(args[0] + ": " + msg)
		return nil
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle refresh <slug|finding-id> | --all")
	}
	out, err := c.RefreshAll(ctx)
	for _, l := range out {
		fmt.Println(l)
	}
	if len(out) == 0 {
		fmt.Println("No open draft PRs.")
	}
	return err
}

func cmdPreview(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle preview <slug|finding-id>")
	}
	url, err := c.Preview(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(url)
	return nil
}

func cmdPush(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle push <slug|finding-id>")
	}
	url, err := c.PushDraft(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println("pushed:", url)
	return nil
}

func cmdRedraft(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: chronicle redraft <slug|finding-id> [--force]")
	}
	if len(args) > 1 && args[1] == "--force" {
		_ = c.Store.Set(ctx, "pushed:"+args[0], "") // treat the branch as chronicle's own
		_ = c.Store.Set(ctx, "force-redraft:"+args[0], "1")
	}
	msg, err := c.Redraft(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(args[0] + ": " + msg)
	return nil
}

func cmdRegroup(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 || args[0] != "--yes" {
		return fmt.Errorf("usage: chronicle regroup --yes\n\nDiscards all efforts and effort notes (except open and published draft PRs, which are kept and redrafted from their new notes) and processes every session again, newest first")
	}
	n, err := c.Regroup(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%d sessions queued for regrouping; the collector works through them newest first (chronicle status).\n", n)
	return nil
}

func cmdRescore(ctx context.Context, c *collector.Collector, _ []string) error {
	kept, dropped, err := c.RescoreFindings(ctx)
	fmt.Printf("findings: %d kept for review, %d set aside (low value or duplicate; `chronicle findings` shows them as dropped)\n", kept, dropped)
	return err
}

func cmdComments(ctx context.Context, c *collector.Collector, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: chronicle comments <slug|finding-id>")
	}
	msg, err := c.WorkCommentsNow(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(args[0] + ": " + msg)
	return nil
}
