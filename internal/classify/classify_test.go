package classify

import (
	"testing"

	"github.com/mirza-src/chronicle/internal/gitx"
)

func TestGithubRepo(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:mirza-src/tinkering.git":    "mirza-src/tinkering",
		"https://github.com/giantswarm/muster":      "giantswarm/muster",
		"https://github.com/giantswarm/muster.git/": "giantswarm/muster",
		"ssh://git@github.com/owner/repo.name.git":  "owner/repo.name",
		"git@gitlab.com:someone/thing.git":          "",
	} {
		if got := gitx.GitHubRepo(in); got != want {
			t.Errorf("githubRepo(%q) = %q, want %q", in, got, want)
		}
	}
}
