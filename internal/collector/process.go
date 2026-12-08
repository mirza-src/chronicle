package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/classify"
	"github.com/mirza-src/chronicle/internal/llm"
	"github.com/mirza-src/chronicle/internal/notes"
	"github.com/mirza-src/chronicle/internal/session"
	"github.com/mirza-src/chronicle/internal/source"
	"github.com/mirza-src/chronicle/internal/store"
)

// Confidence below which an assignment to an existing effort is put to
// Mirza instead of applied.
const minConfidence = 0.6

// Post-worthiness (1-5): goals below minEffortWorth never start an effort;
// efforts below minAutoDraftWorth are not drafted without asking.
const (
	minEffortWorth    = 3
	minAutoDraftWorth = 4
)

func (c *Collector) llm() *llm.Client {
	return &llm.Client{
		BaseURL:           c.Cfg.LLM.BaseURL,
		RunningURL:        c.Cfg.LLM.RunningURL,
		OwnModels:         []string{c.Cfg.LLM.Model, c.Cfg.LLM.FindingsModel},
		MaxForeignVRAMMiB: c.Cfg.LLM.MaxForeignVRAMMiB,
	}
}

func (c *Collector) classifier() *classify.Classifier {
	home, _ := os.UserHomeDir()
	return &classify.Classifier{
		Cache: c.Store, OwnAccounts: c.Cfg.OwnAccounts,
		Roots: classify.Roots{filepath.Join(home, "src"), home},
		Lookup: func(ctx context.Context, repo string) string {
			g, err := c.gh()
			if err != nil {
				return ""
			}
			owner, name, _ := strings.Cut(repo, "/")
			return g.Visibility(ctx, owner, name)
		},
	}
}

func (c *Collector) notes() notes.Repo { return notes.Repo{Dir: c.Cfg.NotesRepo} }

// ProcessSettled handles sessions that have been quiet for the settle time.
// It stops early (without error) when the GPU is busy.
func (c *Collector) ProcessSettled(ctx context.Context, limit int) (int, error) {
	rows, err := c.Store.SettledSessions(ctx, time.Now().Add(-c.Cfg.Settle.Duration), limit)
	if err != nil {
		return 0, err
	}
	links := loadAgentSyncLinks(ctx, c.Cfg.AgentSyncDB)
	done := 0
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		err := c.processSession(ctx, r, links)
		if errors.Is(err, llm.ErrBusy) {
			c.Log.Info("gpu busy, pausing", "reason", err)
			return done, nil
		}
		if err != nil {
			c.Log.Error("processing session", "session", r.Key, "err", err)
			continue // retried next pass
		}
		done++
	}
	return done, nil
}

func (c *Collector) processSession(ctx context.Context, r store.SessionRow, links *linkGraph) error {
	if source.IsContext(r.Source) {
		return c.Store.SetSessionState(ctx, r.Key, "processed")
	}
	s, err := c.Store.Session(ctx, r.Key)
	if err != nil {
		return err
	}
	if s.ParentID != "" || s.Empty() {
		// Subagents are covered by the session that spawned them.
		return c.Store.SetSessionState(ctx, r.Key, "skipped")
	}
	res := c.classifier().Classify(ctx, s.Dir)
	// Answers to earlier visibility nudges about directories.
	if v, _ := c.Store.Get(ctx, "deny-dir:"+s.Dir); v != "" {
		return c.Store.SetSessionState(ctx, r.Key, "skipped")
	}
	skipDup, priorUsers := c.dedupDecision(ctx, links, r, s)
	if skipDup {
		return c.Store.SetSessionState(ctx, r.Key, "duplicate")
	}
	// A resumed session: only what was added since it was last processed.
	total := len(s.Messages)
	totalUsers := userMessageCount(s)
	if done, _ := c.Store.Get(ctx, "processed-msgs:"+r.Key); done != "" {
		if n, err := strconv.Atoi(done); err == nil && n > 0 && n <= total {
			s.Messages = s.Messages[n:]
			if s.Empty() {
				return c.Store.SetSessionState(ctx, r.Key, "processed")
			}
		}
	} else if priorUsers > 0 {
		s.Messages = sliceAfterUserMessages(s.Messages, priorUsers)
		if s.Empty() {
			return c.Store.SetSessionState(ctx, r.Key, "duplicate")
		}
	}
	if v, _ := c.Store.Get(ctx, "full-dir:"+s.Dir); v != "" && res.Class == classify.Unknown {
		res.Class = classify.Full
	}
	if err := c.Store.SetSessionClass(ctx, r.Key, string(res.Class), res.Repo); err != nil {
		return err
	}
	switch res.Class {
	case classify.Full:
		err = c.assign(ctx, s)
	default:
		if res.Class == classify.Unknown {
			subject := res.Repo
			if subject == "" {
				subject = s.Dir
			}
			_, _ = c.Store.AddNudge(ctx, "visibility", subject,
				fmt.Sprintf("I couldn't tell whether %s is public (%s). Its sessions are treated as findings-only until you decide. May its sessions be written up in full?", subject, res.Reason),
				[]string{"full detail", "findings only", "never read"}, map[string]string{"repo": res.Repo, "dir": s.Dir})
		}
		err = c.extractFindings(ctx, s, res)
	}
	if err != nil {
		return err
	}
	_ = c.Store.Set(ctx, "processed-msgs:"+r.Key, strconv.Itoa(total))
	_ = c.Store.Set(ctx, "processed-users:"+r.Key, strconv.Itoa(totalUsers))
	return c.Store.SetSessionState(ctx, r.Key, "processed")
}

// --- effort assignment and notes ------------------------------------------

type assignment struct {
	Effort      string   `json:"effort"`
	NewTitle    string   `json:"new_title"`
	NewSummary  string   `json:"new_summary"`
	Confidence  float64  `json:"confidence"`
	Summary     string   `json:"summary"`
	Tried       []string `json:"tried"`
	Commands    []string `json:"commands"`
	Errors      []string `json:"errors"`
	Outcome     string   `json:"outcome"`
	Finished    string   `json:"finished"`
	FinishedWhy string   `json:"finished_why"`
	Worth       int      `json:"worth"`
}

// Grouping happens in two steps, because one big "assign this session to
// one of these efforts" call made the local model pile unrelated sessions
// onto whichever effort it saw first:
//
//  1. describe: the model reads the session alone (no effort list, so no
//     pull towards existing efforts) and names each separate goal in it,
//     with factual notes per goal.
//  2. match: for each goal, one narrow question: is it the same goal as one
//     of the existing efforts, or none? A goal joins an effort only on a
//     confident match; otherwise it starts a new effort.

type goalNotes struct {
	Title       string   `json:"title"`
	Goal        string   `json:"goal"`
	Summary     string   `json:"summary"`
	Tried       []string `json:"tried"`
	Commands    []string `json:"commands"`
	Errors      []string `json:"errors"`
	Outcome     string   `json:"outcome"`
	Finished    string   `json:"finished"`
	FinishedWhy string   `json:"finished_why"`
	Worth       int      `json:"worth"`
}

type describeResult struct {
	Trivial bool        `json:"trivial"`
	Goals   []goalNotes `json:"goals"`
}

var strList = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}

var describeSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"trivial": map[string]any{"type": "boolean"},
		"goals": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":        map[string]any{"type": "string", "description": "readable headline with spaces, specific to this goal; never a slug"},
					"goal":         map[string]any{"type": "string", "description": "one sentence: what the user was trying to achieve"},
					"summary":      map[string]any{"type": "string"},
					"tried":        strList,
					"commands":     strList,
					"errors":       strList,
					"outcome":      map[string]any{"type": "string"},
					"finished":     map[string]any{"type": "string", "enum": []string{"yes", "no", "unsure"}},
					"finished_why": map[string]any{"type": "string"},
					"worth_why":    map[string]any{"type": "string", "description": "one sentence: why this rating"},
					"worth":        map[string]any{"type": "integer", "minimum": 1, "maximum": 5, "description": "how interesting this would be as a blog post"},
				},
				"required": []string{"title", "goal", "summary", "tried", "commands", "errors", "outcome", "finished", "finished_why", "worth_why", "worth"},
			},
		},
	},
	"required": []string{"trivial", "goals"},
}

const describeSystem = `You keep a tinkerer's lab notebook. You read one AI-assistant session and write down what was worked on in it.

A session often covers more than one thing: the user asks about a second, unrelated problem in the same conversation. List each separate GOAL on its own (a goal is one specific thing the user tried to achieve, e.g. "make the laptop's function keys default to F1-F12", "switch the display between iGPU and dGPU at runtime"). Do not merge unrelated goals into one; do not split one goal into steps.

Rules:
- Skip goals that are trivial: a quick factual question, a one-line lookup, a rename, chit-chat, a failed start. If nothing is left, set "trivial": true and return no goals.
- Routine job work (tickets, reviews) is trivial unless it is clearly an exploration worth writing about.
- title: a specific, readable headline for that goal (words with spaces, like a blog post title).
- goal: one sentence.
- Notes are facts only: summary (2-4 sentences, what happened), tried (approaches, including dead ends), commands (the important shell commands actually run, verbatim, at most 15), errors (key error messages, verbatim, shortened), outcome (where it ended: worked, failed, parked, and why).
- worth_why, then worth: how interesting this goal would be as (part of) a blog post about tinkering, 1-5. Judge what a reader would learn, not how much work it was. Be strict: most goals are 1-2.
  5: a real adventure with obstacles, dead ends and a payoff others would search for. Example: "Switching the laptop display between iGPU and dGPU at runtime without rebooting".
  4: a solid debugging story or how-to with a non-obvious cause or fix. Example: "Zed renders a black window because llama-server took all the VRAM".
  3: a small but genuinely surprising trick worth a short note. Example: "sudo can authenticate with a forwarded SSH agent key".
  2: routine maintenance, however long it took: updating flake inputs, fixing lint or deprecations, renaming, moving or updating a path, committing, cloning, changing a setting, fixing a commit message. Example: "Update the Obsidian vault path in the Nix config".
  1: nothing to tell: a question answered, a lookup, a decision not to do something.
- Never include secrets, tokens or passwords; replace them with <secret>.
- finished: "yes" if the goal was reached or explicitly given up in this session, "no" if work is clearly ongoing, "unsure" otherwise; explain in finished_why.`

type matchResult struct {
	Match      string  `json:"match"`
	Confidence float64 `json:"confidence"`
	Why        string  `json:"why"`
}

const matchSystem = `You decide whether a piece of tinkering belongs to an existing effort.

An effort is one piece of tinkering with ONE specific goal; it later becomes one blog post. A piece of work belongs to an effort only if it pursues the SAME goal: a reader of that effort's blog post would expect this work in it. Working in the same repository, on the same machine or with the same tools is NOT enough: "function keys default to F1-F12" and "switching the display between GPUs" are different efforts even though both are laptop tweaks in one dotfiles repo.

Answer with the effort's slug in "match", or "none" if no effort has the same goal. When in doubt, answer "none". confidence: 0..1.`

func (c *Collector) assign(ctx context.Context, s *session.Session) error {
	prompt := Digest(s, c.Cfg.LLM.ContextChars)
	if sh := c.shellDuring(ctx, s); sh != "" {
		prompt += "\n---\nShell commands typed by hand on the same machine meanwhile (may be unrelated):\n" + clip(sh, 6000)
	}
	var desc describeResult
	err := c.llm().JSON(ctx, c.Cfg.LLM.Model, describeSystem, prompt, describeSchema, &desc)
	if err != nil && strings.Contains(err.Error(), "invalid JSON") {
		// Usually a reply cut off on a long session: retry with less input.
		err = c.llm().JSON(ctx, c.Cfg.LLM.Model, describeSystem, Digest(s, c.Cfg.LLM.ContextChars/3), describeSchema, &desc)
	}
	if err != nil {
		return err
	}
	if desc.Trivial {
		return nil
	}
	for _, g := range desc.Goals {
		if strings.TrimSpace(g.Goal) == "" && strings.TrimSpace(g.Title) == "" {
			continue
		}
		a, err := c.match(ctx, g)
		if err != nil {
			return err
		}
		// Minor goals only add to an effort that exists; they never start one.
		if a.Effort == "" && g.Worth < minEffortWorth {
			continue
		}
		if a.Effort != "" && a.Confidence < minConfidence {
			_, err := c.Store.AddNudge(ctx, "assign", s.Key()+"#"+slugify(g.Title),
				fmt.Sprintf("In the session %q (%s, %s): does %q belong to the effort %q? (%.0f%% sure)", s.Title, s.Dir, s.End.Local().Format("Jan 2"), g.Title, a.Effort, a.Confidence*100),
				[]string{"yes", "new effort", "neither (trivial)"}, assignNudge{Session: s.Key(), Assignment: a})
			if err != nil {
				return err
			}
			continue
		}
		if err := c.applyAssignment(ctx, s.Key(), s.Title, s.End, a); err != nil {
			return err
		}
	}
	return nil
}

// assignNudge is the payload of an "assign" nudge.
type assignNudge struct {
	Session    string     `json:"session"`
	Assignment assignment `json:"assignment"`
}

// match finds the effort a goal belongs to (Effort "" for a new one).
func (c *Collector) match(ctx context.Context, g goalNotes) (assignment, error) {
	a := assignment{
		NewTitle: g.Title, NewSummary: g.Goal, Summary: g.Summary, Tried: g.Tried,
		Commands: g.Commands, Errors: g.Errors, Outcome: g.Outcome,
		Finished: g.Finished, FinishedWhy: g.FinishedWhy,
		Worth: g.Worth,
	}
	efforts, err := c.Store.Efforts(ctx, "open", "parked", "finished", "drafted")
	if err != nil || len(efforts) == 0 {
		return a, err
	}
	// The most recently active ones; a long tail only adds noise.
	if len(efforts) > 40 {
		efforts = efforts[:40]
	}
	slugs := []string{"none"}
	var eb strings.Builder
	for _, e := range efforts {
		slugs = append(slugs, e.Slug)
		fmt.Fprintf(&eb, "- %s: %s. Goal: %s\n", e.Slug, e.Title, e.Summary)
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"match":      map[string]any{"type": "string", "enum": slugs},
			"confidence": map[string]any{"type": "number"},
			"why":        map[string]any{"type": "string"},
		},
		"required": []string{"match", "confidence", "why"},
	}
	prompt := fmt.Sprintf("Work: %s\nGoal: %s\nWhat happened: %s\n\nExisting efforts:\n%s", g.Title, g.Goal, g.Summary, eb.String())
	var m matchResult
	if err := c.llm().JSON(ctx, c.Cfg.LLM.Model, matchSystem, prompt, schema, &m); err != nil {
		return a, err
	}
	if m.Match != "none" && hasEffort(efforts, m.Match) {
		a.Effort, a.Confidence = m.Match, m.Confidence
	}
	return a, nil
}

func hasEffort(es []store.Effort, slug string) bool {
	for _, e := range es {
		if e.Slug == slug {
			return true
		}
	}
	return false
}

func (c *Collector) applyAssignment(ctx context.Context, key, title string, at time.Time, a assignment) error {
	slug := a.Effort
	effortTitle := ""
	if slug == "" {
		a.NewTitle = readableTitle(a.NewTitle)
		var err error
		slug, err = c.uniqueSlug(ctx, a.NewTitle)
		if err != nil {
			return err
		}
		effortTitle = a.NewTitle
		if err := c.Store.CreateEffort(ctx, slug, a.NewTitle, a.NewSummary, a.Worth, at); err != nil {
			return err
		}
	} else if e, err := c.Store.Effort(ctx, slug); err == nil && e != nil {
		effortTitle = e.Title
	}
	if err := c.Store.LinkSession(ctx, slug, key, at); err != nil {
		return err
	}
	if err := c.Store.RaiseEffortWorth(ctx, slug, a.Worth); err != nil {
		return err
	}
	if title == "" {
		title = key
	}
	if err := c.notes().Append(ctx, slug, effortTitle, notes.Entry{
		When: at, Session: key, Title: title, Summary: a.Summary,
		Tried: a.Tried, Commands: a.Commands, Errors: a.Errors, Outcome: a.Outcome,
	}); err != nil {
		return err
	}
	switch a.Finished {
	case "yes":
		e, err := c.Store.Effort(ctx, slug)
		if err != nil || e == nil {
			return err
		}
		if e.Status == "open" || e.Status == "parked" {
			e.Status = "finished"
			if err := c.Store.UpdateEffort(ctx, e); err != nil {
				return err
			}
		}
	case "unsure":
		_, err := c.Store.AddNudge(ctx, "finished", slug,
			fmt.Sprintf("Is the effort %q finished? (%s)", effortTitle, a.FinishedWhy),
			[]string{"finished: draft it", "not yet", "parked", "abandoned"}, nil)
		return err
	}
	return nil
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 60 {
		s = strings.TrimRight(s[:60], "-")
	}
	if s == "" {
		s = "effort"
	}
	return s
}

func (c *Collector) uniqueSlug(ctx context.Context, title string) (string, error) {
	base := slugify(title)
	slug := base
	for i := 2; ; i++ {
		e, err := c.Store.Effort(ctx, slug)
		if err != nil {
			return "", err
		}
		if e == nil {
			return slug, nil
		}
		slug = fmt.Sprintf("%s-%d", base, i)
	}
}

// --- findings ---------------------------------------------------------------

type findingsResult struct {
	Findings []struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Worth int    `json:"worth"`
	} `json:"findings"`
}

var findingsSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"findings": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{"type": "string"},
					"body":  map[string]any{"type": "string"},
					"worth": map[string]any{"type": "integer", "minimum": 1, "maximum": 5},
				},
				"required": []string{"title", "body", "worth"},
			},
		},
	},
	"required": []string{"findings"},
}

const findingsSystem = `You read a work session from a private company repository. Nothing about the work itself may leave: no company, customer, product, repository, project, colleague, host, cluster, domain, IP address, path or ticket names, no code copied from it, no description of what the company is building.

Your job is to extract GENERAL technical lessons that any engineer could use, the kind of thing worth a short blog post: a surprising tool behaviour, a debugging technique, a gotcha in a public open-source project or language, a useful command.

Prefer one strong finding per session. A session often covers several unrelated questions, though; then list one finding per genuinely separate topic. Never split one lesson into several.

For each finding:
- title: a short, general title (e.g. "Helm hooks run before CRDs are installed").
- body: 1-3 short paragraphs: the lesson, then an INVENTED minimal example (made-up names like "example-app", "my-cluster", "foo.example.com"), then the fix or takeaway. Markdown allowed.
- worth: 1-5, how useful it is to other engineers: 5 = surprising and broadly useful, 3 = solid but niche, 1 = obvious or only meaningful inside this project.

Public open-source projects and tools (Kubernetes, Helm, Go, NixOS, systemd, ...) may be named. If the session holds nothing general and interesting, return an empty list.`

// minWorth: findings rated below it are kept (status "dropped") but not
// put to Mirza.
const minWorth = 3

func (c *Collector) extractFindings(ctx context.Context, s *session.Session, res classify.Result) error {
	var out findingsResult
	if err := c.llm().JSON(ctx, c.Cfg.LLM.FindingsModel, findingsSystem, Digest(s, c.Cfg.LLM.ContextChars), findingsSchema, &out); err != nil {
		return err
	}
	forbidden := identifiers(s, res)
	for _, f := range out.Findings {
		if strings.TrimSpace(f.Title) == "" || strings.TrimSpace(f.Body) == "" {
			continue
		}
		if hit := leaks(f.Title+"\n"+f.Body, forbidden); hit != "" {
			c.Log.Info("dropped finding that names private work", "session", s.Key(), "hit", hit)
			continue
		}
		if dup, err := c.duplicateFinding(ctx, f.Title, 0); err != nil {
			return err
		} else if dup != 0 {
			c.Log.Info("skipped duplicate finding", "title", f.Title, "of", dup)
			continue
		}
		status := "pending"
		if f.Worth < minWorth {
			status = "dropped"
		}
		if _, err := c.Store.AddFindingWorth(ctx, s.Key(), f.Title, f.Body, f.Worth, status); err != nil {
			return err
		}
	}
	return nil
}

// duplicateFinding returns the id of a kept finding whose title says the
// same thing (most of its words shared), ignoring the finding self.
func (c *Collector) duplicateFinding(ctx context.Context, title string, self int64) (int64, error) {
	for _, st := range []string{"pending", "approved", "drafted", "published"} {
		fs, err := c.Store.Findings(ctx, st)
		if err != nil {
			return 0, err
		}
		for _, f := range fs {
			if f.ID != self && similarTitles(f.Title, title) {
				return f.ID, nil
			}
		}
	}
	return 0, nil
}

var stopwords = map[string]bool{"a": true, "an": true, "the": true, "in": true, "on": true, "of": true, "for": true, "to": true, "with": true, "and": true, "or": true, "is": true, "are": true, "can": true, "via": true, "when": true, "your": true, "use": true, "using": true}

func titleWords(t string) map[string]bool {
	w := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.')
	}) {
		if !stopwords[f] && len(f) > 1 {
			w[f] = true
		}
	}
	return w
}

// similarTitles: at least 60% of the shorter title's words appear in the
// other.
func similarTitles(a, b string) bool {
	wa, wb := titleWords(a), titleWords(b)
	if len(wa) > len(wb) {
		wa, wb = wb, wa
	}
	if len(wa) < 2 {
		return false
	}
	shared := 0
	for w := range wa {
		if wb[w] {
			shared++
		}
	}
	return float64(shared)/float64(len(wa)) >= 0.6
}

// ReviewFindings replaces per-finding questions with one batched question,
// at most once a day, listing pending findings best first.
func (c *Collector) ReviewFindings(ctx context.Context) error {
	fs, err := c.Store.FindingsByWorth(ctx, "pending")
	if err != nil || len(fs) == 0 {
		return err
	}
	// Already asking (batch or one by one)?
	open, err := c.Store.OpenNudges(ctx)
	if err != nil {
		return err
	}
	for _, n := range open {
		if n.Kind == "findings" || n.Kind == "finding" {
			return nil
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d findings from private work wait for approval (best first). Approved ones become short finding posts.\n", len(fs))
	for i, f := range fs {
		if i == 15 {
			fmt.Fprintf(&b, "… and %d more (`chronicle findings`)\n", len(fs)-15)
			break
		}
		fmt.Fprintf(&b, "\n%d. [%d/5] %s", i+1, f.Worth, f.Title)
	}
	_, err = c.Store.AddNudge(ctx, "findings", "batch-"+time.Now().Format("2006-01-02"), b.String(),
		[]string{"review one by one", "approve all", "reject all", "later"}, nil)
	return err
}

func (c *Collector) applyFindingsBatch(ctx context.Context, ans string) error {
	fs, err := c.Store.FindingsByWorth(ctx, "pending")
	if err != nil {
		return err
	}
	switch {
	case strings.HasPrefix(ans, "approve"):
		for _, f := range fs {
			if err := c.approveFinding(ctx, f); err != nil {
				return err
			}
		}
	case strings.HasPrefix(ans, "reject"):
		for _, f := range fs {
			if err := c.Store.SetFinding(ctx, f.ID, "rejected", ""); err != nil {
				return err
			}
		}
	case strings.HasPrefix(ans, "review"):
		for _, f := range fs {
			if _, err := c.Store.AddNudge(ctx, "finding", fmt.Sprint(f.ID),
				fmt.Sprintf("Finding from private work [%d/5]: %q\n\n%s\n\nMay it be used for a finding post?", f.Worth, f.Title, f.Body),
				[]string{"approve", "reject", "later"}, nil); err != nil {
				return err
			}
		}
	}
	// "later": asked again tomorrow (new batch subject).
	return nil
}

func (c *Collector) approveFinding(ctx context.Context, f store.Finding) error {
	if err := c.notes().WriteFinding(ctx, f.ID, f.Title, f.Body); err != nil {
		return err
	}
	return c.Store.SetFinding(ctx, f.ID, "approved", "")
}

// RescoreFindings rates and deduplicates findings extracted before scores
// existed. Low-rated ones and duplicates are set aside (status "dropped"),
// never deleted: `chronicle findings dropped` lists them.
func (c *Collector) RescoreFindings(ctx context.Context) (kept, dropped int, err error) {
	fs, err := c.Store.Findings(ctx, "pending")
	if err != nil {
		return 0, 0, err
	}
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"worth": map[string]any{"type": "integer", "minimum": 1, "maximum": 5}},
		"required":   []string{"worth"},
	}
	const sys = `Rate how useful this technical lesson is to other engineers, 1-5: 5 = surprising and broadly useful, 3 = solid but niche, 1 = obvious or only meaningful inside one project.`
	for _, f := range fs {
		if err := ctx.Err(); err != nil {
			return kept, dropped, err
		}
		if dup, err := c.duplicateFinding(ctx, f.Title, f.ID); err != nil {
			return kept, dropped, err
		} else if dup != 0 && dup < f.ID {
			_ = c.Store.SetFinding(ctx, f.ID, "dropped", "")
			dropped++
			continue
		}
		w := f.Worth
		if w == 0 {
			var r struct {
				Worth int `json:"worth"`
			}
			if err := c.llm().JSON(ctx, c.Cfg.LLM.FindingsModel, sys, f.Title+"\n\n"+f.Body, schema, &r); err != nil {
				return kept, dropped, err
			}
			w = r.Worth
			_ = c.Store.SetFindingWorth(ctx, f.ID, w)
		}
		if w < minWorth {
			_ = c.Store.SetFinding(ctx, f.ID, "dropped", "")
			dropped++
		} else {
			kept++
		}
	}
	// Their old one-by-one questions give way to the batch.
	open, _ := c.Store.OpenNudges(ctx)
	for _, n := range open {
		if n.Kind == "finding" {
			_ = c.Store.MarkNudgeDone(ctx, n.ID)
		}
	}
	return kept, dropped, nil
}

var (
	hostRe = regexp.MustCompile(`\b[a-z0-9-]+(\.[a-z0-9-]+)*\.(io|com|net|org|cloud|internal|local|ts\.net|de|eu)\b`)
	ipRe   = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
)

// identifiers collects names a finding must not contain: the repository's
// owner and name, the directory's path components, and the hosts and IPs
// that appear in the session.
func identifiers(s *session.Session, res classify.Result) []string {
	set := map[string]bool{}
	add := func(v string) {
		v = strings.ToLower(strings.TrimSpace(v))
		if len(v) >= 4 && !generic[v] {
			set[v] = true
		}
	}
	for _, p := range strings.Split(res.Repo, "/") {
		add(p)
	}
	for _, p := range strings.Split(s.Dir, "/") {
		add(p)
	}
	for _, m := range s.Messages {
		for _, h := range hostRe.FindAllString(strings.ToLower(m.Text), -1) {
			if !publicHost(h) {
				add(h)
			}
		}
		for _, ip := range ipRe.FindAllString(m.Text, -1) {
			if a := net.ParseIP(ip); a != nil && !a.IsLoopback() && !a.IsUnspecified() {
				add(ip)
			}
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	return out
}

var generic = map[string]bool{"home": true, "mirza": true, "src": true, "personal": true, "scripts": true, "docs": true, "test": true, "main": true, "work": true, "code": true}

func publicHost(h string) bool {
	for _, p := range []string{"github.com", "example.com", "example.org", "golang.org", "go.dev", "kubernetes.io", "nixos.org", "k8s.io", "docker.io", "helm.sh", "anthropic.com", "googleapis.com", "gcr.io", "quay.io", "ghcr.io"} {
		if h == p || strings.HasSuffix(h, "."+p) {
			return true
		}
	}
	return false
}

func leaks(text string, forbidden []string) string {
	low := strings.ToLower(text)
	for _, f := range forbidden {
		if strings.Contains(low, f) {
			return f
		}
	}
	return ""
}

// --- answered nudges ---------------------------------------------------------

// ApplyAnswers acts on nudges Mirza has answered.
func (c *Collector) ApplyAnswers(ctx context.Context) error {
	ns, err := c.Store.AnsweredNudges(ctx)
	if err != nil {
		return err
	}
	for _, n := range ns {
		if err := c.applyAnswer(ctx, n); err != nil {
			if errors.Is(err, llm.ErrBusy) {
				return nil
			}
			c.Log.Error("applying answer", "nudge", n.ID, "err", err)
			continue
		}
		if err := c.Store.MarkNudgeDone(ctx, n.ID); err != nil {
			return err
		}
	}
	return nil
}

func (c *Collector) applyAnswer(ctx context.Context, n store.Nudge) error {
	ans := n.Answer
	switch n.Kind {
	case "assign":
		var p assignNudge
		if err := json.Unmarshal(n.Payload, &p); err != nil || p.Session == "" {
			// Older nudges carried the assignment itself, keyed by session.
			p = assignNudge{Session: n.Subject}
			if err := json.Unmarshal(n.Payload, &p.Assignment); err != nil {
				return err
			}
		}
		a := p.Assignment
		s, err := c.Store.Session(ctx, p.Session)
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(ans, "yes"):
			return c.applyAssignment(ctx, p.Session, s.Title, s.End, a)
		case strings.HasPrefix(ans, "new"):
			a.Effort = ""
			if a.NewTitle == "" {
				a.NewTitle = s.Title
			}
			return c.applyAssignment(ctx, p.Session, s.Title, s.End, a)
		}
		return nil
	case "finished", "quiet":
		e, err := c.Store.Effort(ctx, n.Subject)
		if err != nil || e == nil {
			return err
		}
		switch {
		case strings.HasPrefix(ans, "finished"):
			e.Status = "finished"
			if err := c.Store.UpdateEffort(ctx, e); err != nil {
				return err
			}
			// Asked for explicitly: draft regardless of the cap.
			_, err := c.DraftEffort(ctx, e.Slug, true)
			return err
		case strings.HasPrefix(ans, "parked"):
			e.Status, e.AskAfter = "parked", time.Now().Add(c.Cfg.ParkFor.Duration)
		case strings.HasPrefix(ans, "abandoned"):
			e.Status = "abandoned"
		default: // not yet
			e.Status = "open"
		}
		return c.Store.UpdateEffort(ctx, e)
	case "finding":
		var id int64
		fmt.Sscan(n.Subject, &id)
		f, err := c.Store.Finding(ctx, id)
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(ans, "approve"):
			return c.approveFinding(ctx, *f)
		case strings.HasPrefix(ans, "reject"):
			return c.Store.SetFinding(ctx, id, "rejected", "")
		}
		return nil // later: stays pending for the next batch
	case "findings":
		return c.applyFindingsBatch(ctx, ans)
	case "draft?":
		e, err := c.Store.Effort(ctx, n.Subject)
		if err != nil || e == nil {
			return err
		}
		if strings.HasPrefix(ans, "draft") {
			_, err := c.DraftEffort(ctx, e.Slug, true)
			return err
		}
		e.Status = "closed"
		return c.Store.UpdateEffort(ctx, e)
	case "visibility":
		var p struct{ Repo, Dir string }
		_ = json.Unmarshal(n.Payload, &p)
		switch {
		case strings.HasPrefix(ans, "full"):
			if p.Repo != "" {
				return c.Store.SetVisibility(ctx, p.Repo, "public")
			}
			return c.Store.Set(ctx, "full-dir:"+p.Dir, "1")
		case strings.HasPrefix(ans, "never"):
			return c.Store.Set(ctx, "deny-dir:"+p.Dir, "1")
		}
		if p.Repo != "" {
			return c.Store.SetVisibility(ctx, p.Repo, "private")
		}
		return nil
	case "scan":
		return c.applyScanAnswer(ctx, n)
	}
	return nil
}

// --- quiet efforts -----------------------------------------------------------

// CheckQuiet raises a nudge for efforts with no activity for QuietAfter, and
// for parked efforts whose waiting time is over.
func (c *Collector) CheckQuiet(ctx context.Context) error {
	es, err := c.Store.Efforts(ctx, "open", "parked")
	if err != nil {
		return err
	}
	now := time.Now()
	for _, e := range es {
		quiet := e.Status == "open" && now.Sub(e.LastActive) > c.Cfg.QuietAfter.Duration
		due := e.Status == "parked" && now.After(e.AskAfter)
		if !quiet && !due {
			continue
		}
		if _, err := c.Store.AddNudge(ctx, "quiet", e.Slug,
			fmt.Sprintf("The effort %q has been quiet since %s. What is its state?", e.Title, e.LastActive.Format("Jan 2")),
			[]string{"finished: draft it", "parked", "abandoned"}, nil); err != nil {
			return err
		}
	}
	return nil
}

// readableTitle turns a slug-like title ("dynamic-mux-switching"), which
// models sometimes return, into words ("Dynamic mux switching").
func readableTitle(t string) string {
	t = strings.TrimSpace(t)
	if t == "" || strings.Contains(t, " ") {
		return t
	}
	words := strings.FieldsFunc(t, func(r rune) bool { return r == '-' || r == '_' })
	if len(words) < 2 {
		return t
	}
	s := strings.Join(words, " ")
	return strings.ToUpper(s[:1]) + s[1:]
}
