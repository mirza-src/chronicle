package ghub

import (
	"context"
	"os"
	"testing"
)

func TestLiveVisibility(t *testing.T) {
	if os.Getenv("GH_LIVE") == "" {
		t.Skip("set GH_LIVE=1 to call GitHub")
	}
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{"mirza-src/chronicle": "public", "mirza-src/tinkering": "private"} {
		owner, name := repo[:9], repo[10:]
		if got := c.Visibility(context.Background(), owner, name); got != want {
			t.Errorf("%s: got %q, want %q", repo, got, want)
		}
	}
	pr, err := c.PR(context.Background(), "https://github.com/mirza-src/tinkering/pull/2")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PR #2: %s base=%s head=%s", pr.State, pr.Base, pr.Head)
}
