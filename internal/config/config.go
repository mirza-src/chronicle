// Package config loads chronicle's settings. The Nix module writes them as
// JSON; every field has a default so a missing file still works.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Config struct {
	// Machine is this machine's name; sessions synced from other machines
	// are attributed by the path they arrive under (see Sources).
	Machine string `json:"machine"`

	// StateDir holds the archive and the state database. It must stay on
	// this machine (keep it out of any sync).
	StateDir string `json:"stateDir"`

	// NotesRepo is the checkout of the private effort-notes repository.
	NotesRepo string `json:"notesRepo"`
	// BlogRepo is the checkout of the public blog repository.
	BlogRepo string `json:"blogRepo"`
	// BlogGitHub is the blog repository on GitHub ("owner/name"); empty
	// means: from BlogRepo's origin remote.
	BlogGitHub string `json:"blogGitHub"`
	// BlogBranch is the blog's published branch; draft PRs target it.
	BlogBranch string `json:"blogBranch"`

	// Homes maps a machine name to the home directory its session stores
	// are found under on this machine. This machine's own home is added
	// automatically. Synced homes (Syncthing) appear as one directory, so
	// usually only extra machines (the Mac's send-only folder) are listed.
	Homes map[string]string `json:"homes"`

	// Inbox is a directory where exported chats are dropped.
	Inbox string `json:"inbox"`

	// Denylist: directory prefixes whose sessions are never read.
	Denylist []string `json:"denylist"`
	// OwnAccounts: GitHub owners whose private repositories count as Mirza's
	// own (full detail).
	OwnAccounts []string `json:"ownAccounts"`

	LLM LLM `json:"llm"`

	// Settle: a session counts as finished once untouched this long.
	Settle Duration `json:"settle"`
	// QuietAfter: an effort with no activity this long raises a nudge.
	QuietAfter Duration `json:"quietAfter"`
	// ParkFor: how long a parked effort waits before asking again.
	ParkFor Duration `json:"parkFor"`
	// Interval between collector passes.
	Interval Duration `json:"interval"`

	// MaxOpenDrafts caps automatic drafting; manual drafts ignore it.
	MaxOpenDrafts int `json:"maxOpenDrafts"`

	// PreviewDir receives a Quartz build of each open draft PR (pr-<n>/);
	// empty turns previews off. PreviewURL is where a web server publishes
	// that directory.
	PreviewDir string `json:"previewDir"`
	PreviewURL string `json:"previewURL"`

	// Agent configures the coding-agent CLI used for drafting, PR review
	// comments, Voice Guide learning, and interviews.
	Agent Agent `json:"agent"`
	// Claude is the legacy claude CLI path; if set without an explicit
	// Agent config, chronicle uses claude with this executable.
	Claude string `json:"claude,omitempty"`
	// AgentSyncDB is agentsync's SQLite state database used to deduplicate
	// sessions synced across providers (empty disables deduplication).
	AgentSyncDB string `json:"agentSyncDB"`
	// Notify: "off" disables desktop notifications (sent over D-Bus).
	Notify string `json:"notify"`
}

type Agent struct {
	// Kind selects the CLI dialect: "agy" or "claude".
	Kind string `json:"kind"`
	// Bin is the executable name or path (defaults to Kind).
	Bin string `json:"bin"`
	// Model optionally pins a model (e.g. "gemini-4-neon-medium" for agy).
	Model string `json:"model"`
}

// EffectiveKind returns the normalized agent kind ("agy" or "claude").
func (a Agent) EffectiveKind() string {
	if a.Kind != "" {
		return a.Kind
	}
	return "agy"
}

// EffectiveBin returns the executable to invoke for this agent.
func (a Agent) EffectiveBin() string {
	if a.Bin != "" {
		return a.Bin
	}
	return a.EffectiveKind()
}

type LLM struct {
	// BaseURL of an OpenAI-compatible API (llama-swap).
	BaseURL string `json:"baseURL"`
	// Model for assigning sessions and writing effort notes.
	Model string `json:"model"`
	// FindingsModel abstracts findings from private sessions; it should be
	// the strongest local model.
	FindingsModel string `json:"findingsModel"`
	// RunningURL is llama-swap's endpoint listing loaded models; used to
	// avoid evicting a model someone else is using.
	RunningURL string `json:"runningURL"`
	// MaxForeignVRAMMiB: if other GPU processes (games, ...) use more than
	// this, local model work waits.
	MaxForeignVRAMMiB int `json:"maxForeignVRAMMiB"`
	// ContextChars caps how much session text one request carries.
	ContextChars int `json:"contextChars"`
}

// Duration is a time.Duration that reads "30m"-style strings from JSON.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// Path returns the config file location: $CHRONICLE_CONFIG or
// $XDG_CONFIG_HOME/chronicle/config.json.
func Path() string {
	if p := os.Getenv("CHRONICLE_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "chronicle", "config.json")
}

// Load reads the config file, filling defaults.
func Load() (*Config, error) {
	c := defaults()
	b, err := os.ReadFile(Path())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("%s: %w", Path(), err)
		}
		// Backwards compatibility: a config that sets "claude" without
		// an explicit "agent" section keeps using Claude Code.
		var raw map[string]json.RawMessage
		if json.Unmarshal(b, &raw) == nil {
			if _, hasAgent := raw["agent"]; !hasAgent && c.Claude != "" {
				c.Agent = Agent{Kind: "claude", Bin: c.Claude}
			}
		}
	}
	home, _ := os.UserHomeDir()
	if c.Homes == nil {
		c.Homes = map[string]string{}
	}
	if _, ok := c.Homes[c.Machine]; !ok {
		c.Homes[c.Machine] = home
	}
	return c, nil
}

func defaults() *Config {
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	return &Config{
		Machine:     host,
		StateDir:    filepath.Join(home, ".local", "share", "chronicle"),
		NotesRepo:   filepath.Join(home, ".local", "share", "chronicle", "notes"),
		BlogRepo:    filepath.Join(home, "src", "personal", "tinkering"),
		BlogBranch:  "main",
		Inbox:       filepath.Join(home, ".local", "share", "chronicle-inbox"),
		OwnAccounts: []string{"mirza-src"},
		LLM: LLM{
			BaseURL:           "http://127.0.0.1:9292/v1",
			Model:             "qwen3.6-35b-a3b",
			FindingsModel:     "qwen3.6-35b-a3b",
			RunningURL:        "http://127.0.0.1:9292/running",
			MaxForeignVRAMMiB: 3072,
			ContextChars:      60000,
		},
		Settle:        Duration{30 * time.Minute},
		QuietAfter:    Duration{14 * 24 * time.Hour},
		ParkFor:       Duration{30 * 24 * time.Hour},
		Interval:      Duration{5 * time.Minute},
		MaxOpenDrafts: 10,
		Agent: Agent{
			Kind:  "agy",
			Model: "gemini-4-neon-medium",
		},
		AgentSyncDB: filepath.Join(home, ".local", "share", "agentsync", "state.db"),
		Notify:      "on",
	}
}
