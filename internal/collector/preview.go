package collector

import (
	"context"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Previews: each open draft PR is built with Quartz into PreviewDir/pr-<n>/,
// which a web server publishes at PreviewURL/pr-<n>/. A preview is rebuilt
// whenever the PR's head changes and removed once the PR is closed.

const quartzRepo = "https://github.com/jackyzha0/quartz.git"

// Previews builds missing or outdated previews and removes stale ones.
func (c *Collector) Previews(ctx context.Context) error {
	if c.Cfg.PreviewDir == "" {
		return nil
	}
	prs, err := c.openDraftPRs(ctx)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, p := range prs {
		info, err := c.prInfo(ctx, p.url)
		if err != nil || info.State != "OPEN" {
			continue
		}
		n := prNumber(p.url)
		if n == 0 {
			continue
		}
		dir := fmt.Sprintf("pr-%d", n)
		keep[dir] = true
		built, _ := c.Store.Get(ctx, "preview:"+p.slug)
		if built == info.HeadRefOid && exists(filepath.Join(c.Cfg.PreviewDir, dir, "index.html")) {
			continue
		}
		if _, err := c.buildPreview(ctx, p.slug, p.url, info); err != nil {
			c.Log.Error("preview", "slug", p.slug, "err", err)
		}
	}
	// Previews of closed PRs.
	entries, _ := os.ReadDir(c.Cfg.PreviewDir)
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "pr-") && !keep[e.Name()] {
			_ = os.RemoveAll(filepath.Join(c.Cfg.PreviewDir, e.Name()))
		}
	}
	return c.writePreviewIndex(ctx)
}

// Preview (re)builds one draft's preview now and returns its URL.
func (c *Collector) Preview(ctx context.Context, slug string) (string, error) {
	if c.Cfg.PreviewDir == "" {
		return "", fmt.Errorf("previews are off (set previewDir and previewURL)")
	}
	url := c.prURL(ctx, slug)
	if url == "" {
		return "", fmt.Errorf("no open draft PR for %q", slug)
	}
	info, err := c.prInfo(ctx, url)
	if err != nil {
		return "", err
	}
	u, err := c.buildPreview(ctx, slug, url, info)
	if err == nil {
		err = c.writePreviewIndex(ctx)
	}
	return u, err
}

func prNumber(url string) int {
	i := strings.LastIndex(url, "/")
	n, _ := strconv.Atoi(url[i+1:])
	return n
}

func (c *Collector) buildPreview(ctx context.Context, slug, url string, info *prInfo) (string, error) {
	quartz, err := c.ensureQuartz(ctx)
	if err != nil {
		return "", err
	}
	n := prNumber(url)
	name := fmt.Sprintf("pr-%d", n)
	repo := c.Cfg.BlogRepo
	if err := run(ctx, repo, "git", "fetch", "-q", "origin", info.HeadRefName); err != nil {
		return "", err
	}
	// The PR's files, without a checkout.
	src := filepath.Join(c.Cfg.StateDir, "preview-src", name)
	_ = os.RemoveAll(src)
	if err := os.MkdirAll(src, 0o700); err != nil {
		return "", err
	}
	archive := exec.CommandContext(ctx, "sh", "-c", `git -C "$1" archive "$2" | tar -x -C "$3"`, "sh", repo, info.HeadRefOid, src)
	if out, err := archive.CombinedOutput(); err != nil {
		return "", fmt.Errorf("export %s: %w: %s", info.HeadRefName, err, out)
	}
	// The site's own config, served under the preview's address.
	base := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSuffix(c.Cfg.PreviewURL, "/"), "https://"), "http://") + "/" + name
	extends := "default"
	if exists(filepath.Join(src, "quartz.config.yaml")) {
		extends = "./quartz.config.yaml"
	}
	cfgPath := filepath.Join(src, "preview.config.yaml")
	cfgYAML := fmt.Sprintf("extends: %s\nconfiguration:\n  baseUrl: %s\n  pageTitleSuffix: \" (preview #%d)\"\n", extends, base, n)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		return "", err
	}
	tmp := filepath.Join(c.Cfg.PreviewDir, "."+name+".tmp")
	_ = os.RemoveAll(tmp)
	for _, args := range [][]string{
		{"npx", "quartz", "plugin", "install", "--config", cfgPath},
		{"npx", "quartz", "build", "--config", cfgPath, "--directory", filepath.Join(src, "content"), "--output", tmp},
	} {
		if err := run(ctx, quartz, args[0], args[1:]...); err != nil {
			return "", err
		}
	}
	final := filepath.Join(c.Cfg.PreviewDir, name)
	_ = os.RemoveAll(final)
	if err := os.Rename(tmp, final); err != nil {
		return "", err
	}
	_ = os.RemoveAll(src)
	if err := c.Store.Set(ctx, "preview:"+slug, info.HeadRefOid); err != nil {
		return "", err
	}

	page := strings.TrimSuffix(c.Cfg.PreviewURL, "/") + "/" + name + "/"
	if path, _ := c.Store.Get(ctx, "draftpath:"+slug); path != "" {
		page += quartzSlug(strings.TrimPrefix(path, "content/"))
	}
	_ = c.Store.Set(ctx, "preview-url:"+slug, page)
	if done, _ := c.Store.Get(ctx, "preview-commented:"+slug); done != strconv.Itoa(n) {
		body := fmt.Sprintf("Preview (tailnet only): %s\n\nRebuilt by chronicle whenever this branch changes.", page)
		gh := exec.CommandContext(ctx, "gh", "pr", "comment", url, "--body", body)
		gh.Dir = repo
		if out, err := gh.CombinedOutput(); err != nil {
			c.Log.Warn("preview comment", "err", string(out))
		} else {
			_ = c.Store.Set(ctx, "preview-commented:"+slug, strconv.Itoa(n))
		}
	}
	return page, nil
}

var slugSep = regexp.MustCompile(`[\s_]+`)

// quartzSlug approximates Quartz 5's URL for a content path: lowercased,
// spaces as hyphens, no .md.
func quartzSlug(p string) string {
	p = strings.TrimSuffix(p, ".md")
	return strings.ToLower(slugSep.ReplaceAllString(p, "-"))
}

// ensureQuartz keeps a Quartz 5 checkout with its dependencies in the state
// directory, at the newest 5.x release (checked once a day).
func (c *Collector) ensureQuartz(ctx context.Context) (string, error) {
	dir := filepath.Join(c.Cfg.StateDir, "quartz")
	have, _ := c.Store.Get(ctx, "quartz-version")
	checked, _ := c.Store.Get(ctx, "quartz-checked")
	t, _ := time.Parse(time.RFC3339, checked)
	if have != "" && exists(filepath.Join(dir, "node_modules")) && time.Since(t) < 24*time.Hour {
		return dir, nil
	}
	want, err := latestQuartz(ctx)
	if err != nil {
		if have != "" && exists(filepath.Join(dir, "node_modules")) {
			return dir, nil // offline: keep the one we have
		}
		return "", err
	}
	_ = c.Store.Set(ctx, "quartz-checked", time.Now().Format(time.RFC3339))
	if want == have && exists(filepath.Join(dir, "node_modules")) {
		return dir, nil
	}
	tmp := dir + ".new"
	_ = os.RemoveAll(tmp)
	if err := run(ctx, c.Cfg.StateDir, "git", "clone", "-q", "--depth", "1", "--branch", want, quartzRepo, tmp); err != nil {
		return "", err
	}
	if err := run(ctx, tmp, "npm", "ci", "--no-audit", "--no-fund"); err != nil {
		return "", err
	}
	_ = os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	_ = c.Store.Set(ctx, "quartz-version", want)
	return dir, nil
}

func latestQuartz(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "ls-remote", "--tags", "--refs", quartzRepo, "v5.*").Output()
	if err != nil {
		return "", fmt.Errorf("listing Quartz releases: %w", err)
	}
	var tags []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if i := strings.Index(l, "refs/tags/"); i >= 0 {
			tag := l[i+len("refs/tags/"):]
			if regexp.MustCompile(`^v5\.\d+\.\d+$`).MatchString(tag) {
				tags = append(tags, tag)
			}
		}
	}
	if len(tags) == 0 {
		return "", fmt.Errorf("no Quartz 5 release found")
	}
	sort.Slice(tags, func(i, j int) bool { return versionLess(tags[i], tags[j]) })
	return tags[len(tags)-1], nil
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}

// writePreviewIndex lists the current previews at PreviewURL/.
func (c *Collector) writePreviewIndex(ctx context.Context) error {
	var b strings.Builder
	b.WriteString("<!doctype html><meta charset=utf-8><meta name=viewport content=\"width=device-width\"><title>Blog previews</title>" +
		"<style>body{font:16px system-ui;max-width:40rem;margin:2rem auto;padding:0 1rem}li{margin:.5rem 0}</style><h1>Draft previews</h1><ul>")
	prs, _ := c.openDraftPRs(ctx)
	count := 0
	for _, p := range prs {
		n := prNumber(p.url)
		if !exists(filepath.Join(c.Cfg.PreviewDir, fmt.Sprintf("pr-%d", n), "index.html")) {
			continue
		}
		page, _ := c.Store.Get(ctx, "preview-url:"+p.slug)
		title, _ := c.Store.Get(ctx, "drafttitle:"+p.slug)
		if title == "" {
			title = p.slug
		}
		fmt.Fprintf(&b, "<li><a href=\"%s\">%s</a> · <a href=\"%s\">PR #%d</a></li>", html.EscapeString(page), html.EscapeString(title), html.EscapeString(p.url), n)
		count++
	}
	if count == 0 {
		b.WriteString("<li>No open drafts.</li>")
	}
	b.WriteString("</ul>")
	return os.WriteFile(filepath.Join(c.Cfg.PreviewDir, "index.html"), []byte(b.String()), 0o644)
}
