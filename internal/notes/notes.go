// Package notes keeps the private effort-notes repository: one Markdown
// file per effort, extended after every session, one commit per session.
package notes

import (
	"context"
	"fmt"
	"github.com/mirza-src/chronicle/internal/gitx"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Repo struct{ Dir string }

// Entry is what one session added to an effort.
type Entry struct {
	When     time.Time
	Session  string // session key
	Title    string
	Summary  string
	Tried    []string
	Commands []string
	Errors   []string
	Outcome  string
}

// Init makes sure the repository exists.
func (r Repo) Init(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(r.Dir, ".git")); err == nil {
		return nil
	}
	if _, err := gitx.Init(r.Dir); err != nil {
		return err
	}
	readme := "# Tinkering notes\n\nPrivate effort notes kept by chronicle. One file per effort in efforts/, approved findings in findings/.\n"
	if err := os.WriteFile(filepath.Join(r.Dir, "README.md"), []byte(readme), 0o644); err != nil {
		return err
	}
	return r.commit(ctx, "init", "README.md")
}

func (r Repo) EffortPath(slug string) string {
	return filepath.Join(r.Dir, "efforts", slug+".md")
}

// Append adds an entry to an effort's notes (creating the file) and commits
// it dated to the session. Entries stay in date order, whatever order
// sessions are processed in.
func (r Repo) Append(ctx context.Context, slug, title string, e Entry) error {
	path := r.EffortPath(slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## %s · %s\n\n", e.When.Local().Format("2006-01-02 15:04"), oneLine(e.Title))
	fmt.Fprintf(&b, "Session: `%s`\n\n", e.Session)
	if e.Summary != "" {
		fmt.Fprintf(&b, "%s\n\n", e.Summary)
	}
	list(&b, "Tried", e.Tried)
	if len(e.Commands) > 0 {
		b.WriteString("Commands:\n\n```sh\n")
		for _, c := range e.Commands {
			b.WriteString(c + "\n")
		}
		b.WriteString("```\n\n")
	}
	list(&b, "Errors", e.Errors)
	if e.Outcome != "" {
		fmt.Fprintf(&b, "Outcome: %s\n", e.Outcome)
	}
	entry := strings.TrimRight(b.String(), "\n") + "\n"

	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	header, sections := splitSections(string(old))
	if header == "" {
		header = fmt.Sprintf("---\ntitle: %q\neffort: %s\n---\n\n# %s\n", title, slug, title)
	}
	sections = append(sections, entry)
	// "## 2006-01-02 15:04 · ..." sorts by date as text.
	sort.SliceStable(sections, func(i, j int) bool { return sections[i] < sections[j] })
	out := strings.TrimRight(header, "\n") + "\n"
	for _, s := range sections {
		out += "\n" + s
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		return err
	}
	rel, _ := filepath.Rel(r.Dir, path)
	repo, err := gitx.Init(r.Dir)
	if err != nil {
		return err
	}
	return gitx.CommitPathsAt(repo, fmt.Sprintf("notes(%s): %s", slug, oneLine(e.Title)), e.When, rel)
}

// splitSections splits a notes file into its header and its "## " entries.
func splitSections(s string) (string, []string) {
	parts := strings.Split(s, "\n## ")
	header := parts[0]
	if strings.HasPrefix(header, "## ") { // no header at all
		parts[0] = strings.TrimPrefix(header, "## ")
		header = ""
		parts = append([]string{""}, parts...)
	}
	var sections []string
	for _, p := range parts[1:] {
		sections = append(sections, "## "+strings.TrimRight(p, "\n")+"\n")
	}
	return header, sections
}

// Read returns an effort's notes.
func (r Repo) Read(slug string) (string, error) {
	b, err := os.ReadFile(r.EffortPath(slug))
	return string(b), err
}

// WriteFinding stores an approved finding and commits it.
func (r Repo) WriteFinding(ctx context.Context, id int64, title, body string) error {
	rel := filepath.Join("findings", fmt.Sprintf("%04d.md", id))
	path := filepath.Join(r.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte("# "+title+"\n\n"+body+"\n"), 0o644); err != nil {
		return err
	}
	return r.commit(ctx, fmt.Sprintf("finding(%d): %s", id, oneLine(title)), rel)
}

func list(b *strings.Builder, label string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "%s:\n\n", label)
	for _, it := range items {
		fmt.Fprintf(b, "- %s\n", oneLine(it))
	}
	b.WriteString("\n")
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func (r Repo) commit(_ context.Context, msg string, paths ...string) error {
	repo, err := gitx.Init(r.Dir)
	if err != nil {
		return err
	}
	return gitx.CommitPaths(repo, msg, paths...)
}

// CommitRemoved commits the removal of files already deleted from disk.
func (r Repo) CommitRemoved(ctx context.Context, msg string, paths ...string) error {
	return r.commit(ctx, msg, paths...)
}
