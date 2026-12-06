package collector

import "testing"

func TestQuartzSlug(t *testing.T) {
	for in, want := range map[string]string{
		"NixOS/dynamic-mux-switching.md":             "nixos/dynamic-mux-switching",
		"OpenStack/Setting up OpenStack on NixOS.md": "openstack/setting-up-openstack-on-nixos",
	} {
		if got := quartzSlug(in); got != want {
			t.Errorf("quartzSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVersionLess(t *testing.T) {
	if !versionLess("v5.4.2", "v5.10.0") || versionLess("v5.5.0", "v5.4.9") {
		t.Error("versionLess compares numerically")
	}
}

func TestPRNumber(t *testing.T) {
	if n := prNumber("https://github.com/o/r/pull/12"); n != 12 {
		t.Errorf("got %d", n)
	}
}
