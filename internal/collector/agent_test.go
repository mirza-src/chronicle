package collector

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirza-src/chronicle/internal/config"
)

func TestParseAgyStream(t *testing.T) {
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"abc"}`,
		`{"event":"step_update","step_update":{"state":"DONE","step_type":"agent_response","text_delta":"POST: content/Test.md\n"}}`,
		`{"event":"result","result":{"conversation_id":"abc","status":"SUCCESS","response":"POST: content/Test.md\n"}}`,
	}, "\n") + "\n"

	res, ok := parseAgyStream([]byte(stream))
	if !ok {
		t.Fatal("expected result event")
	}
	if res.Status != "SUCCESS" || res.Response != "POST: content/Test.md\n" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestRunAgyScript(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-agy")
	argsFile := filepath.Join(dir, "args.txt")
	stdinFile := filepath.Join(dir, "stdin.json")

	script := `#!/bin/sh
printf '%s\n' "$@" > ` + argsFile + `
cat > ` + stdinFile + `
printf '{"event":"init","conversation_id":"1"}\n'
printf '{"event":"result","result":{"status":"SUCCESS","response":"POST: content/Nix/Demo.md\\n"}}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := &Collector{Cfg: &config.Config{
		Agent: config.Agent{Kind: "agy", Bin: bin, Model: "gemini-4-neon-medium"},
	}}
	out, err := c.agent(context.Background(), dir, "draft this post")
	if err != nil {
		t.Fatalf("agent() error = %v", err)
	}
	if got := postPath(out); got != "content/Nix/Demo.md" {
		t.Fatalf("postPath(out) = %q, want content/Nix/Demo.md", got)
	}

	argsBytes, _ := os.ReadFile(argsFile)
	argsText := string(argsBytes)
	for _, want := range []string{
		"--input-format\nstream-json",
		"--output-format\nstream-json",
		"--mode\naccept-edits",
		"--disable-slash-commands",
		"--model\ngemini-4-neon-medium",
	} {
		if !strings.Contains(argsText, want) {
			t.Errorf("missing expected args %q in:\n%s", want, argsText)
		}
	}

	stdinBytes, _ := os.ReadFile(stdinFile)
	if !strings.Contains(string(stdinBytes), `"content":"draft this post"`) {
		t.Errorf("unexpected stdin payload: %s", stdinBytes)
	}
}

func TestRunAgyErrorStatus(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-agy-err")
	script := `#!/bin/sh
cat >/dev/null
printf '{"event":"result","result":{"status":"ERROR","error":"invalid model"}}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := &Collector{Cfg: &config.Config{
		Agent: config.Agent{Kind: "agy", Bin: bin},
	}}
	if _, err := c.agent(context.Background(), dir, "hi"); err == nil || !strings.Contains(err.Error(), "invalid model") {
		t.Fatalf("expected error containing 'invalid model', got %v", err)
	}
}

func TestInterviewCommand(t *testing.T) {
	c := &Collector{Cfg: &config.Config{
		Agent: config.Agent{Kind: "agy", Bin: "agy", Model: "gemini-4-neon-low"},
	}}
	cmd, err := c.InterviewCommand(context.Background(), "/tmp", "hello brief")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(cmd.Args, " ")
	want := "agy --model gemini-4-neon-low -i hello brief"
	if got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
}
