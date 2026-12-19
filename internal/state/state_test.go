package state

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

func tempStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(filepath.Join(t.TempDir(), "state.json"))
}

func TestLoadWithoutFileIsEmpty(t *testing.T) {
	s, err := tempStore(t).Load()
	if err != nil {
		t.Fatal(err)
	}
	if s.Goal != "" || s.Status != StatusIdle {
		t.Fatalf("want empty idle state, got %+v", s)
	}
}

func TestUpdateRoundTrip(t *testing.T) {
	st := tempStore(t)
	if _, err := st.Update(func(s *State) error {
		s.Goal = "add login"
		s.SetPlan([]string{"schema", " ", "handler"})
		return s.UpdateStep(1, Done, "")
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Goal != "add login" {
		t.Errorf("goal = %q", got.Goal)
	}
	if len(got.Plan) != 2 || got.Plan[0].Status != Done || got.Plan[1].ID != 2 {
		t.Errorf("plan = %+v", got.Plan)
	}
	if got.UpdatedAt.IsZero() {
		t.Error("UpdatedAt not set")
	}
}

func TestUpdateErrorWritesNothing(t *testing.T) {
	st := tempStore(t)
	st.Update(func(s *State) error { s.Goal = "keep"; return nil })
	if _, err := st.Update(func(s *State) error {
		s.Goal = "lost"
		return s.UpdateStep(9, Done, "")
	}); err == nil {
		t.Fatal("want an error for a missing step")
	}
	got, _ := st.Load()
	if got.Goal != "keep" {
		t.Errorf("goal = %q, want it unchanged", got.Goal)
	}
}

func TestUpdateStepRejectsUnknownStatus(t *testing.T) {
	s := New()
	s.SetPlan([]string{"one"})
	if err := s.UpdateStep(1, "finished", ""); err == nil {
		t.Fatal("want an error for an unknown status")
	}
}

func TestTouchFileKeepsOneEntryPerPath(t *testing.T) {
	s := New()
	now := time.Now()
	s.TouchFile("a.go", "first", "claude", now)
	s.TouchFile("b.go", "other", "claude", now)
	s.TouchFile("a.go", "second", "codex", now)
	if len(s.Files) != 2 {
		t.Fatalf("files = %+v", s.Files)
	}
	if last := s.Files[1]; last.Path != "a.go" || last.Note != "second" || last.By != "codex" {
		t.Errorf("last = %+v", last)
	}
}

// Agents and the supervisor write at the same time; no write may be lost.
func TestConcurrentUpdatesAllLand(t *testing.T) {
	st := tempStore(t)
	const writers = 24
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := st.Update(func(s *State) error {
				s.Notes = append(s.Notes, Note{Text: "n"})
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Notes) != writers {
		t.Fatalf("got %d notes, want %d", len(got.Notes), writers)
	}
}

func TestBriefCarriesWhatTheNextAgentNeeds(t *testing.T) {
	s := New()
	s.Goal = "add login"
	s.SetPlan([]string{"schema", "handler", "tests"})
	s.UpdateStep(1, Done, "")
	s.UpdateStep(2, Doing, "")
	s.Checkpoint = &Checkpoint{Summary: "schema migrated", Next: "write the handler", By: "claude"}
	s.Decisions = append(s.Decisions, Decision{Text: "use sessions, not JWT", Why: "simpler revocation"})
	s.TouchFile("auth/handler.go", "login handler goes here", "claude", time.Now())
	s.Attempts = append(s.Attempts, Attempt{What: "bcrypt cost 14", Why: "tests time out"})
	s.Handoffs = append(s.Handoffs, Handoff{From: "claude", To: "codex", Reason: "hit a usage or rate limit",
		Changed: []string{" M auth/schema.sql"}, Tail: "raw output"})

	b := Brief(s, nil, DefaultBrief)
	for _, want := range []string{
		"add login", "claude stopped: hit a usage or rate limit", "schema migrated", "Next: write the handler",
		"[x] 1. schema", "[~] 2. handler", "[ ] 3. tests",
		"use sessions, not JWT: simpler revocation", "auth/handler.go: login handler goes here",
		"bcrypt cost 14: tests time out", " M auth/schema.sql",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("brief is missing %q\n%s", want, b)
		}
	}
	if strings.Contains(b, "raw output") {
		t.Error("raw output should be left out when there is a checkpoint")
	}
}

func TestBriefFallsBackToOutputWithoutCheckpoint(t *testing.T) {
	s := New()
	s.Goal = "x"
	s.Handoffs = append(s.Handoffs, Handoff{From: "claude", Reason: "r", Tail: "line one\nline two"})
	if b := Brief(s, nil, DefaultBrief); !strings.Contains(b, "line two") {
		t.Errorf("want the output tail in the brief\n%s", b)
	}
}

func TestBriefKeepsNewestWhenCapped(t *testing.T) {
	s := New()
	for _, d := range []string{"old", "mid", "new"} {
		s.Decisions = append(s.Decisions, Decision{Text: d})
	}
	b := Brief(s, nil, BriefOptions{MaxDecisions: 2})
	if strings.Contains(b, "- old") || !strings.Contains(b, "- new") || !strings.Contains(b, "1 older entries left out") {
		t.Errorf("unexpected capping\n%s", b)
	}
}

func TestBriefQuotaLineForIncomingAgent(t *testing.T) {
	s := New()
	s.Goal = "x"
	s.Handoffs = append(s.Handoffs, Handoff{From: "claude", To: "codex", Reason: "r"})
	s.SetUsage(usage.Snapshot{Agent: "codex", Available: true, Windows: []usage.Window{{Name: "session", UsedPercent: 34}, {Name: "weekly", UsedPercent: 61.4}}})
	s.SetUsage(usage.Snapshot{Agent: "claude", Available: true, Windows: []usage.Window{{Name: "weekly", UsedPercent: 91}}})
	if b := Brief(s, nil, DefaultBrief); strings.Contains(b, "Your quota") {
		t.Errorf("no active agent: want no quota line\n%s", b)
	}
	s.Active = "codex"
	if b := Brief(s, nil, DefaultBrief); !strings.Contains(b, "Your quota: session 34% used, weekly 61% used.") {
		t.Errorf("want codex's quota line\n%s", b)
	}
	s.Active = "gemini"
	if b := Brief(s, nil, DefaultBrief); strings.Contains(b, "Your quota") {
		t.Errorf("no reading for gemini: want no quota line\n%s", b)
	}
}

func TestRestatingThePlanKeepsFinishedSteps(t *testing.T) {
	s := New()
	s.SetPlan([]string{"write style.css", "write index.html", "write posts"})
	s.UpdateStep(1, Done, "")
	s.UpdateStep(2, Doing, "")
	s.SetPlan([]string{"Write style.css", "write index.html", "check links"})
	got := []string{s.Plan[0].Status, s.Plan[1].Status, s.Plan[2].Status}
	if got[0] != Done || got[1] != Doing || got[2] != Todo {
		t.Errorf("statuses = %v", got)
	}
}
