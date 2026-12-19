package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMergesOverDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{
		"chain": ["codex", "mine"],
		"agents": {"mine": {"command": "my-agent", "args": ["{{prompt}}"], "max_minutes": 5}}
	}`), 0o644)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.Chain, ",") != "codex,mine" {
		t.Errorf("chain = %v", cfg.Chain)
	}
	if cfg.Agents["mine"].MaxMinutes != 5 {
		t.Errorf("custom agent not loaded: %+v", cfg.Agents["mine"])
	}
	if cfg.Agents["codex"].Command != "codex" {
		t.Error("built-in agents should stay available")
	}
	if cfg.TailLines == 0 || len(cfg.StrongLimit) == 0 {
		t.Error("unset fields should keep their defaults")
	}
}

func TestValidateNamesTheProblem(t *testing.T) {
	cases := map[string]func(*Config){
		"chain is empty":       func(c *Config) { c.Chain = nil },
		"not defined":          func(c *Config) { c.Chain = []string{"ghost"} },
		"bad limit pattern":    func(c *Config) { c.StrongLimit = []string{"("} },
		"on_error must be":     func(c *Config) { c.OnError = "retry" },
		"prompt_via must be":   func(c *Config) { a := c.Agents["claude"]; a.PromptVia = "file"; c.Agents["claude"] = a },
		`"claude" has no comm`: func(c *Config) { a := c.Agents["claude"]; a.Command = ""; c.Agents["claude"] = a },
		"usage.probe must be":  func(c *Config) { a := c.Agents["claude"]; a.Usage = &Usage{Probe: "x"}; c.Agents["claude"] = a },
		"handoff_at <= skip":   func(c *Config) { a := c.Agents["claude"]; a.Usage = &Usage{HandoffAt: num(99)}; c.Agents["claude"] = a },
	}
	for want, breakIt := range cases {
		cfg := Default()
		breakIt(&cfg)
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error containing %q, got %v", want, err)
		}
	}
}

func num(f float64) *float64 { return &f }

func TestUsageSettingsDefaults(t *testing.T) {
	u := Agent{}.UsageSettings()
	if u.HandoffAt != 90 || u.SkipAt != 98 || u.PollSeconds != 120 || u.Probe != "" {
		t.Fatalf("defaults = %+v", u)
	}
	u = Agent{Usage: &Usage{Probe: "none", HandoffAt: num(0), PollSeconds: 5}}.UsageSettings()
	if u.HandoffAt != 0 || u.SkipAt != 98 || u.PollSeconds != MinPollSeconds || u.Probe != "none" {
		t.Fatalf("explicit = %+v", u)
	}
}

func TestProtocolIsCheckedAndOldSpellingWorks(t *testing.T) {
	cfg := Default()
	a := cfg.Agents["claude"]
	a.Protocol = "telepathy"
	cfg.Agents["claude"] = a
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "protocol must be one of") {
		t.Errorf("err = %v", err)
	}
	old := Agent{StreamJSON: true}
	if old.Channel() != "stream-json" {
		t.Errorf("stream_json: true should mean the stream-json protocol, got %q", old.Channel())
	}
	if Default().Agents["codex"].Channel() != "app-server" {
		t.Error("codex should run over app-server by default")
	}
}
