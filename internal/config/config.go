// Package config holds the per-project settings: which agents exist, in what
// order they take over, and how a limit is recognised.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// PromptPlaceholder is replaced in an agent's args by the prompt text.
const PromptPlaceholder = "{{prompt}}"

// PromptFilePlaceholder is replaced by the path of a file that holds the prompt.
const PromptFilePlaceholder = "{{prompt_file}}"

// RelayxPlaceholder is replaced by the full path of the running relayx binary,
// so an agent can start the relayx MCP server without relayx being on PATH.
const RelayxPlaceholder = "{{relayx}}"

// Agent describes how to start one coding agent without a human at the keyboard.
type Agent struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// PromptVia is "arg" (default: the prompt replaces {{prompt}} in args) or
	// "stdin" (the prompt is written to the agent's standard input).
	PromptVia string `json:"prompt_via,omitempty"`
	// MaxMinutes stops the agent after this much wall-clock time and hands the
	// work to the next agent. 0 means no time budget.
	MaxMinutes int `json:"max_minutes,omitempty"`
	// LimitPatterns are extra regular expressions, checked like StrongLimit.
	LimitPatterns []string          `json:"limit_patterns,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	// Usage says how to read the agent's quota and when to act on it.
	Usage *Usage `json:"usage,omitempty"`
	// Protocol drives the agent over a two-way channel instead of a single
	// prompt: "stream-json" (Claude Code), "app-server" (Codex) or "acp"
	// (Agent Client Protocol, Gemini CLI). relayx then renders its output,
	// sees usage on every reply, can ask it to checkpoint before it is
	// stopped, and can carry on a conversation with `relayx run -i`.
	Protocol string `json:"protocol,omitempty"`
	// StreamJSON is the older spelling of "protocol": "stream-json".
	StreamJSON bool `json:"stream_json,omitempty"`
}

// Protocols are the two-way channels relayx can drive.
var Protocols = []string{"stream-json", "app-server", "acp"}

// Channel is the agent's two-way protocol, or "" when it takes one prompt.
func (a Agent) Channel() string {
	if a.Protocol == "" && a.StreamJSON {
		return "stream-json"
	}
	return a.Protocol
}

// Usage is the per-agent "usage" block. Every field is optional.
type Usage struct {
	// Probe is "claude", "codex" or "none". Empty picks one from the command.
	Probe string `json:"probe,omitempty"`
	// HandoffAt stops a running agent when its fullest window reaches this
	// percentage. 0 turns the early switch off.
	HandoffAt *float64 `json:"handoff_at,omitempty"`
	// SkipAt keeps an agent from starting when its fullest window is at or
	// above this percentage.
	SkipAt *float64 `json:"skip_at,omitempty"`
	// PollSeconds is how often usage is read while the agent works.
	PollSeconds int `json:"poll_seconds,omitempty"`
}

// Usage defaults.
const (
	DefaultHandoffAt   = 90.0
	DefaultSkipAt      = 98.0
	DefaultPollSeconds = 120
	MinPollSeconds     = 60
)

// UsageSettings are an agent's usage settings with the defaults filled in.
type UsageSettings struct {
	Probe       string // "claude", "codex", "none" or "" (pick from the command)
	HandoffAt   float64
	SkipAt      float64
	PollSeconds int
}

// UsageSettings returns the agent's usage block with defaults applied.
func (a Agent) UsageSettings() UsageSettings {
	u := UsageSettings{HandoffAt: DefaultHandoffAt, SkipAt: DefaultSkipAt, PollSeconds: DefaultPollSeconds}
	if a.Usage == nil {
		return u
	}
	u.Probe = a.Usage.Probe
	if a.Usage.HandoffAt != nil {
		u.HandoffAt = *a.Usage.HandoffAt
	}
	if a.Usage.SkipAt != nil {
		u.SkipAt = *a.Usage.SkipAt
	}
	if a.Usage.PollSeconds > 0 {
		u.PollSeconds = a.Usage.PollSeconds
	}
	if u.PollSeconds < MinPollSeconds {
		u.PollSeconds = MinPollSeconds
	}
	return u
}

// Config is the content of .relayx/config.json.
type Config struct {
	// Chain is the order in which agents take over.
	Chain  []string         `json:"chain"`
	Agents map[string]Agent `json:"agents"`
	// StrongLimit patterns mean "out of quota" wherever they appear in the last
	// lines of an agent's output, whatever its exit code.
	StrongLimit []string `json:"strong_limit_patterns"`
	// WeakLimit patterns only count when the agent also exited with an error,
	// because phrases like "rate limit" also show up in ordinary work.
	WeakLimit []string `json:"weak_limit_patterns"`
	// TailLines is how many final output lines are checked for limit patterns
	// and carried into the brief.
	TailLines int `json:"tail_lines"`
	// GraceSeconds is how long an interrupted agent gets to exit before it is killed.
	GraceSeconds int `json:"grace_seconds"`
	// OnError is "stop" (default) or "handoff": what to do when an agent exits
	// with an error that is not a limit.
	OnError string `json:"on_error"`
	// Order is "chain" (default: always start with the first agent) or
	// "headroom" (start with the agent that has the most quota left).
	Order string `json:"order,omitempty"`
	// WaitMinutes lets a run wait this long for the first limit to reset when
	// every agent is out, then carry on. 0 means stop instead.
	WaitMinutes int `json:"wait_minutes,omitempty"`
}

// Default returns the settings `relayx init` writes.
func Default() Config {
	return Config{
		Chain: []string{"claude", "codex", "gemini"},
		Agents: map[string]Agent{
			"claude": {
				Command: "claude",
				Args: []string{"-p", PromptPlaceholder, "--permission-mode", "acceptEdits", "--allowedTools", "mcp__relayx",
					"--mcp-config", `{"mcpServers":{"relayx":{"command":"{{relayx}}","args":["mcp"]}}}`},
				Protocol: "stream-json",
			},
			"codex": {
				Command: "codex",
				Args: []string{"app-server", "-c", `sandbox_mode="workspace-write"`, "-c", `approval_policy="never"`,
					"-c", `mcp_servers.relayx.command="{{relayx}}"`, "-c", `mcp_servers.relayx.args=["mcp"]`,
					// Nobody is there to approve, so Codex would cancel every tool call.
					"-c", `mcp_servers.relayx.default_tools_approval_mode="approve"`},
				Protocol: "app-server",
			},
			"gemini": {
				Command: "gemini",
				Args:    []string{"--approval-mode", "auto_edit", "-p", PromptPlaceholder},
			},
			"cursor": {
				Command: "cursor-agent",
				Args:    []string{"-p", PromptPlaceholder},
			},
		},
		StrongLimit: []string{
			`usage limit`,
			`hit your (usage |session |weekly |5-hour )?limit`,
			`limit (has been )?reached`,
			`quota (has been )?exceeded`,
			`exceeded your (current )?quota`,
			`resource[_ ]exhausted`,
			`rate_limit_error`,
			`insufficient[_ ]quota`,
			`out of credits`,
		},
		WeakLimit: []string{
			`rate limit`,
			`too many requests`,
			`\b429\b`,
			`overloaded`,
		},
		TailLines:    30,
		GraceSeconds: 20,
		OnError:      "stop",
	}
}

// Load reads and validates a config file.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	// Start from the defaults so a config file only has to state what differs.
	// Agents merge entry by entry: redefining one keeps the built-in others.
	cfg := Default()
	agents := cfg.Agents
	cfg.Agents = nil
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	for name, a := range cfg.Agents {
		agents[name] = a
	}
	cfg.Agents = agents
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Save writes the config as indented JSON.
func Save(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// Validate reports the first problem that would stop a run.
func (c Config) Validate() error {
	if len(c.Chain) == 0 {
		return errors.New("chain is empty: list at least one agent")
	}
	for _, name := range c.Chain {
		a, ok := c.Agents[name]
		if !ok {
			return fmt.Errorf("chain names agent %q, which is not defined under agents", name)
		}
		if a.Command == "" {
			return fmt.Errorf("agent %q has no command", name)
		}
		switch a.PromptVia {
		case "", "arg", "stdin":
		default:
			return fmt.Errorf("agent %q: prompt_via must be \"arg\" or \"stdin\", not %q", name, a.PromptVia)
		}
		if p := a.Protocol; p != "" && !slices.Contains(Protocols, p) {
			return fmt.Errorf("agent %q: protocol must be one of %s, not %q", name, strings.Join(Protocols, ", "), p)
		}
		if _, err := Compile(a.LimitPatterns); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if err := a.validateUsage(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
	}
	if _, err := Compile(c.StrongLimit); err != nil {
		return err
	}
	if _, err := Compile(c.WeakLimit); err != nil {
		return err
	}
	switch c.OnError {
	case "", "stop", "handoff":
	default:
		return fmt.Errorf("on_error must be \"stop\" or \"handoff\", not %q", c.OnError)
	}
	switch c.Order {
	case "", "chain", "headroom":
	default:
		return fmt.Errorf("order must be \"chain\" or \"headroom\", not %q", c.Order)
	}
	if c.WaitMinutes < 0 {
		return fmt.Errorf("wait_minutes must be 0 or more, not %d", c.WaitMinutes)
	}
	return nil
}

// Compile turns patterns into case-insensitive regular expressions.
func Compile(patterns []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, fmt.Errorf("bad limit pattern %q: %w", p, err)
		}
		out = append(out, re)
	}
	return out, nil
}

func (a Agent) validateUsage() error {
	if a.Usage == nil {
		return nil
	}
	switch a.Usage.Probe {
	case "", "claude", "codex", "none":
	default:
		return fmt.Errorf("usage.probe must be \"claude\", \"codex\" or \"none\", not %q", a.Usage.Probe)
	}
	u := a.UsageSettings()
	if u.HandoffAt < 0 || u.SkipAt > 100 || (u.HandoffAt > 0 && u.HandoffAt > u.SkipAt) {
		return fmt.Errorf("usage needs 0 <= handoff_at <= skip_at <= 100 (got handoff_at %g, skip_at %g)", u.HandoffAt, u.SkipAt)
	}
	return nil
}
