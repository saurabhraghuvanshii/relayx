// Package supervisor runs coding agents one after another on the same task.
//
// It sits outside every agent, because an agent cannot see its own quota: only
// the program that started it sees how it ended. When an agent stops on a
// limit, the supervisor records the handoff and starts the next agent in the
// chain with a brief built from the shared state.
package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/config"
	"github.com/saurabhraghuvanshii/relayx/internal/proc"
	"github.com/saurabhraghuvanshii/relayx/internal/project"
	"github.com/saurabhraghuvanshii/relayx/internal/state"
	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// Options are the choices a person makes for one `relayx run`.
type Options struct {
	Task   string // empty means: continue the task already in the state
	New    bool   // replace an unfinished task
	From   string // start with this agent instead of the default
	DryRun bool   // show the command and prompt, start nothing
	// Interactive keeps the conversation open: after each turn relayx asks
	// the person for the next message instead of ending the agent.
	Interactive bool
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
	// User is the person's global memory, shown in every prompt.
	User *state.UserStore
	Out  io.Writer
	// LookPath finds an agent's executable; tests replace it.
	LookPath func(string) (string, error)
	// Probes overrides the usage probe per agent name; tests set it. Agents
	// not listed get the probe their config names.
	Probes map[string]usage.Probe
	// minute is the unit of max_minutes and second of poll_seconds; tests
	// shorten them.
	minute, second time.Duration
	// dryRun keeps usage readings out of the state.
	dryRun bool
	// outMu keeps relayx's lines and the agent's output from interleaving.
	outMu sync.Mutex
	// midLine is true when the agent's output so far does not end in a newline.
	midLine bool
	// sleep waits for d or until ctx ends; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
	// recent holds usage readings for a few seconds, so choosing an order and
	// then checking the first agent does not read twice.
	recent map[string]usage.Snapshot
	// In is where an interactive run reads the person's messages.
	In io.Reader
	// lines carries the person's messages in an interactive run; it closes
	// when In ends.
	lines <-chan string
	// wraps counts returns to the start of the chain in this run.
	wraps int
	// hinted is set once the person has been told how to reply.
	hinted bool
}

// recentFor is how long a reading in recent is reused.
const recentFor = 15 * time.Second

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// New returns a supervisor that prints to out.
func New(paths project.Paths, cfg config.Config, out io.Writer) *Supervisor {
	return &Supervisor{
		Paths:    paths,
		Cfg:      cfg,
		Store:    state.NewStore(paths.State),
		User:     state.DefaultUserStore(),
		Out:      out,
		LookPath: exec.LookPath,
		minute:   time.Minute,
		second:   time.Second,
		sleep:    sleepCtx,
	}
}

func (s *Supervisor) say(format string, args ...any) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.midLine {
		fmt.Fprintln(s.Out)
		s.midLine = false
	}
	fmt.Fprintf(s.Out, "relayx | "+format+"\n", args...)
}

// terminal is s.Out behind the same lock as say.
type terminal struct{ s *Supervisor }

func (t terminal) Write(p []byte) (int, error) {
	t.s.outMu.Lock()
	defer t.s.outMu.Unlock()
	if len(p) > 0 {
		t.s.midLine = p[len(p)-1] != '\n'
	}
	return t.s.Out.Write(p)
}

// Run works on the task until an agent finishes it, the chain runs out, or ctx
// is cancelled.
func (s *Supervisor) Run(ctx context.Context, o Options) (Outcome, error) {
	st, err := s.Store.Load()
	if err != nil {
		return Outcome{}, err
	}
	s.dryRun = o.DryRun
	s.wraps = 0
	if o.Interactive && !o.DryRun {
		s.lines = readLines(s.In)
	}
	task := strings.TrimSpace(o.Task)
	unfinished := st.Goal != "" && st.Status != state.StatusDone

	fresh := false
	switch {
	case task == "" && st.Goal == "":
		return Outcome{}, errors.New("there is no task to continue: run `relayx run \"your task\"`")
	case task == "":
		// continue what is there
	case unfinished && !o.New && task != st.Goal:
		return Outcome{}, fmt.Errorf("a task is still in progress: %q\nRun `relayx run` with no task to continue it, or add --new to replace it", st.Goal)
	case unfinished && task == st.Goal:
		// same task again: continue
	default:
		fresh = true
	}

	if s.Cfg.Order == "headroom" {
		s.orderByHeadroom(ctx)
	}
	start, err := s.startIndex(st, o.From, fresh)
	if err != nil {
		return Outcome{}, err
	}
	idx := s.nextAvailable(ctx, start)
	if idx < 0 && !o.DryRun {
		idx = s.waitForReset(ctx)
	}
	if idx < 0 {
		if ctx.Err() != nil {
			return Outcome{Status: state.StatusStopped}, errors.New("stopped while waiting for a limit to reset")
		}
		if o.DryRun || s.Cfg.WaitMinutes == 0 {
			s.reportResets(ctx)
		}
		return Outcome{}, fmt.Errorf("no agent in the chain (%s) can start now: each is missing or at its limit. Run `relayx agents` to see why", strings.Join(s.Cfg.Chain[start:], ", "))
	}

	if fresh {
		st = st.Lasting()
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
			*cur = *cur.Lasting()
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

		if s.lines != nil && agent.Channel() == "" {
			s.say("%s has no \"protocol\" set, so it works without your messages", name)
		}
		res := s.runAgent(ctx, turn, name, agent, prompt, st.Session)
		// Its quota has moved while it worked: never reuse the earlier reading.
		delete(s.recent, name)
		kind, reason := s.classify(ctx, name, agent, res)
		if kind == endFailed && res.startErr == nil || reason == limitReason {
			s.keepTail(name, reason, res.tail)
		}

		switch kind {
		case endDone:
			s.say("%s finished the task", name)
			return s.finish(out, state.StatusDone, nil)
		case endStopped:
			s.say("stopped. Run `relayx run` to continue from the last checkpoint")
			return s.finish(out, state.StatusStopped, nil)
		case endFailed:
			if s.Cfg.OnError != "handoff" {
				s.say("%s %s", name, reason)
				return s.finish(out, state.StatusFailed, fmt.Errorf("%s %s", name, reason))
			}
		}

		next := s.nextAvailable(ctx, idx+1)
		if next < 0 {
			next = s.wrapAround(ctx, idx)
		}
		if next < 0 {
			s.say("%s %s, and no agent is left in the chain", name, reason)
			next = s.waitForReset(ctx)
		}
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
			if ctx.Err() != nil {
				s.say("stopped. Run `relayx run` to continue from the last checkpoint")
				return s.finish(out, state.StatusStopped, nil)
			}
			if s.Cfg.WaitMinutes == 0 {
				s.reportResets(ctx)
			}
			s.say("the task state is saved. Run `relayx run` once a limit has reset")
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
		// A stopped or failed run keeps its agent so `relayx run` can resume there.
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
	prefs := s.User.Prefs()
	if first {
		return kickoffPrompt(st.Goal, state.Context(st, prefs, state.DefaultBrief))
	}
	return continuePrompt(st, prefs)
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
// command is installed and whose quota is not used up, or -1. A usage reading
// that fails never skips an agent.
func (s *Supervisor) nextAvailable(ctx context.Context, from int) int {
	for i := from; i < len(s.Cfg.Chain); i++ {
		name := s.Cfg.Chain[i]
		agent := s.Cfg.Agents[name]
		if _, err := s.LookPath(agent.Command); err != nil {
			s.say("%s is not installed (looked for %q), skipping it", name, agent.Command)
			continue
		}
		if snap, ok := s.readUsage(ctx, name); ok {
			if u := agent.UsageSettings(); snap.Blocked || snap.WorstPercent() >= u.SkipAt {
				s.say("%s is at its limit: %s. Skipping it", name, snap.Summary(time.Now()))
				continue
			}
		}
		return i
	}
	return -1
}

// wrapAround looks for an agent earlier in the chain than current whose
// quota is back under its handoff_at: its limit has reset since it stopped.
// Only agents with a usage reading count, because for the others there is no
// telling whether the limit that stopped them is over.
func (s *Supervisor) wrapAround(ctx context.Context, current int) int {
	// A limit seen in the output that the reading does not show would
	// otherwise send the task round and round.
	if s.wraps >= maxWraps {
		return -1
	}
	for i := 0; i < current; i++ {
		name := s.Cfg.Chain[i]
		agent := s.Cfg.Agents[name]
		if _, err := s.LookPath(agent.Command); err != nil {
			continue
		}
		snap, ok := s.readUsage(ctx, name)
		if !ok || !snap.Available || len(snap.Windows) == 0 {
			continue
		}
		u := agent.UsageSettings()
		limit := u.HandoffAt
		if limit <= 0 {
			limit = u.SkipAt
		}
		if snap.Blocked || snap.WorstPercent() >= limit {
			continue
		}
		s.say("back to %s: %s", name, snap.Summary(time.Now()))
		s.wraps++
		return i
	}
	return -1
}

// maxWraps is how often one run may go back to the start of the chain.
const maxWraps = 3

// probeFor returns the usage probe for an agent, or nil when it has none.
func (s *Supervisor) probeFor(name string) usage.Probe {
	if p, ok := s.Probes[name]; ok {
		return p
	}
	return ProbeFor(name, s.Cfg.Agents[name])
}

// ProbeFor returns the usage probe an agent's config asks for, or nil when it
// has none.
func ProbeFor(name string, agent config.Agent) usage.Probe {
	kind := agent.UsageSettings().Probe
	if kind == "" {
		kind = usage.DefaultKind(agent.Command)
	}
	if kind == usage.KindNone {
		return nil
	}
	var env []string
	for k, v := range agent.Env {
		env = append(env, k+"="+v)
	}
	return usage.New(kind, name, agent.Command, env)
}

// readUsage reads an agent's quota and stores it in the state. ok is false
// when the agent has no probe, the read failed, or the login reports nothing.
func (s *Supervisor) readUsage(ctx context.Context, name string) (usage.Snapshot, bool) {
	if snap, ok := s.recent[name]; ok && time.Since(snap.At) < recentFor {
		return snap, snap.Available
	}
	snap, ok, err := s.fetchUsage(ctx, name)
	if err != nil && ctx.Err() == nil {
		s.say("could not read %s's usage (%v), carrying on without it", name, err)
	}
	if err == nil && ok {
		if s.recent == nil {
			s.recent = map[string]usage.Snapshot{}
		}
		snap.At = time.Now()
		s.recent[name] = snap
	}
	return snap, ok
}

// orderByHeadroom reorders the chain for this run: most quota left first,
// agents that report nothing after them in chain order, blocked ones last.
func (s *Supervisor) orderByHeadroom(ctx context.Context) {
	type entry struct {
		name string
		key  float64
		text string
	}
	var list []entry
	for i, name := range s.Cfg.Chain {
		e := entry{name: name, key: 1000 + float64(i), text: "unknown"}
		if _, err := s.LookPath(s.Cfg.Agents[name].Command); err == nil {
			if snap, ok := s.readUsage(ctx, name); ok {
				e.key, e.text = snap.WorstPercent(), usage.Percent(snap.WorstPercent())
				if snap.Blocked {
					e.key, e.text = 2000+float64(i), "blocked"
				}
			}
		} else {
			e.text = "not installed"
		}
		list = append(list, e)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].key < list[j].key })
	chain := make([]string, len(list))
	parts := make([]string, len(list))
	for i, e := range list {
		chain[i] = e.name
		parts[i] = fmt.Sprintf("%s (%s)", e.name, e.text)
	}
	s.Cfg.Chain = chain
	s.say("order by headroom: %s", strings.Join(parts, ", "))
}

// waitForReset waits, up to wait_minutes, for the first agent whose limit
// resets, and returns its chain position. -1 when waiting is off, no reset
// time is known in time, or ctx ends.
func (s *Supervisor) waitForReset(ctx context.Context) int {
	if s.Cfg.WaitMinutes <= 0 {
		return -1
	}
	deadline := time.Now().Add(time.Duration(s.Cfg.WaitMinutes) * s.minute)
	for {
		who, at, ok := s.reportResets(ctx)
		if !ok {
			s.say("no reset time is known, so there is nothing to wait for")
			return -1
		}
		if at.After(deadline) {
			s.say("%s resets at %s, later than wait_minutes (%d) allows", who, usage.When(at, time.Now()), s.Cfg.WaitMinutes)
			return -1
		}
		target := at.Add(s.minute)
		if !target.After(time.Now()) {
			// The reset has passed but the agent still reads as full: look
			// again in a few minutes.
			target = time.Now().Add(5 * s.minute)
		}
		if target.After(deadline) {
			target = deadline
		}
		s.say("waiting until %s for %s's limit to reset. Ctrl+C stops and keeps the task", usage.When(target, time.Now()), who)
		if err := s.sleep(ctx, time.Until(target)); err != nil {
			return -1
		}
		s.recent = nil
		if i := s.nextAvailable(ctx, 0); i >= 0 {
			return i
		}
		if !time.Now().Before(deadline) {
			s.say("waited %d minutes and no agent is free yet", s.Cfg.WaitMinutes)
			return -1
		}
	}
}

// fetchUsage is readUsage without the printing, for use off the main goroutine.
func (s *Supervisor) fetchUsage(ctx context.Context, name string) (usage.Snapshot, bool, error) {
	p := s.probeFor(name)
	if p == nil {
		return usage.Snapshot{}, false, nil
	}
	snap, err := p.Read(ctx)
	if err != nil {
		return usage.Snapshot{}, false, err
	}
	snap.Agent = name
	if snap.At.IsZero() {
		snap.At = time.Now()
	}
	if !s.dryRun {
		s.Store.Update(func(cur *state.State) error {
			cur.SetUsage(snap)
			return nil
		})
	}
	return snap, snap.Available, nil
}

// overLimit says whether a reading means "stop now", and why in plain words.
func overLimit(snap usage.Snapshot, at float64) (bool, string) {
	if !snap.Available {
		return false, ""
	}
	if snap.Blocked {
		why := "was blocked by its provider"
		if t := snap.ResetsAt(0); !t.IsZero() {
			why += " (resets " + usage.When(t, time.Now()) + ")"
		}
		return true, why
	}
	w, ok := snap.Worst()
	if !ok || at <= 0 || w.UsedPercent < at {
		return false, ""
	}
	why := fmt.Sprintf("reached %s of its %s limit", usage.Percent(w.UsedPercent), w.Name)
	if !w.ResetsAt.IsZero() {
		why += " (resets " + usage.When(w.ResetsAt, time.Now()) + ")"
	}
	return true, why
}

// reportResets reads every agent in the chain and says when each can work
// again, soonest first. It returns the first one back, when one is known.
func (s *Supervisor) reportResets(ctx context.Context) (string, time.Time, bool) {
	type reset struct {
		name string
		at   time.Time
	}
	var known []reset
	var unknown []string
	for _, name := range s.Cfg.Chain {
		snap, ok := s.readUsage(ctx, name)
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		u := s.Cfg.Agents[name].UsageSettings()
		at := u.HandoffAt
		if at <= 0 || u.SkipAt < at {
			at = u.SkipAt
		}
		t := snap.ResetsAt(at)
		if t.IsZero() {
			if w, ok := snap.Worst(); ok {
				t = w.ResetsAt
			}
		}
		if t.IsZero() {
			unknown = append(unknown, name)
			continue
		}
		known = append(known, reset{name, t})
	}
	sort.Slice(known, func(i, j int) bool { return known[i].at.Before(known[j].at) })
	now := time.Now()
	for _, r := range known {
		s.say("  %s resets %s", r.name, usage.When(r.at, now))
	}
	if len(unknown) > 0 {
		s.say("  reset time not reported for: %s", strings.Join(unknown, ", "))
	}
	if len(known) == 0 {
		return "", time.Time{}, false
	}
	s.say("the first back is %s, at %s", known[0].name, usage.When(known[0].at, now))
	return known[0].name, known[0].at, true
}

type runResult struct {
	exitCode   int
	startErr   error
	tail       []string
	overBudget bool
	overUsage  string // why the agent was stopped for its quota, or ""
	switched   bool   // the person asked for the next agent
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
	channel := agent.Channel()
	if channel == "stream-json" {
		argv = withFlags(argv, streamFlags)
	}
	path, err := s.LookPath(agent.Command)
	if err != nil {
		return runResult{startErr: err, exitCode: -1}
	}
	cmd := exec.Command(path, argv...)
	cmd.Dir = s.Paths.Root
	cmd.Env = append(os.Environ(), "RELAYX_AGENT="+name, "RELAYX_ROOT="+s.Paths.Root)
	for k, v := range agent.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if viaStdin && channel == "" {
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
	cap := newCapture(s.Cfg.TailLines, terminal{s}, logSink)
	cmd.Stdout, cmd.Stderr = cap, cap

	// In stream mode stdout carries JSON events: they go through a pipe to a
	// reader that renders them into cap. The raw events are kept beside the log.
	var st *stream
	var events *io.PipeWriter
	readDone := make(chan struct{})
	if channel != "" {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return runResult{startErr: err, exitCode: -1}
		}
		st = newStream(stdin, newProto(channel, s.Paths.Root))
		var pr *io.PipeReader
		pr, events = io.Pipe()
		cmd.Stdout = events
		raw, _ := os.Create(base + ".jsonl")
		if raw != nil {
			defer raw.Close()
		}
		go func() {
			defer close(readDone)
			var rawSink io.Writer
			if raw != nil {
				rawSink = raw
			}
			st.read(pr, cap, rawSink)
			io.Copy(io.Discard, pr)
		}()
	} else {
		close(readDone)
	}
	// Helpers the agent started may keep its output open after it exits.
	cmd.WaitDelay = 5 * time.Second
	proc.Isolate(cmd)

	began := time.Now()
	if err := cmd.Start(); err != nil {
		if events != nil {
			events.Close()
		}
		return runResult{startErr: err, exitCode: -1}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var results <-chan streamResult
	var limits <-chan usage.Snapshot
	if st != nil {
		st.begin(prompt)
		results, limits = st.results, st.limits
	}
	// In an interactive run, after a turn the person's next message goes to
	// the agent. asking is non-nil only while relayx waits for one.
	var asking <-chan string
	// halt stops the agent: softly when it can be asked to checkpoint first.
	halt := func(why string) error {
		if st != nil {
			// While relayx waits for the person no turn is running, so there
			// is nothing to interrupt.
			return s.softStop(st, cmd, done, why, asking != nil)
		}
		return s.stop(cmd, done)
	}

	var budget <-chan time.Time
	if agent.MaxMinutes > 0 {
		t := time.NewTimer(time.Duration(agent.MaxMinutes) * s.minute)
		defer t.Stop()
		budget = t.C
	}

	// Read the quota now and then; a read runs aside so it never holds up
	// the agent's own ending.
	u := agent.UsageSettings()
	var tick <-chan time.Time
	if u.HandoffAt > 0 && s.probeFor(name) != nil {
		t := time.NewTicker(time.Duration(u.PollSeconds) * s.second)
		defer t.Stop()
		tick = t.C
	}
	type reading struct {
		snap usage.Snapshot
		err  error
	}
	polled := make(chan reading, 1)
	polling := false

	res := runResult{}
	var waitErr error
wait:
	for {
		select {
		case waitErr = <-done:
			break wait
		case <-budget:
			res.overBudget = true
			s.say("%s reached its time budget of %s, asking it to stop", name, minutes(agent.MaxMinutes))
			waitErr = halt("your time budget is used up")
			break wait
		case <-ctx.Done():
			s.say("interrupt received, asking %s to stop", name)
			waitErr = s.stop(cmd, done)
			break wait
		case <-tick:
			if !polling {
				polling = true
				go func() {
					snap, _, err := s.fetchUsage(ctx, name)
					polled <- reading{snap, err}
				}()
			}
		case r := <-polled:
			polling = false
			if r.err != nil && ctx.Err() == nil {
				s.say("could not read %s's usage (%v), carrying on without it", name, r.err)
			}
			if over, why := overLimit(r.snap, u.HandoffAt); over {
				res.overUsage = why
				s.say("%s %s, asking it to stop", name, why)
				waitErr = halt("you are near your usage limit")
				break wait
			}
		case r := <-results:
			st.last = r
			if s.lines == nil || r.isError {
				// The turn is over: closing stdin lets the agent exit.
				st.close()
				continue
			}
			s.ask(name)
			asking = s.lines
		case line, ok := <-asking:
			switch cmd := strings.TrimSpace(line); {
			case !ok || cmd == "/done":
				asking = nil
				st.close()
			case cmd == "/switch":
				asking = nil
				res.switched = true
				s.say("passing the conversation on, asking %s to checkpoint", name)
				waitErr = halt("the person is switching to another agent")
				break wait
			case cmd == "":
				s.ask(name)
			default:
				asking = nil
				s.remember(cmd)
				st.say(cmd)
			}
		case snap := <-limits:
			if over, why := overLimit(snap, u.HandoffAt); over && u.HandoffAt > 0 {
				res.overUsage = why
				s.say("%s %s, asking it to stop", name, why)
				if snap.Blocked {
					// Out already: it cannot write a checkpoint.
					st.close()
					waitErr = s.stop(cmd, done)
				} else {
					waitErr = halt("you are near your usage limit")
				}
				break wait
			}
		}
	}
	if events != nil {
		events.Close()
	}
	<-readDone
	res.duration = time.Since(began)
	res.tail = cap.Tail()
	res.exitCode = exitCode(waitErr)
	// A stream agent exits 0 even when its turn failed; the turn says so.
	if st != nil && res.exitCode == 0 && st.last.isError && res.overUsage == "" && !res.overBudget {
		res.exitCode = 1
	}
	return res
}

// readLines sends each line of r, then closes the channel at its end.
func readLines(r io.Reader) <-chan string {
	ch := make(chan string)
	if r == nil {
		close(ch)
		return ch
	}
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			ch <- sc.Text()
		}
	}()
	return ch
}

// ask shows that the agent waits for the person's next message.
func (s *Supervisor) ask(name string) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.midLine {
		fmt.Fprintln(s.Out)
	}
	if !s.hinted {
		fmt.Fprintf(s.Out, "relayx | %s is waiting for you. Type a message; /switch passes the work to the next agent, /done ends.\n", name)
		s.hinted = true
	}
	fmt.Fprint(s.Out, "you > ")
	s.midLine = false
}

// remember keeps the person's message in the state, so the next agent
// knows what was asked even if this one stops before it is done.
func (s *Supervisor) remember(text string) {
	s.Store.Update(func(cur *state.State) error {
		cur.AddMessage(text, s.Store.Now().UTC())
		return nil
	})
}

// softStop interrupts a stream agent's turn, asks it to write a checkpoint,
// waits for that turn, then lets it exit. It falls back to stop on timeouts.
func (s *Supervisor) softStop(st *stream, cmd *exec.Cmd, done <-chan error, why string, idle bool) error {
	// next waits for the agent's next turn to end. exited reports that the
	// agent ended on its own instead.
	next := func(d time.Duration) (exited bool, err error) {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case r := <-st.results:
			st.last = r
			return false, nil
		case err := <-done:
			return true, err
		case <-t.C:
			return false, errSoftTimeout
		}
	}
	if !st.isClosed() {
		if !idle {
			st.interrupt()
			if exited, err := next(15 * s.second); exited {
				return err
			}
		}
		st.say(fmt.Sprintf(stopMessage, why))
		exited, err := next(time.Duration(checkpointSeconds) * s.second)
		if exited {
			return err
		}
		if err == nil {
			s.say("checkpoint written, stopping")
		}
	}
	st.close()
	grace := time.Duration(s.Cfg.GraceSeconds) * time.Second
	if grace <= 0 {
		grace = time.Second
	}
	select {
	case err := <-done:
		return err
	case <-time.After(grace):
		return s.stop(cmd, done)
	}
}

// stop interrupts the agent, gives it the grace period, then kills it.
func (s *Supervisor) stop(cmd *exec.Cmd, done <-chan error) error {
	proc.Interrupt(cmd)
	grace := time.Duration(s.Cfg.GraceSeconds) * time.Second
	if grace <= 0 {
		grace = time.Second
	}
	select {
	case err := <-done:
		return err
	case <-time.After(grace):
		proc.Kill(cmd)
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

// limitReason is the handoff reason when a limit message was found in the
// output.
const limitReason = "hit a usage or rate limit"

// keepTail saves the end of an agent's output when it stopped on a limit
// message or an error relayx did not recognise. Real limit messages are rare
// and change wording; these files are what new patterns are made from.
func (s *Supervisor) keepTail(name, reason string, tail []string) {
	if len(tail) == 0 {
		return
	}
	dir := filepath.Join(s.Paths.Dir, "limits")
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	at := s.Store.Now()
	file := filepath.Join(dir, at.UTC().Format("20060102-150405")+"-"+name+".txt")
	body := fmt.Sprintf("agent: %s\nreason: %s\nat: %s\n\n%s\n", name, reason, at.UTC().Format(time.RFC3339), strings.Join(tail, "\n"))
	if os.WriteFile(file, []byte(body), 0o644) == nil {
		rel, err := filepath.Rel(s.Paths.Root, file)
		if err != nil {
			rel = file
		}
		s.say("saved the end of %s's output to %s", name, filepath.ToSlash(rel))
	}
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
	if res.overUsage != "" {
		return endHandoff, res.overUsage
	}
	if res.switched {
		return endHandoff, "was switched out by the person"
	}
	if res.overBudget {
		return endHandoff, "reached its time budget of " + minutes(agent.MaxMinutes)
	}
	strong, _ := config.Compile(append(append([]string(nil), s.Cfg.StrongLimit...), agent.LimitPatterns...))
	weak, _ := config.Compile(s.Cfg.WeakLimit)
	if line, ok := limitHit(res.tail, res.exitCode, strong, weak); ok {
		s.say("limit detected in %s's output: %s", name, clip(line, 160))
		return endHandoff, limitReason
	}
	if res.exitCode == 0 {
		return endDone, ""
	}
	return endFailed, fmt.Sprintf("exited with an error (code %d)", res.exitCode)
}

// buildArgs fills the placeholders in an agent's arguments. It reports whether
// the prompt goes to standard input instead.
func buildArgs(agent config.Agent, prompt, promptFile string) ([]string, bool) {
	viaStdin := agent.PromptVia == "stdin" || agent.Channel() != ""
	argv := make([]string, 0, len(agent.Args))
	for _, a := range agent.Args {
		if viaStdin && a == config.PromptPlaceholder {
			continue
		}
		a = strings.ReplaceAll(a, config.PromptPlaceholder, prompt)
		a = strings.ReplaceAll(a, config.PromptFilePlaceholder, promptFile)
		a = strings.ReplaceAll(a, config.RelayxPlaceholder, selfPath())
		argv = append(argv, a)
	}
	return argv, viaStdin
}

// selfPath is the running relayx binary with forward slashes, which every OS
// accepts and which need no escaping inside JSON or TOML strings.
func selfPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "relayx"
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.ToSlash(exe)
}

// withFlags appends each flag of extra (with its value) that argv lacks.
func withFlags(argv, extra []string) []string {
	have := map[string]bool{}
	for _, a := range argv {
		have[a] = true
	}
	out := append([]string(nil), argv...)
	for i := 0; i < len(extra); i++ {
		flag := extra[i]
		hasValue := i+1 < len(extra) && !strings.HasPrefix(extra[i+1], "--")
		if !have[flag] {
			out = append(out, flag)
			if hasValue {
				out = append(out, extra[i+1])
			}
		}
		if hasValue {
			i++
		}
	}
	return out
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

// minutes is "1 minute" or "n minutes".
func minutes(n int) string {
	if n == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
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
		// Porcelain lines are "XY path"; relayx's own files are not the task's work.
		if strings.TrimSpace(l) == "" || (len(l) > 3 && strings.HasPrefix(l[3:], project.DirName+"/")) {
			continue
		}
		lines = append(lines, l)
	}
	return lines
}
