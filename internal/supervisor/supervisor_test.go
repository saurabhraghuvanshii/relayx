package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/config"
	"github.com/saurabhraghuvanshii/relayx/internal/project"
	"github.com/saurabhraghuvanshii/relayx/internal/state"
	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// The test binary doubles as a fake coding agent: when RELAYX_TEST_AGENT is
// set it plays that part and exits, instead of running the tests.
func TestMain(m *testing.M) {
	if part := os.Getenv("RELAYX_TEST_AGENT"); part != "" {
		os.Exit(fakeAgent(part))
	}
	os.Exit(m.Run())
}

func fakeAgent(part string) int {
	store := state.NewStore(project.At(os.Getenv("RELAYX_ROOT")).State)
	if out := os.Getenv("RELAYX_TEST_PROMPT_OUT"); out != "" && len(os.Args) > 1 {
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
			s.Checkpoint = &state.Checkpoint{Summary: "schema migrated", Next: "write the handler", By: os.Getenv("RELAYX_AGENT")}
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
	case "limit-once":
		marker := filepath.Join(os.Getenv("RELAYX_ROOT"), ".relayx", "limit-once")
		if _, err := os.Stat(marker); err != nil {
			os.WriteFile(marker, nil, 0o644)
			fmt.Println("You've hit your usage limit.")
			return 1
		}
		fmt.Println("All done.")
		return 0
	case "fail":
		fmt.Println("panic: boom")
		return 3
	case "sleep":
		time.Sleep(30 * time.Second)
		return 0
	case "stream-ok", "stream-soft", "stream-error", "stream-deaf":
		return fakeStreamAgent(part, store)
	case "app-ok", "app-soft", "app-refuse":
		return fakeAppServer(part, store)
	case "acp-ok", "acp-slow":
		return fakeACP(part, store)
	}
	fmt.Println("unknown part", part)
	return 99
}

// fakeStreamAgent speaks Claude Code's stream-json protocol.
func fakeStreamAgent(part string, store *state.Store) int {
	in := bufio.NewScanner(os.Stdin)
	emit := func(v string) { fmt.Println(v) }
	if !in.Scan() || !strings.Contains(in.Text(), `"type":"user"`) {
		fmt.Println("expected the prompt as a user message")
		return 2
	}
	emit(`{"type":"system","subtype":"init"}`)
	emit(`{"type":"assistant","message":{"content":[{"type":"text","text":"Looking at the code."},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`)
	switch part {
	case "stream-ok":
		emit(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":0.2,"resetsAt":1798110000,"status":"allowed"}}}}`)
		emit(`{"type":"result","subtype":"success","is_error":false,"result":"All done."}`)
	case "stream-error":
		emit(`{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1798110000"}`)
	case "stream-soft", "stream-deaf":
		emit(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","unifiedWindows":{"five_hour":{"utilization":0.95,"resetsAt":1798110000,"status":"allowed_warning"}}}}`)
		if part == "stream-deaf" {
			time.Sleep(30 * time.Second)
			return 0
		}
		for in.Scan() {
			line := in.Text()
			switch {
			case strings.Contains(line, `"interrupt"`):
				emit(`{"type":"control_response","response":{"subtype":"success","request_id":"relayx-stop"}}`)
				emit(`{"type":"result","subtype":"error_during_execution","is_error":true}`)
			case strings.Contains(line, "Stop now"):
				store.Update(func(s *state.State) error {
					s.Checkpoint = &state.Checkpoint{Summary: "half done, stopped cleanly", By: os.Getenv("RELAYX_AGENT")}
					return nil
				})
				emit(`{"type":"assistant","message":{"content":[{"type":"text","text":"Checkpoint written."}]}}`)
				emit(`{"type":"result","subtype":"success","is_error":false,"result":"Checkpoint written."}`)
			}
		}
		return 0
	}
	for in.Scan() {
	}
	return 0
}

func (f *fixture) stream(agent string) {
	a := f.sup.Cfg.Agents[agent]
	a.StreamJSON = true
	f.sup.Cfg.Agents[agent] = a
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
				"RELAYX_TEST_AGENT":      part,
				"RELAYX_TEST_PROMPT_OUT": filepath.Join(paths.Dir, name+".prompt"),
			},
		}
		if part == "missing" {
			agent.Command = "relayx-test-agent-that-does-not-exist"
		}
		cfg.Agents[name] = agent
		cfg.Chain = append(cfg.Chain, name)
	}
	out := &bytes.Buffer{}
	sup := New(paths, cfg, out)
	// Never read the person's real global memory in a test.
	sup.User = state.NewUserStore(filepath.Join(t.TempDir(), "memory.json"))
	return &fixture{t: t, sup: sup, out: out, paths: paths}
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
		t.Errorf("checkpoint should come from a1 via RELAYX_AGENT: %+v", st.Checkpoint)
	}

	first, second := f.prompt("a1"), f.prompt("a2")
	if !strings.HasPrefix(first, "add login") || strings.Contains(first, "# relayx brief") {
		t.Errorf("the first agent should get the task, not a brief:\n%s", first)
	}
	for _, want := range []string{"taking over", "a1", "hit a usage or rate limit", "# relayx brief", "add login",
		"schema migrated", "Next: write the handler", "[x] 1. schema", "[ ] 2. handler"} {
		if !strings.Contains(second, want) {
			t.Errorf("the second agent's prompt is missing %q:\n%s", want, second)
		}
	}
}

func TestNewTaskStartsWithWhatRelayxRemembers(t *testing.T) {
	f := setup(t, "ok")
	f.sup.Store.Update(func(s *state.State) error {
		s.Goal = "old task"
		s.Notes = []state.Note{{Text: "old note"}}
		s.SetAbout("relayx: a Go CLI that hands tasks between agents")
		s.Remember(state.Note{Text: "run make test"})
		return nil
	})
	f.sup.User.Update(func(m *state.UserMemory) error {
		m.Remember(state.Note{Text: "prefers the Go standard library"})
		return nil
	})
	if _, err := f.sup.Run(context.Background(), Options{Task: "add login", New: true, DryRun: true}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if dry := f.out.String(); !strings.Contains(dry, "a Go CLI") || !strings.Contains(dry, "run make test") {
		t.Errorf("the dry run should show the same prompt:\n%s", dry)
	}
	if _, err := f.sup.Run(context.Background(), Options{Task: "add login", New: true}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	got := f.prompt("a1")
	for _, want := range []string{"add login", "## This project", "a Go CLI", "run make test", "prefers the Go standard library", "scope user"} {
		if !strings.Contains(got, want) {
			t.Errorf("first prompt is missing %q:\n%s", want, got)
		}
	}
	st := f.state()
	if st.About == "" || len(st.Memory) != 1 || len(st.Notes) != 0 {
		t.Errorf("a new task should keep the summary and memory and drop the notes: %+v", st)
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
	if _, err := f.sup.Run(context.Background(), Options{Task: "t"}); err == nil || !strings.Contains(err.Error(), "can start now") {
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
	a.Env["RELAYX_TEST_AGENT"] = "ok"
	res, err = f.sup.Run(context.Background(), Options{})
	if err != nil || res.Status != state.StatusDone || res.Agent != "a2" {
		t.Fatalf("resume: outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.prompt("a2"), "# relayx brief") {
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
	f.sup.Cfg.Agents["a1"].Env["RELAYX_TEST_AGENT"] = "ok"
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

// fakeProbe returns its readings in turn and then repeats the last one.
type fakeProbe struct {
	mu    sync.Mutex
	reads []float64 // used percent per read; < 0 means the read fails
	block bool
	n     int
}

func (p *fakeProbe) Read(ctx context.Context) (usage.Snapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pct := p.reads[min(p.n, len(p.reads)-1)]
	p.n++
	if pct < 0 {
		return usage.Snapshot{}, errors.New("probe broke")
	}
	return usage.Snapshot{Available: true, Blocked: p.block, At: time.Now(), Windows: []usage.Window{
		{Name: "session", UsedPercent: pct, ResetsAt: time.Now().Add(time.Duration(pct) * time.Minute)},
	}}, nil
}

func (p *fakeProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

func TestAgentAtItsLimitIsSkipped(t *testing.T) {
	f := setup(t, "ok", "ok")
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{99}}, "a2": &fakeProbe{reads: []float64{10}}}
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" || res.Handoffs != 0 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.out.String(), "a1 is at its limit: session 99%") {
		t.Errorf("want the skip explained\n%s", f.out)
	}
	if st := f.state(); st.Usage["a1"].WorstPercent() != 99 || st.Usage["a2"].WorstPercent() != 10 {
		t.Errorf("usage not stored: %+v", st.Usage)
	}
}

func TestBlockedAgentIsSkippedWhateverItsPercent(t *testing.T) {
	f := setup(t, "ok", "ok")
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{40}, block: true}}
	if res, err := f.sup.Run(context.Background(), Options{Task: "t"}); err != nil || res.Agent != "a2" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestRisingUsageStopsTheAgentAndHandsOff(t *testing.T) {
	f := setup(t, "sleep", "ok")
	f.sup.second = 5 * time.Millisecond // poll every 600ms
	a1 := &fakeProbe{reads: []float64{50, 60, 95}}
	f.sup.Probes = map[string]usage.Probe{"a1": a1, "a2": &fakeProbe{reads: []float64{30}}}
	began := time.Now()
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" || res.Handoffs != 1 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if time.Since(began) > 15*time.Second {
		t.Errorf("the sleeping agent was not stopped early: %v", time.Since(began))
	}
	st := f.state()
	if !strings.Contains(st.Handoffs[0].Reason, "reached 95% of its session limit") {
		t.Errorf("reason = %q", st.Handoffs[0].Reason)
	}
	brief := f.prompt("a2")
	for _, want := range []string{"reached 95% of its session limit", "Your quota: session 30% used"} {
		if !strings.Contains(brief, want) {
			t.Errorf("a2's prompt is missing %q:\n%s", want, brief)
		}
	}
}

func TestFailingProbeChangesNothing(t *testing.T) {
	f := setup(t, "limit", "ok")
	f.sup.second = time.Millisecond
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{-1}}, "a2": &fakeProbe{reads: []float64{-1}}}
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" || res.Handoffs != 1 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.out.String(), "could not read a1's usage") {
		t.Errorf("want one line about the failed read\n%s", f.out)
	}
	if len(f.state().Usage) != 0 {
		t.Errorf("a failed read must store nothing: %+v", f.state().Usage)
	}
}

func TestExhaustedChainSaysWhenEachAgentResets(t *testing.T) {
	f := setup(t, "limit", "limit")
	// a1 resets in 80 minutes, a2 in 50: a2 is first back.
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{70, 80}}, "a2": &fakeProbe{reads: []float64{40, 50}}}
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err == nil || res.Status != state.StatusExhausted {
		t.Fatalf("outcome = %+v, err = %v", res, err)
	}
	out := f.out.String()
	if !strings.Contains(out, "a2 resets") || !strings.Contains(out, "the first back is a2") {
		t.Errorf("want reset times, soonest first\n%s", out)
	}
	if strings.Index(out, "a2 resets") > strings.Index(out, "a1 resets") {
		t.Errorf("a2 should be listed before a1\n%s", out)
	}
}

func TestDryRunStoresNoUsage(t *testing.T) {
	f := setup(t, "ok")
	p := &fakeProbe{reads: []float64{20}}
	f.sup.Probes = map[string]usage.Probe{"a1": p}
	if _, err := f.sup.Run(context.Background(), Options{Task: "t", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if p.count() != 1 || len(f.state().Usage) != 0 {
		t.Errorf("reads = %d, stored = %+v", p.count(), f.state().Usage)
	}
}

func TestHeadroomOrderStartsWithTheEmptiestAgent(t *testing.T) {
	f := setup(t, "ok", "ok", "ok")
	f.sup.Cfg.Order = "headroom"
	f.sup.Probes = map[string]usage.Probe{
		"a1": &fakeProbe{reads: []float64{80}},
		"a2": &fakeProbe{reads: []float64{40}, block: true},
		"a3": &fakeProbe{reads: []float64{20}},
	}
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a3" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.out.String(), "order by headroom: a3 (20%), a1 (80%), a2 (blocked)") {
		t.Errorf("want the order explained\n%s", f.out)
	}
	// One read per agent: choosing the order and checking a3 share it.
	if n := f.sup.Probes["a3"].(*fakeProbe).count(); n != 1 {
		t.Errorf("a3 read %d times", n)
	}
}

func TestWaitsForTheFirstResetThenCarriesOn(t *testing.T) {
	f := setup(t, "limit", "ok")
	f.sup.Cfg.WaitMinutes = 120
	// a2 reads 99% (skipped, resets in 99 minutes) until the wait, then 5%.
	a2 := &fakeProbe{reads: []float64{99, 99, 5}}
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{10, 100}}, "a2": a2}
	var slept time.Duration
	f.sup.sleep = func(ctx context.Context, d time.Duration) error { slept = d; return nil }
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Status != state.StatusDone || res.Agent != "a2" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if slept < 95*time.Minute || slept > 101*time.Minute {
		t.Errorf("slept %v, want about 100 minutes", slept)
	}
	if !strings.Contains(f.out.String(), "waiting until") {
		t.Errorf("want the wait announced\n%s", f.out)
	}
	if st := f.state(); st.Handoffs[0].To != "a2" {
		t.Errorf("handoff = %+v", st.Handoffs[0])
	}
}

func TestDoesNotWaitPastWaitMinutes(t *testing.T) {
	f := setup(t, "limit", "ok")
	f.sup.Cfg.WaitMinutes = 30
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{10, 100}}, "a2": &fakeProbe{reads: []float64{99}}}
	f.sup.sleep = func(context.Context, time.Duration) error { t.Error("should not sleep"); return nil }
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err == nil || res.Status != state.StatusExhausted {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.out.String(), "later than wait_minutes (30) allows") {
		t.Errorf("want the reason\n%s", f.out)
	}
}

func TestInterruptWhileWaitingKeepsTheTask(t *testing.T) {
	f := setup(t, "limit", "ok")
	f.sup.Cfg.WaitMinutes = 120
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{10, 100}}, "a2": &fakeProbe{reads: []float64{99}}}
	ctx, cancel := context.WithCancel(context.Background())
	f.sup.sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	res, _ := f.sup.Run(ctx, Options{Task: "t"})
	if res.Status != state.StatusStopped || f.state().Goal != "t" {
		t.Fatalf("outcome = %+v\n%s", res, f.out)
	}
}

func TestStreamAgentOutputIsRendered(t *testing.T) {
	f := setup(t, "stream-ok")
	f.stream("a1")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Status != state.StatusDone {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	out := f.out.String()
	for _, want := range []string{"Looking at the code.", "  > Bash: go test ./..."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, `"type"`) {
		t.Errorf("raw JSON reached the terminal\n%s", out)
	}
}

func TestStreamSoftStopAsksForACheckpoint(t *testing.T) {
	f := setup(t, "stream-soft", "ok")
	f.stream("a1")
	f.sup.second = 10 * time.Millisecond
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" || res.Handoffs != 1 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	st := f.state()
	if st.Checkpoint == nil || st.Checkpoint.Summary != "half done, stopped cleanly" || st.Checkpoint.By != "a1" {
		t.Errorf("checkpoint = %+v\n%s", st.Checkpoint, f.out)
	}
	if !strings.Contains(st.Handoffs[0].Reason, "reached 95% of its session limit") {
		t.Errorf("reason = %q", st.Handoffs[0].Reason)
	}
	if !strings.Contains(f.out.String(), "checkpoint written, stopping") {
		t.Errorf("want the soft stop reported\n%s", f.out)
	}
}

func TestStreamAgentThatIgnoresTheStopIsKilled(t *testing.T) {
	f := setup(t, "stream-deaf", "ok")
	f.stream("a1")
	f.sup.second = 10 * time.Millisecond
	began := time.Now()
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if time.Since(began) > 15*time.Second {
		t.Errorf("took %v", time.Since(began))
	}
}

func TestStreamErrorResultIsALimit(t *testing.T) {
	f := setup(t, "stream-error", "ok")
	f.stream("a1")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" || !strings.Contains(f.state().Handoffs[0].Reason, "usage or rate limit") {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestWithFlagsAddsOnlyMissingOnes(t *testing.T) {
	got := withFlags([]string{"-p", "--verbose"}, streamFlags)
	if strings.Join(got, " ") != "-p --verbose --input-format stream-json --output-format stream-json" {
		t.Errorf("got %v", got)
	}
}
