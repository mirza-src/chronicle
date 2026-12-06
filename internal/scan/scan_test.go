package scan

import "testing"

func TestScan(t *testing.T) {
	text := "ssh into 100.82.61.60 and legion.tailc4d4bc.ts.net\n" +
		"localhost is 127.0.0.1, docs use 192.0.2.10\n" +
		"export GITHUB_TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789\n" +
		"worked on giantswarm stuff, mail me at a@b.de\n" +
		"nixpkgs version 24.11.1.2 is fine\n"
	hits := Scan(text, []string{"giantswarm"}, map[string]bool{"a@b.de": true})
	want := map[string]string{
		"100.82.61.60":             "ip",
		"legion.tailc4d4bc.ts.net": "host",
		"giantswarm":               "private-name",
	}
	got := map[string]string{}
	for _, h := range hits {
		got[h.Value] = h.Kind
	}
	for v, k := range want {
		if got[v] != k {
			t.Errorf("missing %s hit %q; got %v", k, v, got)
		}
	}
	secret := false
	for _, h := range hits {
		if h.Kind == "secret" {
			secret = true
		}
		if h.Value == "127.0.0.1" || h.Value == "192.0.2.10" || h.Value == "a@b.de" {
			t.Errorf("unexpected hit %v", h)
		}
	}
	if !secret {
		t.Errorf("token not reported: %v", hits)
	}
}
