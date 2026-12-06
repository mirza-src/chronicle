package collector

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadableTitle(t *testing.T) {
	for in, want := range map[string]string{
		"dynamic-mux-switching": "Dynamic mux switching",
		"local_ai_stack":        "Local ai stack",
		"PSVR2 Linux Support":   "PSVR2 Linux Support",
		"OpenStack":             "OpenStack",
	} {
		if got := readableTitle(in); got != want {
			t.Errorf("readableTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFrontmatterTitle(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(p, []byte("---\ntitle: \"Switching GPUs on NixOS\"\ndate: 2026-12-05\n---\n\nbody\n"), 0o644)
	if got := frontmatterTitle(p); got != "Switching GPUs on NixOS" {
		t.Errorf("got %q", got)
	}
}
