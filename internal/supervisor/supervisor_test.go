package supervisor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/baton/internal/config"
	"github.com/saurabhraghuvanshii/baton/internal/project"
	"github.com/saurabhraghuvanshii/baton/internal/state"
)

// The test binary doubles as a fake coding agent: when BATON_TEST_AGENT is
// set it plays that part and exits, instead of running the tests.
func TestMain(m *testing.M) {
	if part := os.Getenv("BATON_TEST_AGENT"); part != "" {
		os.Exit(fakeAgent(part))
	}
	os.Exit(m.Run())
}

func fakeAgent(part string) int {
	store := state.NewStore(project.At(os.Getenv("BATON_ROOT")).State)
	if out := os.Getenv("BATON_TEST_PROMPT_OUT"); out != "" && len(os.Args) > 1 {
		os.WriteFile(out, []byte(os.Args[1]), 0o644)
	}
	switch part {
	case "ok":
		fmt.Println("All done.")
		return 0
	case "limit":
		fmt.Println("Reading files...")
		fmt.Fprintln(os.Stderr, "\x1b[31mYou've hit your usage limit.\x1b[0m Try again at 5pm.")
		return 1
	case "limit-clean-exit":
		fmt.Println("Claude usage limit reached. Your limit resets at 5pm.")
		return 0
	case "weak-limit":
		fmt.Println("API error: 429 Too Many Requests")
		return 1
	case "checkpoint-then-limit":
		store.Update(func(s *state.State) error {
			s.SetPlan([]string{"schema", "handler"})
			s.UpdateStep(1, state.Done, "")
			s.Checkpoint = &state.Checkpoint{Summary: "schema migrated", Next: "write the handler", By: os.Getenv("BATON_AGENT")}
			return nil
		})
		fmt.Println("quota exceeded")
		return 1
	case "talks-about-limits":
		fmt.Println("Added the rate limit middleware and a usage limit banner.")
		fmt.Println("Updated the docs.")
		fmt.Println("Ran the tests.")
		fmt.Println("Everything passes.")
		return 0
	case "ask":
		store.Update(func(s *state.State) error {
			s.HandoffRequest = &state.Request{Reason: "context nearly full"}
			return nil
		})
		return 0
	case "fail":
		fmt.Println("panic: boom")
		return 3
	case "sleep":
		time.Sleep(30 * time.Second)
		return 0
	}
	fmt.Println("unknown part", part)
	return 99
}

type fixture struct {
	t     *testing.T
	sup   *Supervisor
	out   *bytes.Buffer
	paths project.Paths
}

// setup builds a project whose chain is the given fake agents, named a1, a2...
func setup(t *testing.T, parts ...string) *fixture {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	paths := project.At(t.TempDir())
	os.MkdirAll(paths.Dir, 0o755)
	cfg := config.Default()
	cfg.Chain = nil
	cfg.GraceSeconds = 1
	for i, part := range parts {
		name := fmt.Sprintf("a%d", i+1)
		agent := config.Agent{
			Command: self,
			Args:    []string{config.PromptPlaceholder},
			Env: map[string]string{
				"BATON_TEST_AGENT":      part,
				"BATON_TEST_PROMPT_OUT": filepath.Join(paths.Dir, name+".prompt"),
			},
		}
		if part == "missing" {
			agent.Command = "baton-test-agent-that-does-not-exist"
		}
		cfg.Agents[name] = agent
		cfg.Chain = append(cfg.Chain, name)
	}
	out := &bytes.Buffer{}
	return &fixture{t: t, sup: New(paths, cfg, out), out: out, paths: paths}
}

func (f *fixture) state() *state.State {
	f.t.Helper()
	s, err := f.sup.Store.Load()
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) prompt(agent string) string {
	data, _ := os.ReadFile(filepath.Join(f.paths.Dir, agent+".prompt"))
	return string(data)
}

func TestLimitPassesTheTaskToTheNextAgent(t *testing.T) {
	f := setup(t, "checkpoint-then-limit", "ok")
	res, err := f.sup.Run(context.Background(), Options{Task: "add login"})
	if err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if res.Status != state.StatusDone || res.Agent != "a2" || res.Handoffs != 1 {
		t.Errorf("outcome = %+v", res)
	}
	st := f.state()
	if len(st.Handoffs) != 1 || st.Handoffs[0].From != "a1" || st.Handoffs[0].To != "a2" {
		t.Fatalf("handoffs = %+v", st.Handoffs)
	}
	if st.Checkpoint == nil || st.Checkpoint.By != "a1" {
		t.Errorf("checkpoint should come from a1 via BATON_AGENT: %+v", st.Checkpoint)
	}

	first, second := f.prompt("a1"), f.prompt("a2")
	if !strings.HasPrefix(first, "add login") || strings.Contains(first, "# Baton brief") {
		t.Errorf("the first agent should get the task, not a brief:\n%s", first)
	}
	for _, want := range []string{"taking over", "a1", "hit a usage or rate limit", "# Baton brief", "add login",
		"schema migrated", "Next: write the handler", "[x] 1. schema", "[ ] 2. handler"} {
		if !strings.Contains(second, want) {
			t.Errorf("the second agent's prompt is missing %q:\n%s", want, second)
		}
	}
}

func TestEveryAgentOutOfQuotaEndsExhausted(t *testing.T) {
	f := setup(t, "limit", "limit-clean-exit")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err == nil || res.Status != state.StatusExhausted {
		t.Fatalf("outcome = %+v, err = %v", res, err)
	}
	st := f.state()
	if len(st.Handoffs) != 2 || st.Handoffs[1].To != "" || st.Status != state.StatusExhausted {
		t.Errorf("state = %+v", st)
	}
	if st.Goal != "t" {
		t.Error("the task must survive so it can be continued later")
	}
}

func TestWeakPatternCountsOnlyWithAnErrorExit(t *testing.T) {
	f := setup(t, "weak-limit", "ok")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Handoffs != 1 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestFinishedAgentThatMentionsLimitsIsNotAHandoff(t *testing.T) {
	f := setup(t, "talks-about-limits", "ok")
	res, err := f.sup.Run(context.Background(), Options{Task: "build a rate limiter"})
	if err != nil || res.Status != state.StatusDone || res.Agent != "a1" || res.Handoffs != 0 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestAgentCanAskToBeRelieved(t *testing.T) {
	f := setup(t, "ask", "ok")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" {
		t.Fatalf("outcome = %+v, err = %v", res, err)
	}
	st := f.state()
	if !strings.Contains(st.Handoffs[0].Reason, "context nearly full") || st.HandoffRequest != nil {
		t.Errorf("state = %+v", st)
	}
}

func TestErrorStopsUnlessConfiguredToHandOff(t *testing.T) {
	f := setup(t, "fail", "ok")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err == nil || res.Status != state.StatusFailed || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("outcome = %+v, err = %v", res, err)
	}

	f = setup(t, "fail", "ok")
	f.sup.Cfg.OnError = "handoff"
	res, err = f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Status != state.StatusDone || res.Agent != "a2" {
		t.Fatalf("with on_error=handoff: outcome = %+v, err = %v", res, err)
	}
}

func TestMissingAgentsAreSkipped(t *testing.T) {
	f := setup(t, "missing", "limit", "missing", "ok")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a4" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if st := f.state(); st.Handoffs[0].From != "a2" || st.Handoffs[0].To != "a4" {
		t.Errorf("handoff = %+v", st.Handoffs[0])
	}

	f = setup(t, "missing")
	if _, err := f.sup.Run(context.Background(), Options{Task: "t"}); err == nil || !strings.Contains(err.Error(), "is installed") {
		t.Errorf("want a clear error when nothing is installed, got %v", err)
	}
}

func TestTimeBudgetHandsOff(t *testing.T) {
	f := setup(t, "sleep", "ok")
	a := f.sup.Cfg.Agents["a1"]
	a.MaxMinutes = 1
	f.sup.Cfg.Agents["a1"] = a
	f.sup.minute = 50 * time.Millisecond

	began := time.Now()
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if time.Since(began) > 10*time.Second {
		t.Error("the sleeping agent was not stopped promptly")
	}
	if st := f.state(); !strings.Contains(st.Handoffs[0].Reason, "time budget") {
		t.Errorf("reason = %q", st.Handoffs[0].Reason)
	}
}

func TestInterruptStopsAndTheNextRunResumesTheSameAgent(t *testing.T) {
	f := setup(t, "limit", "sleep")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// Cancel once the second agent is the active one.
		for i := 0; i < 500; i++ {
			if st, err := f.sup.Store.Load(); err == nil && st.Active == "a2" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	res, err := f.sup.Run(ctx, Options{Task: "t"})
	if err != nil || res.Status != state.StatusStopped {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}

	// Continue with no task: it should go straight back to a2, not a1.
	a := f.sup.Cfg.Agents["a2"]
	a.Env["BATON_TEST_AGENT"] = "ok"
	res, err = f.sup.Run(context.Background(), Options{})
	if err != nil || res.Status != state.StatusDone || res.Agent != "a2" {
		t.Fatalf("resume: outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.prompt("a2"), "# Baton brief") {
		t.Error("a resumed agent should get the brief")
	}
}

func TestSecondTaskNeedsNewFlag(t *testing.T) {
	f := setup(t, "fail")
	f.sup.Run(context.Background(), Options{Task: "first"})

	if _, err := f.sup.Run(context.Background(), Options{Task: "second"}); err == nil || !strings.Contains(err.Error(), "still in progress") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if f.state().Goal != "first" {
		t.Error("the first task must be untouched")
	}
	f.sup.Cfg.Agents["a1"].Env["BATON_TEST_AGENT"] = "ok"
	if _, err := f.sup.Run(context.Background(), Options{Task: "second", New: true}); err != nil {
		t.Fatal(err)
	}
	if st := f.state(); st.Goal != "second" || len(st.Handoffs) != 0 {
		t.Errorf("state = %+v", st)
	}
}

func TestNothingToContinue(t *testing.T) {
	f := setup(t, "ok")
	if _, err := f.sup.Run(context.Background(), Options{}); err == nil {
		t.Fatal("want an error when there is no task")
	}
}

func TestDryRunStartsNothingAndWritesNothing(t *testing.T) {
	f := setup(t, "ok")
	if _, err := f.sup.Run(context.Background(), Options{Task: "t", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.paths.State); !os.IsNotExist(err) {
		t.Error("dry run wrote state")
	}
	if f.prompt("a1") != "" {
		t.Error("dry run started the agent")
	}
	if !strings.Contains(f.out.String(), "<prompt>") {
		t.Errorf("dry run should show the command:\n%s", f.out)
	}
}

func TestPromptCanGoToStdin(t *testing.T) {
	argv, viaStdin := buildArgs(config.Agent{Args: []string{"exec", config.PromptPlaceholder, "--file", config.PromptFilePlaceholder}, PromptVia: "stdin"}, "hello", "/tmp/p.md")
	if !viaStdin || strings.Join(argv, " ") != "exec --file /tmp/p.md" {
		t.Errorf("argv = %v, stdin = %v", argv, viaStdin)
	}
}
