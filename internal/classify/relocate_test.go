package classify

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRelocate(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{"src/giantswarm/muster", "src/giantswarm/flatcar/scripts", "src/uni/parallel-programming-25-26/excercises/#4", "src/personal/chronicle", "src/personal/muster-notes"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := Roots{filepath.Join(home, "src"), home}
	for old, want := range map[string]string{
		"/x/Giantswarm/muster":                                  "src/giantswarm/muster",
		"/x/Giantswarm/flatcar/scripts":                         "src/giantswarm/flatcar/scripts",
		"/x/Documents/parallel-programming-25-26/excercises/#4": "src/uni/parallel-programming-25-26/excercises/#4",
		"/x/Giantswarm":                                         "src/giantswarm",
		"/x/Personal":                                           "src/personal",
		"/x/nowhere/to-be-found":                                "",
	} {
		got := r.Relocate(home + old)
		if want != "" {
			want = filepath.Join(home, want)
		}
		if got != want {
			t.Errorf("Relocate(%q) = %q, want %q", old, got, want)
		}
	}
}
