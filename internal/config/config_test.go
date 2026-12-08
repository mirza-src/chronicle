package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAgentConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	t.Setenv("CHRONICLE_CONFIG", cfgPath)

	// Missing config -> defaults to agy + gemini-4-neon-medium.
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent.EffectiveKind() != "agy" || c.Agent.EffectiveBin() != "agy" || c.Agent.Model != "gemini-4-neon-medium" {
		t.Fatalf("unexpected default agent: %+v", c.Agent)
	}

	// Legacy "claude" key without "agent" keeps Claude Code working.
	if err := os.WriteFile(cfgPath, []byte(`{"claude": "/custom/claude"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent.EffectiveKind() != "claude" || c.Agent.EffectiveBin() != "/custom/claude" {
		t.Fatalf("expected legacy claude fallback, got %+v", c.Agent)
	}

	// Explicit "agent" overrides model and kind.
	if err := os.WriteFile(cfgPath, []byte(`{"agent": {"kind": "agy", "model": "gemini-4-neon-low"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent.EffectiveKind() != "agy" || c.Agent.Model != "gemini-4-neon-low" {
		t.Fatalf("unexpected explicit agent: %+v", c.Agent)
	}
}
