// Package ghub talks to GitHub through its API (go-github), with the token
// gh already stores, so chronicle needs neither the gh CLI nor git
// credentials of its own.
package ghub

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/zalando/go-keyring"
)

// Token finds a GitHub token: $GH_TOKEN, $GITHUB_TOKEN, then the one gh
// keeps in the system keyring (service "gh:github.com"), then gh's
// hosts.yml when it stores the token in plain text.
func Token() (string, error) {
	for _, env := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if t := os.Getenv(env); t != "" {
			return t, nil
		}
	}
	user, plain := ghHosts()
	for _, u := range []string{user, ""} {
		if t, err := keyring.Get("gh:github.com", u); err == nil && t != "" {
			return t, nil
		}
	}
	if plain != "" {
		return plain, nil
	}
	return "", errors.New("no GitHub token: log in with `gh auth login`, or set GH_TOKEN")
}

// ghHosts reads the github.com user (and a plain-text token, if any) from
// gh's hosts.yml without a YAML library: the file is a tiny fixed shape.
func ghHosts() (user, token string) {
	dir := os.Getenv("GH_CONFIG_DIR")
	if dir == "" {
		cfg, err := os.UserConfigDir()
		if err != nil {
			return "", ""
		}
		dir = filepath.Join(cfg, "gh")
	}
	f, err := os.Open(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		return "", ""
	}
	defer f.Close()
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, " ") {
			in = strings.TrimSuffix(strings.TrimSpace(line), ":") == "github.com"
			continue
		}
		if !in {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "user":
			user = v
		case "oauth_token":
			token = v
		}
	}
	return user, token
}

// Client wraps go-github for the calls chronicle makes.
type Client struct {
	gh    *github.Client
	Token string
}

func New() (*Client, error) {
	tok, err := Token()
	if err != nil {
		return nil, err
	}
	gh, err := github.NewClient(github.WithAuthToken(tok), github.WithTimeout(30*time.Second))
	if err != nil {
		return nil, err
	}
	return &Client{gh: gh, Token: tok}, nil
}

// Visibility returns "public", "private", or "" when it can't tell. A
// repository the token can't see (404) counts as private.
func (c *Client) Visibility(ctx context.Context, owner, repo string) string {
	r, resp, err := c.gh.Repositories.Get(ctx, owner, repo)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return "private"
		}
		return ""
	}
	switch r.GetVisibility() {
	case "public":
		return "public"
	case "private", "internal":
		return "private"
	}
	if r.GetPrivate() {
		return "private"
	}
	return "public"
}

// PR is the part of a pull request chronicle uses.
type PR struct {
	Number  int
	URL     string
	State   string // OPEN, CLOSED, MERGED
	Base    string
	Head    string
	HeadSHA string
}

var prURLRe = regexp.MustCompile(`github\.com/([^/]+)/([^/]+)/pull/(\d+)`)

// ParsePRURL splits a pull request URL.
func ParsePRURL(url string) (owner, repo string, number int, err error) {
	m := prURLRe.FindStringSubmatch(url)
	if m == nil {
		return "", "", 0, fmt.Errorf("not a pull request URL: %s", url)
	}
	n, _ := strconv.Atoi(m[3])
	return m[1], m[2], n, nil
}

func (c *Client) PR(ctx context.Context, url string) (*PR, error) {
	owner, repo, n, err := ParsePRURL(url)
	if err != nil {
		return nil, err
	}
	p, _, err := c.gh.PullRequests.Get(ctx, owner, repo, n)
	if err != nil {
		return nil, err
	}
	state := strings.ToUpper(p.GetState())
	if p.GetMerged() || p.MergedAt != nil {
		state = "MERGED"
	}
	return &PR{
		Number: n, URL: p.GetHTMLURL(), State: state,
		Base: p.GetBase().GetRef(), Head: p.GetHead().GetRef(), HeadSHA: p.GetHead().GetSHA(),
	}, nil
}

// CreatePR opens a pull request and returns its URL.
func (c *Client) CreatePR(ctx context.Context, owner, repo, base, head, title, body string) (string, error) {
	p, _, err := c.gh.PullRequests.Create(ctx, owner, repo, github.CreatePullRequest{
		Title: &title, Head: head, Base: base, Body: &body,
	})
	if err != nil {
		return "", err
	}
	return p.GetHTMLURL(), nil
}

// EditPR changes a pull request's base branch, title and body.
func (c *Client) EditPR(ctx context.Context, url, base, title, body string) error {
	owner, repo, n, err := ParsePRURL(url)
	if err != nil {
		return err
	}
	_, _, err = c.gh.PullRequests.Edit(ctx, owner, repo, n, &github.PullRequest{
		Title: &title, Body: &body, Base: &github.PullRequestBranch{Ref: &base},
	})
	return err
}

// Comment adds a comment to a pull request.
func (c *Client) Comment(ctx context.Context, url, body string) error {
	owner, repo, n, err := ParsePRURL(url)
	if err != nil {
		return err
	}
	_, _, err = c.gh.Issues.CreateComment(ctx, owner, repo, n, github.IssueCommentRequest{Body: body})
	return err
}
