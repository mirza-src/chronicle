package collector

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// agent runs the configured coding-agent CLI headlessly in dir with prompt
// and returns its final text response.
func (c *Collector) agent(ctx context.Context, dir, prompt string) (string, error) {
	kind := c.Cfg.Agent.EffectiveKind()
	bin := c.Cfg.Agent.EffectiveBin()
	model := strings.TrimSpace(c.Cfg.Agent.Model)

	switch kind {
	case "agy":
		return runAgy(ctx, bin, model, dir, prompt)
	case "claude":
		return runClaude(ctx, bin, model, dir, prompt)
	default:
		return "", fmt.Errorf("unknown agent kind %q (expected agy or claude)", kind)
	}
}

// InterviewCommand builds the interactive editing-interview command for the
// configured coding agent.
func (c *Collector) InterviewCommand(ctx context.Context, dir, brief string) (*exec.Cmd, error) {
	kind := c.Cfg.Agent.EffectiveKind()
	bin := c.Cfg.Agent.EffectiveBin()
	model := strings.TrimSpace(c.Cfg.Agent.Model)

	var args []string
	switch kind {
	case "agy":
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "-i", brief)
	case "claude":
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, brief)
	default:
		return nil, fmt.Errorf("unknown agent kind %q (expected agy or claude)", kind)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd, nil
}

type agyUserEvent struct {
	Event   string         `json:"event"`
	Message agyUserMessage `json:"message"`
}

type agyUserMessage struct {
	Content string `json:"content"`
}

type agyStreamEvent struct {
	Event  string           `json:"event"`
	Result *agyStreamResult `json:"result"`
}

type agyStreamResult struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
}

// runAgy invokes Antigravity CLI in headless stream-json mode so prompts of
// arbitrary size (e.g. 150 KB of session digests) flow over stdin instead of
// hitting Linux MAX_ARG_STRLEN. --mode accept-edits auto-approves workspace
// file edits while denying unapproved shell commands in headless mode.
func runAgy(ctx context.Context, bin, model, dir, prompt string) (string, error) {
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--mode", "accept-edits",
		"--disable-slash-commands",
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	payload, err := json.Marshal(agyUserEvent{
		Event:   "user",
		Message: agyUserMessage{Content: prompt},
	})
	if err != nil {
		return "", fmt.Errorf("agy: encode prompt: %w", err)
	}
	payload = append(payload, '\n')

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	res, ok := parseAgyStream(stdout.Bytes())
	if runErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if ok && res.Error != "" {
			if detail != "" {
				detail = res.Error + " (" + detail + ")"
			} else {
				detail = res.Error
			}
		}
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return "", fmt.Errorf("agy: %w: %.1000s", runErr, detail)
	}
	if !ok {
		return "", fmt.Errorf("agy: missing result event: %.1000s", strings.TrimSpace(stderr.String()+stdout.String()))
	}
	if res.Status != "SUCCESS" {
		return "", fmt.Errorf("agy: status %s: %.1000s", res.Status, res.Error)
	}
	return res.Response, nil
}

func parseAgyStream(data []byte) (agyStreamResult, bool) {
	var last agyStreamResult
	found := false
	r := bufio.NewReader(bytes.NewReader(data))
	for {
		line, err := r.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var ev agyStreamEvent
			if json.Unmarshal(trimmed, &ev) == nil && ev.Event == "result" && ev.Result != nil {
				last = *ev.Result
				found = true
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
	}
	return last, found
}

func runClaude(ctx context.Context, bin, model, dir, prompt string) (string, error) {
	args := []string{
		"-p",
		"--permission-mode", "acceptEdits",
		"--allowedTools", "Read,Write,Edit,Glob,Grep",
		"--output-format", "text",
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("claude: %w: %.1000s", err, out)
	}
	return string(out), nil
}
