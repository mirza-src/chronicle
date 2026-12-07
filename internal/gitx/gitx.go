// Package gitx holds the git operations chronicle needs, on go-git: no git
// binary is involved.
package gitx

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Auth for GitHub over HTTPS with a token.
func TokenAuth(token string) transport.AuthMethod {
	if token == "" {
		return nil
	}
	return &http.BasicAuth{Username: "x-access-token", Password: token}
}

// Signature is the commit author: the user's git identity from the global
// git config, or a neutral fallback.
func Signature() *object.Signature { return SignatureAt(time.Now()) }

// SignatureAt is Signature dated when (backdated commits).
func SignatureAt(when time.Time) *object.Signature {
	sig := &object.Signature{Name: "chronicle", Email: "chronicle@localhost", When: when}
	if cfg, err := config.LoadConfig(config.GlobalScope); err == nil {
		if cfg.User.Name != "" {
			sig.Name = cfg.User.Name
		}
		if cfg.User.Email != "" {
			sig.Email = cfg.User.Email
		}
	}
	return sig
}

// RemoteURL returns the URL of the repository containing dir ("origin", or
// its first remote), or "" when dir is not in a repository or has none.
func RemoteURL(dir string) string {
	r, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true, EnableDotGitCommonDir: true})
	if err != nil {
		return ""
	}
	remotes, err := r.Remotes()
	if err != nil || len(remotes) == 0 {
		return ""
	}
	pick := remotes[0]
	for _, rm := range remotes {
		if rm.Config().Name == "origin" {
			pick = rm
		}
	}
	if urls := pick.Config().URLs; len(urls) > 0 {
		return urls[0]
	}
	return ""
}

// IsRepo reports whether dir is inside a git repository.
func IsRepo(dir string) bool {
	_, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true, EnableDotGitCommonDir: true})
	return err == nil
}

var ghRe = regexp.MustCompile(`github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?/?$`)

// GitHubRepo extracts "owner/name" from a GitHub remote URL.
func GitHubRepo(remote string) string {
	m := ghRe.FindStringSubmatch(remote)
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// --- local repositories (the notes repo) ---------------------------------

// Init opens the repository at dir, creating it (branch main) if needed.
func Init(dir string) (*git.Repository, error) {
	r, err := git.PlainOpen(dir)
	if err == nil {
		return r, nil
	}
	if !errors.Is(err, git.ErrRepositoryNotExists) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
	})
}

// CommitPaths stages the given paths (relative to the work tree; removed
// files are removed) and commits them. Nothing to commit is not an error.
func CommitPaths(r *git.Repository, msg string, paths ...string) error {
	return CommitPathsAt(r, msg, time.Now(), paths...)
}

// CommitPathsAt is CommitPaths with the commit dated when.
func CommitPathsAt(r *git.Repository, msg string, when time.Time, paths ...string) error {
	w, err := r.Worktree()
	if err != nil {
		return err
	}
	for _, p := range paths {
		if _, err := os.Stat(filepath.Join(w.Filesystem.Root(), p)); errors.Is(err, os.ErrNotExist) {
			if _, err := w.Remove(p); err != nil && !errors.Is(err, plumbing.ErrObjectNotFound) {
				return err
			}
			continue
		}
		if _, err := w.Add(p); err != nil {
			return err
		}
	}
	return commitStaged(w, msg, when)
}

func commitStaged(w *git.Worktree, msg string, when time.Time) error {
	st, err := w.Status()
	if err != nil {
		return err
	}
	staged := false
	for _, s := range st {
		if s.Staging != git.Unmodified && s.Staging != git.Untracked {
			staged = true
			break
		}
	}
	if !staged {
		return nil
	}
	sig := SignatureAt(when)
	_, err = w.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig})
	return err
}

// --- draft working copies (the blog repo) ---------------------------------

// Copy is a working copy of a GitHub repository for one branch.
type Copy struct {
	Dir  string
	Repo *git.Repository
	Auth transport.AuthMethod
}

// Prepare makes dir a working copy of url with branch checked out at
// origin/base (created or reset there; local changes are discarded).
func Prepare(dir, url, base, branch string, auth transport.AuthMethod) (*Copy, error) {
	r, err := git.PlainOpen(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return nil, err
		}
		r, err = git.PlainClone(dir, false, &git.CloneOptions{URL: url, Auth: auth})
		if err != nil {
			return nil, fmt.Errorf("clone %s: %w", url, err)
		}
	}
	c := &Copy{Dir: dir, Repo: r, Auth: auth}
	if err := c.Fetch(); err != nil {
		return nil, err
	}
	h, err := c.Resolve("refs/remotes/origin/" + base)
	if err != nil {
		return nil, err
	}
	return c, c.CheckoutAt(branch, h)
}

// Open opens an existing working copy.
func Open(dir string, auth transport.AuthMethod) (*Copy, error) {
	r, err := git.PlainOpen(dir)
	if err != nil {
		return nil, err
	}
	return &Copy{Dir: dir, Repo: r, Auth: auth}, nil
}

// Fetch updates all remote-tracking branches of origin.
func (c *Copy) Fetch() error {
	err := c.Repo.Fetch(&git.FetchOptions{
		RemoteName: "origin", Auth: c.Auth, Force: true, Prune: true,
		RefSpecs: []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*"},
	})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// Resolve turns a revision into a commit hash.
func (c *Copy) Resolve(rev string) (plumbing.Hash, error) {
	h, err := c.Repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return plumbing.ZeroHash, fmt.Errorf("resolve %s: %w", rev, err)
	}
	return *h, nil
}

// CheckoutAt points branch at h and checks it out, discarding changes.
func (c *Copy) CheckoutAt(branch string, h plumbing.Hash) error {
	ref := plumbing.NewBranchReferenceName(branch)
	if err := c.Repo.Storer.SetReference(plumbing.NewHashReference(ref, h)); err != nil {
		return err
	}
	w, err := c.Repo.Worktree()
	if err != nil {
		return err
	}
	if err := w.Checkout(&git.CheckoutOptions{Branch: ref, Force: true}); err != nil {
		return err
	}
	return w.Clean(&git.CleanOptions{Dir: true})
}

// Head returns the checked-out commit.
func (c *Copy) Head() (plumbing.Hash, error) {
	ref, err := c.Repo.Head()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	return ref.Hash(), nil
}

// Changed lists modified, added and deleted files (relative paths).
func (c *Copy) Changed() ([]string, error) {
	w, err := c.Repo.Worktree()
	if err != nil {
		return nil, err
	}
	st, err := w.Status()
	if err != nil {
		return nil, err
	}
	var out []string
	for p, s := range st {
		if s.Worktree != git.Unmodified || s.Staging != git.Unmodified {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// CommitAll commits every change under prefix ("" for all). It reports
// whether anything was committed.
func (c *Copy) CommitAll(prefix, msg string) (bool, error) {
	return c.CommitAllAt(prefix, msg, time.Now())
}

// CommitAllAt is CommitAll with the commit dated when.
func (c *Copy) CommitAllAt(prefix, msg string, when time.Time) (bool, error) {
	files, err := c.Changed()
	if err != nil {
		return false, err
	}
	var paths []string
	for _, f := range files {
		if prefix == "" || strings.HasPrefix(f, prefix) {
			paths = append(paths, f)
		}
	}
	if len(paths) == 0 {
		return false, nil
	}
	return true, CommitPathsAt(c.Repo, msg, when, paths...)
}

// Push pushes the local branch to origin's branch of the same name. With
// lease set, the remote branch must still be at lease (force-with-lease);
// with force and no lease, it is overwritten.
func (c *Copy) Push(branch string, force bool, lease plumbing.Hash) error {
	spec := config.RefSpec("refs/heads/" + branch + ":refs/heads/" + branch)
	if force {
		spec = "+" + spec
	}
	opts := &git.PushOptions{RemoteName: "origin", Auth: c.Auth, RefSpecs: []config.RefSpec{spec}}
	if !lease.IsZero() {
		opts.ForceWithLease = &git.ForceWithLease{RefName: plumbing.NewBranchReferenceName(branch), Hash: lease}
	}
	err := c.Repo.Push(opts)
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// --- reading history ---------------------------------------------------------

func (c *Copy) commit(h plumbing.Hash) (*object.Commit, error) {
	return c.Repo.CommitObject(h)
}

// MergeBase returns the best common ancestor of a and b.
func (c *Copy) MergeBase(a, b plumbing.Hash) (plumbing.Hash, error) {
	ca, err := c.commit(a)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	cb, err := c.commit(b)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	bases, err := ca.MergeBase(cb)
	if err != nil || len(bases) == 0 {
		return plumbing.ZeroHash, fmt.Errorf("no merge base of %s and %s", a, b)
	}
	return bases[0].Hash, nil
}

// FileAt returns a file's content at a commit (ok=false if it doesn't
// exist there).
func (c *Copy) FileAt(h plumbing.Hash, path string) (string, bool, error) {
	cm, err := c.commit(h)
	if err != nil {
		return "", false, err
	}
	f, err := cm.File(path)
	if errors.Is(err, object.ErrFileNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	s, err := f.Contents()
	return s, err == nil, err
}

// ChangedBetween lists paths under prefix that differ between two commits.
func (c *Copy) ChangedBetween(from, to plumbing.Hash, prefix string) ([]string, error) {
	cf, err := c.commit(from)
	if err != nil {
		return nil, err
	}
	ct, err := c.commit(to)
	if err != nil {
		return nil, err
	}
	tf, err := cf.Tree()
	if err != nil {
		return nil, err
	}
	tt, err := ct.Tree()
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTree(tf, tt)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, ch := range changes {
		for _, n := range []string{ch.From.Name, ch.To.Name} {
			if n != "" && strings.HasPrefix(n, prefix) {
				set[n] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// Subjects returns the first lines of the commits on head's first-parent
// line back to (not including) from that change something under prefix.
func (c *Copy) Subjects(from, head plumbing.Hash, prefix string) ([]string, error) {
	var out []string
	h := head
	for i := 0; i < 1000 && h != from && !h.IsZero(); i++ {
		cm, err := c.commit(h)
		if err != nil {
			return nil, err
		}
		parent := plumbing.ZeroHash
		if cm.NumParents() > 0 {
			parent = cm.ParentHashes[0]
		}
		touches := true
		if !parent.IsZero() {
			files, err := c.ChangedBetween(parent, h, prefix)
			if err != nil {
				return nil, err
			}
			touches = len(files) > 0
		}
		if touches {
			out = append(out, strings.SplitN(cm.Message, "\n", 2)[0])
		}
		h = parent
	}
	return out, nil
}

// Export writes the tree of commit h into dir.
func (c *Copy) Export(h plumbing.Hash, dir string) error {
	cm, err := c.commit(h)
	if err != nil {
		return err
	}
	files, err := cm.Files()
	if err != nil {
		return err
	}
	return files.ForEach(func(f *object.File) error {
		if !f.Mode.IsFile() {
			return nil
		}
		dst := filepath.Join(dir, f.Name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rd, err := f.Reader()
		if err != nil {
			return err
		}
		defer rd.Close()
		out, err := os.Create(dst)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, rd); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}
