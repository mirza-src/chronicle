// Package notes keeps the private effort-notes repository: one Markdown
// file per effort, extended after every session, one commit per session.
package notes

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		return err
	}
	if err := r.git(ctx, "init", "-q", "-b", "main"); err != nil {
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

// Append adds an entry to an effort's notes (creating the file) and commits.
func (r Repo) Append(ctx context.Context, slug, title string, e Entry) error {
	path := r.EffortPath(slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	if _, err := os.Stat(path); os.IsNotExist(err) {
		fmt.Fprintf(&b, "---\ntitle: %q\neffort: %s\ncreated: %s\n---\n\n# %s\n", title, slug, e.When.Format("2006-01-02"), title)
	}
	fmt.Fprintf(&b, "\n## %s · %s\n\n", e.When.Local().Format("2006-01-02 15:04"), oneLine(e.Title))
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
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	rel, _ := filepath.Rel(r.Dir, path)
	return r.commit(ctx, fmt.Sprintf("notes(%s): %s", slug, oneLine(e.Title)), rel)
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

func (r Repo) commit(ctx context.Context, msg string, paths ...string) error {
	if err := r.git(ctx, append([]string{"add", "--"}, paths...)...); err != nil {
		return err
	}
	if err := r.git(ctx, "commit", "-q", "-m", msg); err != nil {
		return err
	}
	// Push when a remote is configured; failures (offline) are retried by
	// the next commit's push.
	if out, _ := exec.CommandContext(ctx, "git", "-C", r.Dir, "remote").Output(); len(strings.TrimSpace(string(out))) > 0 {
		_ = r.git(ctx, "push", "-q")
	}
	return nil
}

func (r Repo) git(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.Dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return nil
}
