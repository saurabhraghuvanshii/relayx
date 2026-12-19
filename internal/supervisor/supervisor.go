// Package supervisor runs coding agents one after another on the same task.
//
// It sits outside every agent, because an agent cannot see its own quota: only
// the program that started it sees how it ended. When an agent stops on a
// limit, the supervisor records the handoff and starts the next agent in the
// chain with a brief built from the shared state.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/baton/internal/config"
	"github.com/saurabhraghuvanshii/baton/internal/project"
	"github.com/saurabhraghuvanshii/baton/internal/state"
)

// Options are the choices a person makes for one `baton run`.
type Options struct {
	Task   string // empty means: continue the task already in the state
	New    bool   // replace an unfinished task
	From   string // start with this agent instead of the default
	DryRun bool   // show the command and prompt, start nothing
}

// Outcome is how a run ended.
type Outcome struct {
	Status   string // one of the state.Status* values
	Agent    string // the last agent that ran
	Handoffs int    // switches made during this run
}

// Supervisor runs agents for one project.
type Supervisor struct {
	Paths project.Paths
	Cfg   config.Config
	Store *state.Store
	Out   io.Writer
	// LookPath finds an agent's executable; tests replace it.
	LookPath func(string) (string, error)
	// minute is the unit of max_minutes; tests shorten it.
	minute time.Duration
}

// New returns a supervisor that prints to out.
func New(paths project.Paths, cfg config.Config, out io.Writer) *Supervisor {
	return &Supervisor{
		Paths:    paths,
		Cfg:      cfg,
		Store:    state.NewStore(paths.State),
		Out:      out,
		LookPath: exec.LookPath,
		minute:   time.Minute,
	}
}

func (s *Supervisor) say(format string, args ...any) {
	fmt.Fprintf(s.Out, "baton | "+format+"\n", args...)
}

// Run works on the task until an agent finishes it, the chain runs out, or ctx
// is cancelled.
func (s *Supervisor) Run(ctx context.Context, o Options) (Outcome, error) {
	st, err := s.Store.Load()
	if err != nil {
		return Outcome{}, err
	}
	task := strings.TrimSpace(o.Task)
	unfinished := st.Goal != "" && st.Status != state.StatusDone

	fresh := false
	switch {
	case task == "" && st.Goal == "":
		return Outcome{}, errors.New("there is no task to continue: run `baton run \"your task\"`")
	case task == "":
		// continue what is there
	case unfinished && !o.New && task != st.Goal:
		return Outcome{}, fmt.Errorf("a task is still in progress: %q\nRun `baton run` with no task to continue it, or add --new to replace it", st.Goal)
	case unfinished && task == st.Goal:
		// same task again: continue
	default:
		fresh = true
	}

	start, err := s.startIndex(st, o.From, fresh)
	if err != nil {
		return Outcome{}, err
	}
	idx := s.nextAvailable(start)
	if idx < 0 {
		return Outcome{}, fmt.Errorf("none of the agents in the chain (%s) is installed: run `baton agents` to see what was looked for", strings.Join(s.Cfg.Chain[start:], ", "))
	}

	if fresh {
		st = state.New()
		st.Goal = task
		st.Session = s.Store.Now().UTC().Format("20060102-150405")
	}
	if st.Session == "" {
		st.Session = s.Store.Now().UTC().Format("20060102-150405")
	}

	if o.DryRun {
		name := s.Cfg.Chain[idx]
		prompt := s.promptFor(st, fresh)
		argv, _ := buildArgs(s.Cfg.Agents[name], prompt, "<prompt file>")
		s.say("dry run: nothing is started and no state is written")
		s.say("agent:   %s", name)
		s.say("command: %s %s", s.Cfg.Agents[name].Command, strings.Join(quoteArgs(argv, prompt), " "))
		s.say("prompt (%d characters, about %d tokens):", len(prompt), state.EstimateTokens(prompt))
		fmt.Fprintln(s.Out, prompt)
		return Outcome{Status: st.Status, Agent: name}, nil
	}

	if fresh {
		goal, session := st.Goal, st.Session
		if _, err := s.Store.Update(func(cur *state.State) error {
			*cur = *state.New()
			cur.Goal, cur.Session = goal, session
			return nil
		}); err != nil {
			return Outcome{}, err
		}
	}

	out := Outcome{}
	first := fresh
	for turn := 1; ; turn++ {
		name := s.Cfg.Chain[idx]
		agent := s.Cfg.Agents[name]
		out.Agent = name

		st, err = s.Store.Update(func(cur *state.State) error {
			cur.Session = st.Session
			cur.Active = name
			cur.Status = state.StatusRunning
			cur.HandoffRequest = nil
			return nil
		})
		if err != nil {
			return out, err
		}
		prompt := s.promptFor(st, first)
		if first {
			s.say("starting %s on a new task", name)
		} else {
			s.say("starting %s with a brief of about %d tokens", name, state.EstimateTokens(prompt))
		}

		res := s.runAgent(ctx, turn, name, agent, prompt, st.Session)
		kind, reason := s.classify(ctx, name, agent, res)

		switch kind {
		case endDone:
			s.say("%s finished the task", name)
			return s.finish(out, state.StatusDone, nil)
		case endStopped:
			s.say("stopped. Run `baton run` to continue from the last checkpoint")
			return s.finish(out, state.StatusStopped, nil)
		case endFailed:
			if s.Cfg.OnError != "handoff" {
				s.say("%s %s", name, reason)
				return s.finish(out, state.StatusFailed, fmt.Errorf("%s %s", name, reason))
			}
		}

		next := s.nextAvailable(idx + 1)
		h := state.Handoff{
			From:    name,
			Reason:  reason,
			At:      s.Store.Now().UTC(),
			Changed: gitChanges(s.Paths.Root),
			Tail:    strings.Join(res.tail, "\n"),
		}
		if next >= 0 {
			h.To = s.Cfg.Chain[next]
		}
		if _, err := s.Store.Update(func(cur *state.State) error {
			cur.Handoffs = append(cur.Handoffs, h)
			cur.HandoffRequest = nil
			return nil
		}); err != nil {
			return out, err
		}
		if next < 0 {
			s.say("%s %s, and no agent is left in the chain", name, reason)
			s.say("the task state is saved. Run `baton run` once a limit has reset")
			return s.finish(out, state.StatusExhausted, errors.New("every agent in the chain is out of quota or unavailable"))
		}
		s.say("%s %s. Passing the task to %s", name, reason, s.Cfg.Chain[next])
		out.Handoffs++
		idx = next
		first = false
	}
}

func (s *Supervisor) finish(out Outcome, status string, runErr error) (Outcome, error) {
	out.Status = status
	if _, err := s.Store.Update(func(cur *state.State) error {
		cur.Status = status
		// A stopped or failed run keeps its agent so `baton run` can resume there.
		if status == state.StatusDone || status == state.StatusExhausted {
			cur.Active = ""
		}
		return nil
	}); err != nil {
		return out, err
	}
	return out, runErr
}

func (s *Supervisor) promptFor(st *state.State, first bool) string {
	if first {
		return kickoffPrompt(st.Goal)
	}
	return continuePrompt(st)
}

// startIndex picks where in the chain to begin.
func (s *Supervisor) startIndex(st *state.State, from string, fresh bool) (int, error) {
	if from != "" {
		for i, name := range s.Cfg.Chain {
			if name == from {
				return i, nil
			}
		}
		return 0, fmt.Errorf("agent %q is not in the chain (%s)", from, strings.Join(s.Cfg.Chain, ", "))
	}
	// After an interruption or an error, go back to the agent that was working.
	// After the chain ran out, start at the top: the first limit resets first.
	if !fresh && (st.Status == state.StatusStopped || st.Status == state.StatusFailed) {
		last := st.Active
		if last == "" && len(st.Handoffs) > 0 {
			last = st.Handoffs[len(st.Handoffs)-1].To
		}
		for i, name := range s.Cfg.Chain {
			if name == last {
				return i, nil
			}
		}
	}
	return 0, nil
}

// nextAvailable returns the first chain position at or after from whose
// command is installed, or -1.
func (s *Supervisor) nextAvailable(from int) int {
	for i := from; i < len(s.Cfg.Chain); i++ {
		name := s.Cfg.Chain[i]
		if _, err := s.LookPath(s.Cfg.Agents[name].Command); err == nil {
			return i
		}
		s.say("%s is not installed (looked for %q), skipping it", name, s.Cfg.Agents[name].Command)
	}
	return -1
}

type runResult struct {
	exitCode   int
	startErr   error
	tail       []string
	overBudget bool
	duration   time.Duration
}

// runAgent starts one agent and waits for it to end.
func (s *Supervisor) runAgent(ctx context.Context, turn int, name string, agent config.Agent, prompt, session string) runResult {
	dir := filepath.Join(s.Paths.Sessions, session)
	os.MkdirAll(dir, 0o755)
	base := filepath.Join(dir, fmt.Sprintf("%02d-%s", turn, name))
	promptFile := base + ".prompt.md"
	os.WriteFile(promptFile, []byte(prompt), 0o644)

	argv, viaStdin := buildArgs(agent, prompt, promptFile)
	path, err := s.LookPath(agent.Command)
	if err != nil {
		return runResult{startErr: err, exitCode: -1}
	}
	cmd := exec.Command(path, argv...)
	cmd.Dir = s.Paths.Root
	cmd.Env = append(os.Environ(), "BATON_AGENT="+name, "BATON_ROOT="+s.Paths.Root)
	for k, v := range agent.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if viaStdin {
		cmd.Stdin = strings.NewReader(prompt)
	}
	logFile, _ := os.Create(base + ".log")
	if logFile != nil {
		defer logFile.Close()
	}
	var logSink io.Writer
	if logFile != nil {
		logSink = logFile
	}
	cap := newCapture(s.Cfg.TailLines, s.Out, logSink)
	cmd.Stdout, cmd.Stderr = cap, cap
	// Helpers the agent started may keep its output open after it exits.
	cmd.WaitDelay = 5 * time.Second
	isolate(cmd)

	began := time.Now()
	if err := cmd.Start(); err != nil {
		return runResult{startErr: err, exitCode: -1}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var budget <-chan time.Time
	if agent.MaxMinutes > 0 {
		t := time.NewTimer(time.Duration(agent.MaxMinutes) * s.minute)
		defer t.Stop()
		budget = t.C
	}

	res := runResult{}
	var waitErr error
	select {
	case waitErr = <-done:
	case <-budget:
		res.overBudget = true
		s.say("%s reached its time budget of %d minutes, asking it to stop", name, agent.MaxMinutes)
		waitErr = s.stop(cmd, done)
	case <-ctx.Done():
		s.say("interrupt received, asking %s to stop", name)
		waitErr = s.stop(cmd, done)
	}
	res.duration = time.Since(began)
	res.tail = cap.Tail()
	res.exitCode = exitCode(waitErr)
	return res
}

// stop interrupts the agent, gives it the grace period, then kills it.
func (s *Supervisor) stop(cmd *exec.Cmd, done <-chan error) error {
	interrupt(cmd)
	grace := time.Duration(s.Cfg.GraceSeconds) * time.Second
	if grace <= 0 {
		grace = time.Second
	}
	select {
	case err := <-done:
		return err
	case <-time.After(grace):
		kill(cmd)
		return <-done
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode() // -1 when a signal ended it
	}
	// Output kept open past WaitDelay is not a failure of the agent itself.
	if errors.Is(err, exec.ErrWaitDelay) {
		return 0
	}
	return -1
}

type ending int

const (
	endDone ending = iota
	endStopped
	endFailed
	endHandoff
)

// classify decides what an agent's end means. Order matters: a person's
// interrupt wins over everything, and an agent's own request for relief wins
// over guesses made from its output.
func (s *Supervisor) classify(ctx context.Context, name string, agent config.Agent, res runResult) (ending, string) {
	if ctx.Err() != nil {
		return endStopped, "was interrupted"
	}
	if res.startErr != nil {
		return endFailed, fmt.Sprintf("could not be started: %v", res.startErr)
	}
	if st, err := s.Store.Load(); err == nil && st.HandoffRequest != nil {
		return endHandoff, "asked to hand off (" + st.HandoffRequest.Reason + ")"
	}
	if res.overBudget {
		return endHandoff, fmt.Sprintf("reached its time budget of %d minutes", agent.MaxMinutes)
	}
	strong, _ := config.Compile(append(append([]string(nil), s.Cfg.StrongLimit...), agent.LimitPatterns...))
	weak, _ := config.Compile(s.Cfg.WeakLimit)
	if line, ok := limitHit(res.tail, res.exitCode, strong, weak); ok {
		s.say("limit detected in %s's output: %s", name, clip(line, 160))
		return endHandoff, "hit a usage or rate limit"
	}
	if res.exitCode == 0 {
		return endDone, ""
	}
	return endFailed, fmt.Sprintf("exited with an error (code %d)", res.exitCode)
}

// buildArgs fills the placeholders in an agent's arguments. It reports whether
// the prompt goes to standard input instead.
func buildArgs(agent config.Agent, prompt, promptFile string) ([]string, bool) {
	viaStdin := agent.PromptVia == "stdin"
	argv := make([]string, 0, len(agent.Args))
	for _, a := range agent.Args {
		if viaStdin && a == config.PromptPlaceholder {
			continue
		}
		a = strings.ReplaceAll(a, config.PromptPlaceholder, prompt)
		a = strings.ReplaceAll(a, config.PromptFilePlaceholder, promptFile)
		argv = append(argv, a)
	}
	return argv, viaStdin
}

// quoteArgs renders arguments for display, with the prompt shortened.
func quoteArgs(argv []string, prompt string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		if a == prompt {
			a = "<prompt>"
		}
		if a == "" || strings.ContainsAny(a, " \t\n\"'") {
			a = fmt.Sprintf("%q", a)
		}
		out[i] = a
	}
	return out
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// gitChanges returns `git status --porcelain`, or nothing when the project is
// not a git repository or git is missing.
func gitChanges(root string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimRight(l, "\r")
		// Porcelain lines are "XY path"; baton's own files are not the task's work.
		if strings.TrimSpace(l) == "" || (len(l) > 3 && strings.HasPrefix(l[3:], project.DirName+"/")) {
			continue
		}
		lines = append(lines, l)
	}
	return lines
}
