package classify

import (
	"os"
	"path/filepath"
	"strings"
)

// Roots are where moved project directories are looked for, in order
// (e.g. ~/src, ~): a directory that no longer exists is often the same
// project under a new parent (~/Giantswarm/muster → ~/src/giantswarm/muster).
type Roots []string

// Relocate finds where a vanished directory lives now. It tries the
// directory's trailing path parts under each root and one level below it,
// matching names case-insensitively, and returns "" unless exactly one
// place fits (ties are broken by the old parent's name).
func (r Roots) Relocate(dir string) string {
	parts := strings.Split(strings.Trim(filepath.Clean(dir), "/"), "/")
	for k := 1; k < len(parts); k++ { // longest tail first
		tail := parts[k:]
		var found []string
		for _, root := range r {
			found = append(found, findPath(root, tail)...)
			if entries, err := os.ReadDir(root); err == nil {
				for _, e := range entries {
					if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
						found = append(found, findPath(filepath.Join(root, e.Name()), tail)...)
					}
				}
			}
		}
		found = unique(found)
		switch {
		case len(found) == 1:
			return found[0]
		case len(found) > 1 && k > 0:
			// Prefer the candidate whose parent is named like the old one.
			var pick []string
			for _, f := range found {
				if strings.EqualFold(filepath.Base(strings.TrimSuffix(f, "/"+strings.Join(tail, "/"))), parts[k-1]) {
					pick = append(pick, f)
				}
			}
			if len(pick) == 1 {
				return pick[0]
			}
		}
	}
	return ""
}

// findPath follows tail under base, matching each name case-insensitively.
func findPath(base string, tail []string) []string {
	cur := []string{base}
	for _, name := range tail {
		var next []string
		for _, d := range cur {
			entries, err := os.ReadDir(d)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() && strings.EqualFold(e.Name(), name) {
					next = append(next, filepath.Join(d, e.Name()))
				}
			}
		}
		cur = next
	}
	if len(tail) == 0 {
		return nil
	}
	return cur
}

func unique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
