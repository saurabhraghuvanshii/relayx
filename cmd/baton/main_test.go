package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/baton/internal/config"
	"github.com/saurabhraghuvanshii/baton/internal/usage"
)

func TestFlagsWorkBeforeAndAfterTheTask(t *testing.T) {
	for _, args := range [][]string{
		{"--dry-run", "--from", "codex", "fix", "the", "bug"},
		{"fix", "the", "bug", "--from", "codex", "--dry-run"},
		{"fix", "--from=codex", "the", "--dry-run", "bug"},
	} {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		from := fs.String("from", "", "")
		dry := fs.Bool("dry-run", false, "")
		positional, err := parse(fs, args)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(positional, " ") != "fix the bug" || *from != "codex" || !*dry {
			t.Errorf("%v: task=%v from=%q dry=%v", args, positional, *from, *dry)
		}
	}
}

func TestAddServerKeepsOtherEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", ".mcp.json")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(`{"mcpServers":{"other":{"command":"x"}},"theme":"dark"}`), 0o644)

	added, err := addServer(path, "baton")
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	var doc struct {
		Theme      string
		McpServers map[string]struct {
			Command string
			Args    []string
		}
	}
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Theme != "dark" || doc.McpServers["other"].Command != "x" {
		t.Errorf("existing entries were lost: %s", data)
	}
	if b := doc.McpServers["baton"]; b.Command != "baton" || strings.Join(b.Args, " ") != "mcp" {
		t.Errorf("baton entry = %+v", b)
	}
	if added, _ := addServer(path, "baton"); added {
		t.Error("a second call should change nothing")
	}
}

func TestAddServerRefusesBrokenJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".mcp.json")
	os.WriteFile(path, []byte(`{not json`), 0o644)
	if _, err := addServer(path, "baton"); err == nil {
		t.Fatal("want an error instead of overwriting a file we cannot read")
	}
}

func TestUnknownCommandExplainsItself(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"frobnicate"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "unknown command") {
		t.Errorf("code=%d stderr=%q", code, errOut.String())
	}
}

func TestUsageScreen(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.Local)
	cfg := config.Default()
	got := map[string]reading{
		"claude": {Agent: "claude", Installed: true, Usage: &usage.Snapshot{Available: true, Plan: "max", Windows: []usage.Window{
			{Name: "weekly", UsedPercent: 61, Minutes: 10080, ResetsAt: now.Add(50 * time.Hour)},
			{Name: "session", UsedPercent: 93, Minutes: 300, ResetsAt: now.Add(90 * time.Minute)},
		}}},
		"codex":  {Agent: "codex", Installed: true, Error: "codex says: sign in"},
		"gemini": {Agent: "gemini"},
	}
	var b bytes.Buffer
	renderUsage(&b, cfg, []string{"claude", "codex", "gemini"}, got, map[string]bool{"claude": true}, now, palette{})
	out := b.String()
	for _, want := range []string{
		"max plan · hands off at 90%",
		"session        ██████████████████████░░  93%   resets 13:30 (in 1h 30m)",
		"weekly         ███████████████░░░░░░┊░░  61%   resets Dec 21 14:00 (in 2d 2h)",
		"codex    usage not reported: codex says: sign in",
		"gemini   not installed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// The session window comes first: shorter windows on top.
	if strings.Index(out, "session") > strings.Index(out, "weekly") {
		t.Errorf("windows out of order\n%s", out)
	}
}
