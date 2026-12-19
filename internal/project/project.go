// Package project locates a baton project on disk.
package project

import (
	"errors"
	"os"
	"path/filepath"
)

// DirName is the per-project directory that holds config and state.
const DirName = ".baton"

// ErrNotFound means no .baton directory exists at or above the start directory.
var ErrNotFound = errors.New("no .baton directory found (run `baton init` in your project root)")

// Paths are the files baton reads and writes for one project.
type Paths struct {
	Root     string // project root (the directory that contains .baton)
	Dir      string // Root/.baton
	Config   string // Root/.baton/config.json
	State    string // Root/.baton/state.json
	Sessions string // Root/.baton/sessions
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

// Find walks up from start until it finds a .baton directory.
// BATON_ROOT, when set, wins: the supervisor sets it for the agents it starts
// so their MCP server always lands on the same project.
func Find(start string) (Paths, error) {
	if env := os.Getenv("BATON_ROOT"); env != "" {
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
