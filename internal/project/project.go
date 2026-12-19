// Package project locates a relayx project on disk.
package project

import (
	"errors"
	"os"
	"path/filepath"
)

// DirName is the per-project directory that holds config and state.
const DirName = ".relayx"

// ErrNotFound means no .relayx directory exists at or above the start directory.
var ErrNotFound = errors.New("no .relayx directory found (run `relayx init` in your project root)")

// Paths are the files relayx reads and writes for one project.
type Paths struct {
	Root     string // project root (the directory that contains .relayx)
	Dir      string // Root/.relayx
	Config   string // Root/.relayx/config.json
	State    string // Root/.relayx/state.json
	Sessions string // Root/.relayx/sessions
}

// At returns the paths for a project rooted at root, without checking the disk.
func At(root string) Paths {
	dir := filepath.Join(root, DirName)
	return Paths{
		Root:     root,
		Dir:      dir,
		Config:   filepath.Join(dir, "config.json"),
		State:    filepath.Join(dir, "state.json"),
		Sessions: filepath.Join(dir, "sessions"),
	}
}

// Find walks up from start until it finds a .relayx directory.
// RELAYX_ROOT, when set, wins: the supervisor sets it for the agents it starts
// so their MCP server always lands on the same project.
func Find(start string) (Paths, error) {
	if env := os.Getenv("RELAYX_ROOT"); env != "" {
		p := At(env)
		if isDir(p.Dir) {
			return p, nil
		}
	}
	dir, err := filepath.Abs(start)
	if err != nil {
		return Paths{}, err
	}
	for {
		p := At(dir)
		if isDir(p.Dir) {
			return p, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return Paths{}, ErrNotFound
		}
		dir = parent
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
