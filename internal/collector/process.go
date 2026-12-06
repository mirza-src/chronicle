package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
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

func (c *Collector) llm() *llm.Client {
	return &llm.Client{
		BaseURL:           c.Cfg.LLM.BaseURL,
		RunningURL:        c.Cfg.LLM.RunningURL,
		OwnModels:         []string{c.Cfg.LLM.Model, c.Cfg.LLM.FindingsModel},
		MaxForeignVRAMMiB: c.Cfg.LLM.MaxForeignVRAMMiB,
	}
}

func (c *Collector) classifier() *classify.Classifier {
	return &classify.Classifier{Cache: c.Store, OwnAccounts: c.Cfg.OwnAccounts}
}

func (c *Collector) notes() notes.Repo { return notes.Repo{Dir: c.Cfg.NotesRepo} }

// ProcessSettled handles sessions that have been quiet for the settle time.
// It stops early (without error) when the GPU is busy.
func (c *Collector) ProcessSettled(ctx context.Context, limit int) (int, error) {
	rows, err := c.Store.SettledSessions(ctx, time.Now().Add(-c.Cfg.Settle.Duration), limit)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		err := c.processSession(ctx, r)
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

func (c *Collector) processSession(ctx context.Context, r store.SessionRow) error {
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
}

type assignResult struct {
	Trivial     bool         `json:"trivial"`
	Assignments []assignment `json:"assignments"`
}

var assignSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"trivial": map[string]any{"type": "boolean"},
		"assignments": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"effort":       map[string]any{"type": "string"},
					"new_title":    map[string]any{"type": "string", "description": "readable title with spaces, like a blog post title; never a slug"},
					"new_summary":  map[string]any{"type": "string"},
					"confidence":   map[string]any{"type": "number"},
					"summary":      map[string]any{"type": "string"},
					"tried":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"commands":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"errors":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"outcome":      map[string]any{"type": "string"},
					"finished":     map[string]any{"type": "string", "enum": []string{"yes", "no", "unsure"}},
					"finished_why": map[string]any{"type": "string"},
				},
				"required": []string{"effort", "new_title", "new_summary", "confidence", "summary", "tried", "commands", "errors", "outcome", "finished", "finished_why"},
			},
		},
	},
	"required": []string{"trivial", "assignments"},
}

const assignSystem = `You keep a tinkerer's lab notebook. You read one AI-assistant session and decide which ongoing "efforts" it belongs to, then write factual notes for each.

An effort is one piece of tinkering with a single goal (e.g. "Getting OpenStack running on NixOS", "Secure Boot with TPM unlock on legion"). It can span many sessions. A session may touch several efforts, exactly one, or none.

Rules:
- Match by what the work is about, not by directory. Assign to an existing effort ONLY if this session works toward that same specific goal. Many sessions happen in the same repository (e.g. a dotfiles repo) but are unrelated: a keyboard tweak and a GPU driver setup are different efforts even in the same repo. When the goal differs, propose a new effort.
- Small, self-contained fixes that took one short session and are not interesting to read about (renaming, a one-line config change) are trivial.
- For an existing effort set "effort" to its slug and leave new_title/new_summary empty. For a new effort set "effort" to "" and fill new_title (short, specific, like a blog post title) and new_summary (one sentence goal).
- "trivial": true (and no assignments) for sessions with no real tinkering: a quick question, a one-line lookup, chit-chat, a failed start.
- Work done at the user's job that is not tinkering (routine tickets, reviews) also counts as trivial unless it is clearly an exploration worth writing about.
- confidence: 0..1 how sure you are this session belongs to that effort.
- Notes are facts only: summary (2-4 sentences, what happened), tried (approaches, including dead ends), commands (the important shell commands actually run, verbatim, at most 15), errors (key error messages, verbatim, shortened), outcome (where it ended: worked, failed, parked, and why).
- Never include secrets, tokens or passwords; replace them with <secret>.
- finished: "yes" if the effort's goal was reached or explicitly given up in this session, "no" if work is clearly ongoing, "unsure" otherwise; explain in finished_why.`

func (c *Collector) assign(ctx context.Context, s *session.Session) error {
	open, err := c.Store.Efforts(ctx, "open", "parked", "finished")
	if err != nil {
		return err
	}
	var eb strings.Builder
	if len(open) == 0 {
		eb.WriteString("(none yet)\n")
	}
	for _, e := range open {
		fmt.Fprintf(&eb, "- slug: %s | title: %s | goal: %s | last active: %s\n", e.Slug, e.Title, e.Summary, e.LastActive.Format("2006-01-02"))
	}
	prompt := "Existing efforts:\n" + eb.String() + "\n---\n" + Digest(s, c.Cfg.LLM.ContextChars)
	if sh := c.shellDuring(ctx, s); sh != "" {
		prompt += "\n---\nShell commands typed by hand on the same machine meanwhile (may be unrelated):\n" + clip(sh, 6000)
	}
	var res assignResult
	err = c.llm().JSON(ctx, c.Cfg.LLM.Model, assignSystem, prompt, assignSchema, &res)
	if err != nil && strings.Contains(err.Error(), "invalid JSON") {
		// Usually a reply cut off on a long session: retry with less input.
		prompt = "Existing efforts:\n" + eb.String() + "\n---\n" + Digest(s, c.Cfg.LLM.ContextChars/3)
		err = c.llm().JSON(ctx, c.Cfg.LLM.Model, assignSystem, prompt, assignSchema, &res)
	}
	if err != nil {
		return err
	}
	if res.Trivial {
		return nil
	}
	for _, a := range res.Assignments {
		if a.Effort != "" && !hasEffort(open, a.Effort) {
			// The model invented a slug; treat it as a new effort.
			if a.NewTitle == "" {
				a.NewTitle = a.Effort
			}
			a.Effort = ""
		}
		if a.Effort != "" && a.Confidence < minConfidence {
			_, err := c.Store.AddNudge(ctx, "assign", s.Key(),
				fmt.Sprintf("Does the session %q (%s, %s) belong to the effort %q? (%.0f%% sure)", s.Title, s.Dir, s.End.Local().Format("Jan 2"), a.Effort, a.Confidence*100),
				[]string{"yes", "new effort", "neither (trivial)"}, a)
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
		if err := c.Store.CreateEffort(ctx, slug, a.NewTitle, a.NewSummary, at); err != nil {
			return err
		}
	} else if e, err := c.Store.Effort(ctx, slug); err == nil && e != nil {
		effortTitle = e.Title
	}
	if err := c.Store.LinkSession(ctx, slug, key, at); err != nil {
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
				},
				"required": []string{"title", "body"},
			},
		},
	},
	"required": []string{"findings"},
}

const findingsSystem = `You read a work session from a private company repository. Nothing about the work itself may leave: no company, customer, product, repository, project, colleague, host, cluster, domain, IP address, path or ticket names, no code copied from it, no description of what the company is building.

Your job is to extract at most 3 GENERAL technical lessons that any engineer could use, the kind of thing worth a short blog post: a surprising tool behaviour, a debugging technique, a gotcha in a public open-source project or language, a useful command.

For each finding:
- title: a short, general title (e.g. "Helm hooks run before CRDs are installed").
- body: 1-3 short paragraphs: the lesson, then an INVENTED minimal example (made-up names like "example-app", "my-cluster", "foo.example.com"), then the fix or takeaway. Markdown allowed.

Public open-source projects and tools (Kubernetes, Helm, Go, NixOS, systemd, ...) may be named. If the session holds nothing general and interesting, return an empty list. When in doubt, leave it out.`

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
		id, err := c.Store.AddFinding(ctx, s.Key(), f.Title, f.Body)
		if err != nil {
			return err
		}
		if _, err := c.Store.AddNudge(ctx, "finding", fmt.Sprint(id),
			fmt.Sprintf("New finding from private work: %q\n\n%s\n\nMay it be used for a finding post?", f.Title, f.Body),
			[]string{"approve", "reject"}, nil); err != nil {
			return err
		}
	}
	return nil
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
		var a assignment
		if err := json.Unmarshal(n.Payload, &a); err != nil {
			return err
		}
		s, err := c.Store.Session(ctx, n.Subject)
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(ans, "yes"):
			return c.applyAssignment(ctx, n.Subject, s.Title, s.End, a)
		case strings.HasPrefix(ans, "new"):
			a.Effort = ""
			if a.NewTitle == "" {
				a.NewTitle = s.Title
			}
			return c.applyAssignment(ctx, n.Subject, s.Title, s.End, a)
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
		if !strings.HasPrefix(ans, "approve") {
			return c.Store.SetFinding(ctx, id, "rejected", "")
		}
		if err := c.notes().WriteFinding(ctx, id, f.Title, f.Body); err != nil {
			return err
		}
		return c.Store.SetFinding(ctx, id, "approved", "")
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
