package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
