// Package llm talks to the local models behind llama-swap (OpenAI-compatible
// API) and decides when the GPU is free enough to use them.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	BaseURL    string
	RunningURL string
	// OwnModels are the models chronicle itself uses; another loaded
	// model means someone else is using the GPU.
	OwnModels         []string
	MaxForeignVRAMMiB int
	HTTP              *http.Client
}

// ErrBusy means the GPU is in use by something else; try again later.
var ErrBusy = errors.New("gpu busy")

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// JSON asks model for a JSON object matching schema and decodes it into out.
func (c *Client) JSON(ctx context.Context, model, system, user string, schema map[string]any, out any) error {
	if err := c.Free(ctx); err != nil {
		return err
	}
	body := map[string]any{
		"model": model,
		"messages": []message{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		"temperature": 0.2,
		// Caps runaway output (a model looping on a list); a cut-off reply
		// fails to parse and is retried smaller.
		"max_tokens": 4096,
		// Qwen: answer directly, no thinking pass; much faster and the
		// output is constrained by the schema anyway.
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "answer", "schema": schema, "strict": true},
		},
	}
	content, err := c.chat(ctx, body)
	if err != nil {
		return err
	}
	content = cleanJSON(content)
	if err := json.Unmarshal([]byte(content), out); err != nil {
		return fmt.Errorf("model returned invalid JSON: %w: %.300s", err, content)
	}
	return nil
}

func (c *Client) chat(ctx context.Context, body map[string]any) (string, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimSuffix(c.BaseURL, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("llm %s: %.500s", resp.Status, rb)
	}
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rb, &r); err != nil || len(r.Choices) == 0 {
		return "", fmt.Errorf("llm: unexpected response: %.300s", rb)
	}
	return r.Choices[0].Message.Content, nil
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	// Loading a model from disk can take minutes.
	return &http.Client{Timeout: 15 * time.Minute}
}

var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

func cleanJSON(s string) string {
	s = thinkRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

// Free returns ErrBusy if the GPU is being used by something other than
// chronicle: another model loaded in llama-swap, or other processes (games,
// streaming) holding more VRAM than allowed.
func (c *Client) Free(ctx context.Context) error {
	if loaded, err := c.running(ctx); err == nil {
		for _, m := range loaded {
			if !c.own(m) {
				return fmt.Errorf("%w: model %s is loaded", ErrBusy, m)
			}
		}
	}
	if mib, ok := foreignVRAM(ctx); ok && c.MaxForeignVRAMMiB > 0 && mib > c.MaxForeignVRAMMiB {
		return fmt.Errorf("%w: other processes use %d MiB of VRAM", ErrBusy, mib)
	}
	return nil
}

func (c *Client) own(model string) bool {
	for _, m := range c.OwnModels {
		if m == model {
			return true
		}
	}
	return false
}

func (c *Client) running(ctx context.Context) ([]string, error) {
	if c.RunningURL == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.RunningURL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r struct {
		Running []struct {
			Model string `json:"model"`
		} `json:"running"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range r.Running {
		out = append(out, m.Model)
	}
	return out, nil
}

// foreignVRAM sums VRAM used by GPU compute processes other than
// llama-server. ok is false when nvidia-smi is unavailable.
func foreignVRAM(ctx context.Context) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi",
		"--query-compute-apps=process_name,used_memory", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, false
	}
	total := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		i := strings.LastIndexByte(line, ',')
		if i < 0 {
			continue
		}
		name := line[:i]
		if strings.Contains(name, "llama-server") {
			continue
		}
		if mib, err := strconv.Atoi(strings.TrimSpace(line[i+1:])); err == nil {
			total += mib
		}
	}
	return total, true
}
