// Package state is the shared task memory every agent reads and writes.
//
// It is one JSON file. Agents change it through the MCP server, the supervisor
// changes it directly, and both go through Store.Update so writes never tear.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// Step statuses.
const (
	Todo    = "todo"
	Doing   = "doing"
	Done    = "done"
	Dropped = "dropped"
)

// Run statuses.
const (
	StatusIdle      = "idle"
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusExhausted = "exhausted" // every agent in the chain hit its limit
	StatusStopped   = "stopped"   // the person interrupted the run
)

type Step struct {
	ID     int    `json:"id"`
	Text   string `json:"text"`
	Status string `json:"status"`
}

type Decision struct {
	Text string    `json:"text"`
	Why  string    `json:"why,omitempty"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

type FileNote struct {
	Path string    `json:"path"`
	Note string    `json:"note,omitempty"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

type Attempt struct {
	What string    `json:"what"`
	Why  string    `json:"why,omitempty"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

type Note struct {
	Text string    `json:"text"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

// Checkpoint is "where things stand right now". There is only ever one: each
// new checkpoint replaces the last, so the brief stays small.
type Checkpoint struct {
	Summary string    `json:"summary"`
	Next    string    `json:"next,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

// Handoff records one switch from an agent to the next.
type Handoff struct {
	From   string    `json:"from"`
	To     string    `json:"to,omitempty"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	// Changed is `git status --porcelain` at the moment of the switch.
	Changed []string `json:"changed,omitempty"`
	// Tail is the end of the outgoing agent's output.
	Tail string `json:"tail,omitempty"`
}

// Request is an agent asking to be relieved.
type Request struct {
	Reason string    `json:"reason"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

// State is the whole shared memory for one task.
type State struct {
	Version    int         `json:"version"`
	Session    string      `json:"session,omitempty"`
	Goal       string      `json:"goal,omitempty"`
	Status     string      `json:"status"`
	Active     string      `json:"active,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	Plan       []Step      `json:"plan,omitempty"`
	Decisions  []Decision  `json:"decisions,omitempty"`
	Files      []FileNote  `json:"files,omitempty"`
	Attempts   []Attempt   `json:"attempts,omitempty"`
	Notes      []Note      `json:"notes,omitempty"`
	// About is a short summary of what the project is. Like Memory, it
	// outlives the task.
	About string `json:"about,omitempty"`
	// Memory is facts about the project that outlive the task: a new task
	// and `relayx reset` keep them.
	Memory []Note `json:"memory,omitempty"`
	// Messages are what the person said in an interactive run.
	Messages       []Note    `json:"messages,omitempty"`
	Handoffs       []Handoff `json:"handoffs,omitempty"`
	HandoffRequest *Request  `json:"handoff_request,omitempty"`
	// Usage is the latest quota reading per agent. It outlives the task.
	Usage     map[string]usage.Snapshot `json:"usage,omitempty"`
	UpdatedAt time.Time                 `json:"updated_at"`
}

// MaxMemory is how many facts a memory holds; the oldest go first.
const MaxMemory = 100

// MaxAbout caps the project summary, which goes into every prompt.
const MaxAbout = 600

// Remember adds a fact to the project memory unless it is already there.
func (s *State) Remember(n Note) {
	s.Memory = remember(s.Memory, n)
}

// SetAbout replaces the project summary.
func (s *State) SetAbout(text string) {
	s.About = clipText(strings.TrimSpace(text), MaxAbout)
}

// Lasting returns a fresh state that keeps only what outlives a task: the
// project summary, the project memory and the usage readings.
func (s *State) Lasting() *State {
	n := New()
	n.About, n.Memory, n.Usage = s.About, s.Memory, s.Usage
	return n
}

func remember(list []Note, n Note) []Note {
	n.Text = strings.TrimSpace(n.Text)
	for _, m := range list {
		if strings.EqualFold(strings.TrimSpace(m.Text), n.Text) {
			return list
		}
	}
	list = append(list, n)
	if len(list) > MaxMemory {
		list = list[len(list)-MaxMemory:]
	}
	return list
}

// maxMessages is how many of the person's messages the state keeps.
const maxMessages = 20

// AddMessage records something the person said, keeping the newest.
func (s *State) AddMessage(text string, at time.Time) {
	s.Messages = append(s.Messages, Note{Text: text, By: "person", At: at})
	if len(s.Messages) > maxMessages {
		s.Messages = s.Messages[len(s.Messages)-maxMessages:]
	}
}

// SetUsage stores an agent's latest quota reading.
func (s *State) SetUsage(snap usage.Snapshot) {
	if s.Usage == nil {
		s.Usage = map[string]usage.Snapshot{}
	}
	s.Usage[snap.Agent] = snap
}

// New returns an empty state.
func New() *State {
	return &State{Version: 1, Status: StatusIdle}
}

// SetPlan replaces the plan. Steps are numbered from 1 and start as todo,
// except a step that was already in the plan with the same wording: it keeps
// its status, so an agent taking over can restate the plan without undoing
// the work before it.
func (s *State) SetPlan(steps []string) {
	was := map[string]string{}
	for _, st := range s.Plan {
		was[strings.ToLower(strings.TrimSpace(st.Text))] = st.Status
	}
	s.Plan = nil
	for _, text := range steps {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		status := Todo
		if old, ok := was[strings.ToLower(text)]; ok {
			status = old
		}
		s.Plan = append(s.Plan, Step{ID: len(s.Plan) + 1, Text: text, Status: status})
	}
}

// UpdateStep changes a step's status and, when text is not empty, its wording.
func (s *State) UpdateStep(id int, status, text string) error {
	switch status {
	case "", Todo, Doing, Done, Dropped:
	default:
		return fmt.Errorf("status must be todo, doing, done or dropped, not %q", status)
	}
	for i := range s.Plan {
		if s.Plan[i].ID != id {
			continue
		}
		if status != "" {
			s.Plan[i].Status = status
		}
		if t := strings.TrimSpace(text); t != "" {
			s.Plan[i].Text = t
		}
		return nil
	}
	return fmt.Errorf("no step %d in the plan (it has %d steps)", id, len(s.Plan))
}

// TouchFile records why a file matters. A path is listed once: a later note
// replaces the earlier one and moves the file to the end of the list.
func (s *State) TouchFile(path, note, by string, at time.Time) {
	path = filepath.ToSlash(strings.TrimSpace(path))
	kept := s.Files[:0]
	for _, f := range s.Files {
		if f.Path != path {
			kept = append(kept, f)
		}
	}
	s.Files = append(kept, FileNote{Path: path, Note: strings.TrimSpace(note), By: by, At: at})
}

// Store reads and writes one state file.
type Store struct {
	Path string
	// Now is the clock; tests replace it.
	Now func() time.Time
}

// NewStore returns a store for the state file at path.
func NewStore(path string) *Store {
	return &Store{Path: path, Now: time.Now}
}

// Load returns the current state, or an empty one when the file does not exist yet.
func (st *Store) Load() (*State, error) {
	data, err := os.ReadFile(st.Path)
	if errors.Is(err, os.ErrNotExist) {
		return New(), nil
	}
	if err != nil {
		return nil, err
	}
	s := New()
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("%s is not valid state: %w", st.Path, err)
	}
	return s, nil
}

// Update loads the state, applies fn and writes the result, all under a lock.
// If fn returns an error nothing is written.
func (st *Store) Update(fn func(*State) error) (*State, error) {
	unlock, err := lock(st.Path)
	if err != nil {
		return nil, err
	}
	defer unlock()

	s, err := st.Load()
	if err != nil {
		return nil, err
	}
	if err := fn(s); err != nil {
		return nil, err
	}
	s.UpdatedAt = st.Now().UTC()
	if err := writeJSON(st.Path, s); err != nil {
		return nil, err
	}
	return s, nil
}

// writeJSON writes v to a temporary file and renames it over path, so a reader
// never sees half a file.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

const (
	lockWait  = 5 * time.Second
	lockStale = 10 * time.Second
)

// lock takes an exclusive lock by creating a lock file. A lock file left by a
// process that died is taken over once it is older than lockStale. Plain file
// creation is used instead of flock so the same code runs on Windows.
func lock(file string) (func(), error) {
	path := file + ".lock"
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		// On Windows, creating a file that another process is deleting fails
		// with "Access is denied" for a moment. Treat it as a held lock.
		if !errors.Is(err, os.ErrExist) && !errors.Is(err, os.ErrPermission) {
			return nil, err
		}
		if errors.Is(err, os.ErrPermission) && time.Now().After(deadline) {
			return nil, fmt.Errorf("cannot create lock file %s: %w; check the folder's permissions", path, err)
		}
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > lockStale {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("state is locked by another process (%s)", path)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
