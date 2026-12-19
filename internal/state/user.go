package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// UserMemory is what relayx knows about the person across every project: the
// languages, packages, tools and style they choose. It lives in one file in
// the user's config folder, never inside a project.
type UserMemory struct {
	Version int    `json:"version"`
	Prefs   []Note `json:"prefs,omitempty"`
}

// UserMemoryPath is where the user memory lives: $RELAYX_HOME/memory.json when
// RELAYX_HOME is set, otherwise relayx/memory.json in the user's config folder
// (~/.config on Linux, ~/Library/Application Support on macOS, %AppData% on
// Windows).
func UserMemoryPath() (string, error) {
	if dir := os.Getenv("RELAYX_HOME"); dir != "" {
		return filepath.Join(dir, "memory.json"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot find your config folder for the global memory: %w; set RELAYX_HOME to a folder relayx may use", err)
	}
	return filepath.Join(dir, "relayx", "memory.json"), nil
}

// UserStore reads and writes the user memory file.
type UserStore struct {
	Path string
}

// NewUserStore returns a store for the user memory at path. An empty path
// gives a store that holds nothing and refuses writes.
func NewUserStore(path string) *UserStore {
	return &UserStore{Path: path}
}

// DefaultUserStore is the store at UserMemoryPath. When there is no config
// folder it has no path: it reads as empty and refuses writes with a clear
// error.
func DefaultUserStore() *UserStore {
	path, _ := UserMemoryPath()
	return NewUserStore(path)
}

// Load returns the user memory, or an empty one when there is none yet.
func (u *UserStore) Load() (*UserMemory, error) {
	m := &UserMemory{Version: 1}
	if u == nil || u.Path == "" {
		return m, nil
	}
	data, err := os.ReadFile(u.Path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, fmt.Errorf("%s is not valid relayx memory: %w", u.Path, err)
	}
	return m, nil
}

// Prefs returns the remembered preferences, or none when the file cannot be
// read. Prompts use it: a broken memory file must not stop a run.
func (u *UserStore) Prefs() []Note {
	m, err := u.Load()
	if err != nil {
		return nil
	}
	return m.Prefs
}

// Update loads the user memory, applies fn and writes the result under a lock.
func (u *UserStore) Update(fn func(*UserMemory) error) (*UserMemory, error) {
	if u == nil || u.Path == "" {
		return nil, errors.New("no place for the global memory; set RELAYX_HOME to a folder relayx may use")
	}
	if err := os.MkdirAll(filepath.Dir(u.Path), 0o755); err != nil {
		return nil, err
	}
	unlock, err := lock(u.Path)
	if err != nil {
		return nil, err
	}
	defer unlock()
	m, err := u.Load()
	if err != nil {
		return nil, err
	}
	if err := fn(m); err != nil {
		return nil, err
	}
	return m, writeJSON(u.Path, m)
}

// Remember adds a preference unless it is already there.
func (m *UserMemory) Remember(n Note) {
	m.Prefs = remember(m.Prefs, n)
}
