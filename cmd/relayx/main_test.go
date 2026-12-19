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

	"github.com/saurabhraghuvanshii/relayx/internal/config"
	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// TestMain points the global memory at an empty folder, so no test reads or
// writes the person's real one.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "relayx-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("RELAYX_HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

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

	added, err := addServer(path, "relayx")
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
	if b := doc.McpServers["relayx"]; b.Command != "relayx" || strings.Join(b.Args, " ") != "mcp" {
		t.Errorf("relayx entry = %+v", b)
	}
	if added, _ := addServer(path, "relayx"); added {
		t.Error("a second call should change nothing")
	}
}

func TestAddServerRefusesBrokenJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".mcp.json")
	os.WriteFile(path, []byte(`{not json`), 0o644)
	if _, err := addServer(path, "relayx"); err == nil {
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

func TestMemorySurvivesReset(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RELAYX_ROOT", root)
	t.Setenv("RELAYX_HOME", t.TempDir())
	os.MkdirAll(filepath.Join(root, ".relayx"), 0o755)
	if err := config.Save(filepath.Join(root, ".relayx", "config.json"), config.Default()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	do := func(args ...string) string {
		t.Helper()
		out.Reset()
		if code := run(args, &out, &out); code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, code, out.String())
		}
		return out.String()
	}
	do("memory", "add", "the", "tests", "need", "docker")
	do("memory", "add", "use make test")
	store := filepath.Join(root, ".relayx", "state.json")
	data, _ := os.ReadFile(store)
	os.WriteFile(store, []byte(strings.Replace(string(data), `"version"`, `"goal":"old task","version"`, 1)), 0o644)

	if got := do("reset", "--yes"); !strings.Contains(got, "memory") {
		t.Errorf("reset said %q", got)
	}
	got := do("memory")
	if !strings.Contains(got, "1. the tests need docker") || !strings.Contains(got, "2. use make test") {
		t.Errorf("memory after reset:\n%s", got)
	}
	do("memory", "forget", "1")
	if got := do("brief"); !strings.Contains(got, "Project memory") || strings.Contains(got, "docker") || !strings.Contains(got, "use make test") {
		t.Errorf("brief:\n%s", got)
	}
	if code := run([]string{"memory", "forget", "9"}, &out, &out); code == 0 {
		t.Error("forgetting a missing fact should fail")
	}
}

func TestAboutAndGlobalMemory(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("RELAYX_ROOT", root)
	t.Setenv("RELAYX_HOME", home)
	os.MkdirAll(filepath.Join(root, ".relayx"), 0o755)
	if err := config.Save(filepath.Join(root, ".relayx", "config.json"), config.Default()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	do := func(args ...string) string {
		t.Helper()
		out.Reset()
		if code := run(args, &out, &out); code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, code, out.String())
		}
		return out.String()
	}
	do("memory", "about", "a shop backend in Go")
	do("memory", "add", "--global", "prefers", "pnpm")
	do("memory", "add", "--global", "tests with Vitest")
	do("memory", "forget", "--global", "1")
	if _, err := os.Stat(filepath.Join(home, "memory.json")); err != nil {
		t.Fatalf("the global memory belongs in RELAYX_HOME: %v", err)
	}
	got := do("memory")
	for _, want := range []string{"a shop backend in Go", "1. tests with Vitest", "Your preferences"} {
		if !strings.Contains(got, want) {
			t.Errorf("memory is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "pnpm") {
		t.Errorf("forgotten preference still listed:\n%s", got)
	}
	if got := do("memory", "about"); strings.TrimSpace(got) != "a shop backend in Go" {
		t.Errorf("about = %q", got)
	}
	if got := do("brief"); !strings.Contains(got, "## This project") || !strings.Contains(got, "tests with Vitest") {
		t.Errorf("brief:\n%s", got)
	}

	// A global preference needs no project.
	t.Setenv("RELAYX_ROOT", "")
	wd, _ := os.Getwd()
	os.Chdir(t.TempDir())
	defer os.Chdir(wd)
	do("memory", "add", "--global", "prefers tabs")
	if code := run([]string{"memory", "list", "--global"}, &out, &out); code == 0 {
		t.Error("--global with list should be refused")
	}
}
