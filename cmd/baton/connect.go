package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

const connectHelp = `Give your agents the baton tools. Each agent starts the MCP server itself;
this only tells it how.

  baton connect claude   writes .mcp.json            (Claude Code, project scope)
  baton connect cursor   writes .cursor/mcp.json     (Cursor)
  baton connect gemini   writes .gemini/settings.json (Gemini CLI)
  baton connect codex    prints the command to run   (Codex keeps MCP servers in ~/.codex/config.toml)

Several names can be given at once. Existing files keep their other entries.
`

// projectFiles maps an agent to the project file that lists its MCP servers.
// All three use the same shape: {"mcpServers": {"name": {"command", "args"}}}.
var projectFiles = map[string]string{
	"claude": ".mcp.json",
	"cursor": filepath.Join(".cursor", "mcp.json"),
	"gemini": filepath.Join(".gemini", "settings.json"),
}

func cmdConnect(args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(out, connectHelp)
		return nil
	}
	paths, _, err := open()
	if err != nil {
		return err
	}
	command := serverCommand()
	for _, name := range args {
		if name == "codex" {
			fmt.Fprintf(out, "codex:  run this once:\n          codex mcp add baton -- %s mcp\n", command)
			continue
		}
		file, ok := projectFiles[name]
		if !ok {
			return fmt.Errorf("don't know how to connect %q: use claude, cursor, gemini or codex", name)
		}
		added, err := addServer(filepath.Join(paths.Root, file), command)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if added {
			fmt.Fprintf(out, "%s: added baton to %s\n", name, file)
		} else {
			fmt.Fprintf(out, "%s: %s already lists baton, left as it is\n", name, file)
		}
	}
	if command != "baton" {
		fmt.Fprintf(out, "\nbaton is not on your PATH, so the full path %s was used.\nPut baton on your PATH and use \"baton\" instead if you share these files.\n", command)
	}
	return nil
}

// serverCommand is how an agent should start baton: by name when it is on the
// PATH, otherwise by the full path of this executable.
func serverCommand() string {
	if _, err := exec.LookPath("baton"); err == nil {
		return "baton"
	}
	if self, err := os.Executable(); err == nil {
		return self
	}
	return "baton"
}

// addServer adds a baton entry under mcpServers in a JSON settings file,
// creating the file if needed. It reports false when an entry already exists.
func addServer(path, command string) (bool, error) {
	doc := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return false, err
	default:
		if err := json.Unmarshal(data, &doc); err != nil {
			return false, fmt.Errorf("not valid JSON, fix or remove it first: %w", err)
		}
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	if _, exists := servers["baton"]; exists {
		return false, nil
	}
	servers["baton"] = map[string]any{"command": command, "args": []string{"mcp"}}
	doc["mcpServers"] = servers
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, append(out, '\n'), 0o644)
}
