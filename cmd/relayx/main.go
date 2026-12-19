// Command relayx passes a coding task from one agent to the next when the
// first runs out of quota, without the next one re-reading the project.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/config"
	"github.com/saurabhraghuvanshii/relayx/internal/mcp"
	"github.com/saurabhraghuvanshii/relayx/internal/project"
	"github.com/saurabhraghuvanshii/relayx/internal/state"
	"github.com/saurabhraghuvanshii/relayx/internal/supervisor"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

const helpText = `relayx passes a coding task from one agent to the next when the first
runs out of quota, without the next one re-reading the project.

Usage:
  relayx init                 set up relayx in this project
  relayx connect [agent...]   register the relayx MCP server (Gemini, Cursor, by hand)
  relayx run "task"           work on a task, switching agents on a limit
  relayx run                  continue the current task
  relayx status               show the task state
  relayx brief                print what the next agent would be given
  relayx agents               show the chain, which agents are installed, and their usage
  relayx usage                show how much of each agent's quota is used
                              (also: relayx --usage). Reading costs no quota
  relayx memory               show the project summary, project facts and your preferences
  relayx memory about "text"  say what this project is
  relayx memory add "fact"    remember a fact about this project
  relayx memory add --global "preference"
                              remember a preference of yours for every project
  relayx memory forget [--global] <n>
                              drop fact or preference number n
  relayx reset --yes          forget the current task (memory and usage stay)
  relayx mcp                  run the MCP server (agents start this themselves)
  relayx version

Usage flags:
  --watch          keep the screen open and refresh it
  --every <sec>    how often --watch refreshes (default 60)
  --json           print the readings as JSON

Run flags:
  --from <agent>   start with this agent instead of the first in the chain
  --new            replace an unfinished task
  --dry-run        show the command and prompt without starting anything
  -i, --interactive  talk to the agent between turns; at a limit the next
                   agent picks up the conversation (needs a "protocol" agent)
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, helpText)
		return 0
	}
	var err error
	code := 0
	switch cmd, rest := args[0], args[1:]; cmd {
	case "init":
		err = cmdInit(rest, stdout)
	case "connect":
		err = cmdConnect(rest, stdout)
	case "run":
		code, err = cmdRun(rest, stdout)
	case "status":
		err = cmdStatus(stdout)
	case "brief":
		err = cmdBrief(stdout)
	case "agents":
		err = cmdAgents(stdout)
	case "usage", "--usage":
		err = cmdUsage(rest, stdout)
	case "memory":
		err = cmdMemory(rest, stdout)
	case "reset":
		err = cmdReset(rest, stdout)
	case "mcp":
		err = cmdMCP()
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "relayx", version)
	case "help", "--help", "-h":
		fmt.Fprint(stdout, helpText)
	default:
		fmt.Fprintf(stderr, "relayx: unknown command %q\n\n%s", cmd, helpText)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "relayx:", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// parse reads flags that may come before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func open() (project.Paths, config.Config, error) {
	wd, err := os.Getwd()
	if err != nil {
		return project.Paths{}, config.Config{}, err
	}
	paths, err := project.Find(wd)
	if err != nil {
		return project.Paths{}, config.Config{}, err
	}
	// No silent defaults here: `relayx run` starts programs that edit files, so
	// it should only ever use a chain the person has seen.
	cfg, err := config.Load(paths.Config)
	if errors.Is(err, os.ErrNotExist) {
		return paths, cfg, fmt.Errorf("%s is missing: run `relayx init` to create it", rel(paths.Config))
	}
	return paths, cfg, err
}

func cmdInit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	chain := fs.String("chain", "", "comma-separated agent order, for example claude,codex")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	paths := project.At(wd)
	// Check the chain before touching the disk, so a typo leaves nothing behind.
	cfg := config.Default()
	if *chain != "" {
		cfg.Chain = splitList(*chain)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("%w\nBuilt-in agents: claude, codex, gemini, cursor. Add others to .relayx/config.json after init", err)
	}
	if err := os.MkdirAll(paths.Sessions, 0o755); err != nil {
		return err
	}
	// The task state is local working memory; the config is worth sharing.
	ignore := "state.json\nstate.json.lock\n*.tmp\nsessions/\nlimits/\n"
	if err := os.WriteFile(filepath.Join(paths.Dir, ".gitignore"), []byte(ignore), 0o644); err != nil {
		return err
	}
	if _, err := os.Stat(paths.Config); err == nil {
		fmt.Fprintf(out, "%s already exists, left as it is\n", rel(paths.Config))
	} else {
		if err := config.Save(paths.Config, cfg); err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %s (chain: %s)\n", rel(paths.Config), strings.Join(cfg.Chain, " -> "))
	}
	fmt.Fprint(out, `
Next:
  1. relayx agents            check which agents relayx can find
  2. relayx connect gemini    only for Gemini CLI or Cursor: Claude and Codex get the tools from relayx run
  3. relayx run "your task"
`)
	return nil
}

func cmdRun(args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var o supervisor.Options
	fs.StringVar(&o.From, "from", "", "")
	fs.BoolVar(&o.New, "new", false, "")
	fs.BoolVar(&o.DryRun, "dry-run", false, "")
	fs.BoolVar(&o.Interactive, "interactive", false, "")
	fs.BoolVar(&o.Interactive, "i", false, "")
	positional, err := parse(fs, args)
	if err != nil {
		return 1, err
	}
	o.Task = strings.Join(positional, " ")
	paths, cfg, err := open()
	if err != nil {
		return 1, err
	}
	if err := cfg.Validate(); err != nil {
		return 1, err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	sup := supervisor.New(paths, cfg, out)
	sup.In = os.Stdin
	res, err := sup.Run(ctx, o)
	switch res.Status {
	case state.StatusExhausted:
		return 2, err
	case state.StatusStopped:
		return 130, err
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func cmdStatus(out io.Writer) error {
	paths, cfg, err := open()
	if err != nil {
		return err
	}
	st, err := state.NewStore(paths.State).Load()
	if err != nil {
		return err
	}
	if st.Goal == "" {
		fmt.Fprintln(out, "No task yet. Start one with: relayx run \"your task\"")
		return nil
	}
	fmt.Fprintf(out, "Goal:      %s\n", st.Goal)
	fmt.Fprintf(out, "Status:    %s", st.Status)
	if st.Active != "" {
		fmt.Fprintf(out, " (%s)", st.Active)
	}
	fmt.Fprintln(out)
	if len(st.Plan) > 0 {
		done := 0
		for _, s := range st.Plan {
			if s.Status == state.Done {
				done++
			}
		}
		fmt.Fprintf(out, "Plan:      %d of %d steps done\n", done, len(st.Plan))
	}
	if c := st.Checkpoint; c != nil {
		fmt.Fprintf(out, "Stands at: %s\n", c.Summary)
		if c.Next != "" {
			fmt.Fprintf(out, "Next:      %s\n", c.Next)
		}
	}
	for _, h := range st.Handoffs {
		to := h.To
		if to == "" {
			to = "nobody (chain ended)"
		}
		fmt.Fprintf(out, "Handoff:   %s -> %s, %s (%s)\n", h.From, to, h.Reason, h.At.Local().Format("Jan 2 15:04"))
	}
	now := time.Now()
	for _, name := range cfg.Chain {
		if snap, ok := st.Usage[name]; ok && snap.Available {
			fmt.Fprintf(out, "Usage:     %s %s (read %s ago)\n", name, snap.Summary(now), now.Sub(snap.At).Round(time.Minute))
		}
	}
	fmt.Fprintf(out, "Memory:    %s, %s, %s, %s\n", count(len(st.Decisions), "decision"),
		count(len(st.Files), "file"), count(len(st.Attempts), "dead end"), count(len(st.Notes), "note"))
	fmt.Fprintf(out, "Brief:     about %d tokens (see `relayx brief`)\n", state.EstimateTokens(state.Brief(st, state.DefaultUserStore().Prefs(), state.DefaultBrief)))
	return nil
}

func cmdBrief(out io.Writer) error {
	paths, _, err := open()
	if err != nil {
		return err
	}
	st, err := state.NewStore(paths.State).Load()
	if err != nil {
		return err
	}
	fmt.Fprint(out, state.Brief(st, state.DefaultUserStore().Prefs(), state.DefaultBrief))
	return nil
}

func cmdAgents(out io.Writer) error {
	_, cfg, err := open()
	if errors.Is(err, project.ErrNotFound) {
		cfg, err = config.Default(), nil
	}
	if err != nil {
		return err
	}
	chain, others := agentNames(cfg)
	got := readUsage(cfg, chain)
	now := time.Now()
	fmt.Fprintln(out, "Chain (the order agents take over):")
	for i, name := range chain {
		fmt.Fprintf(out, "  %d. %-8s %s\n", i+1, name, found(cfg.Agents[name].Command))
		if r := got[name]; r.Installed {
			fmt.Fprintf(out, "     %-8s %s\n", "", r.line(now))
		}
	}
	if len(others) > 0 {
		fmt.Fprintln(out, "Defined but not in the chain:")
		for _, name := range others {
			fmt.Fprintf(out, "     %-8s %s\n", name, found(cfg.Agents[name].Command))
		}
	}
	return nil
}

func found(command string) string {
	path, err := exec.LookPath(command)
	if err != nil {
		return fmt.Sprintf("not installed (looked for %q on PATH)", command)
	}
	return path
}

func cmdReset(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("reset", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	paths, _, err := open()
	if err != nil {
		return err
	}
	st, err := state.NewStore(paths.State).Load()
	if err != nil {
		return err
	}
	if st.Goal == "" {
		fmt.Fprintln(out, "There is no task to forget.")
		return nil
	}
	if !*yes {
		fmt.Fprintf(out, "This forgets the task %q and everything recorded for it.\nSession logs in %s are kept. Run `relayx reset --yes` to go ahead.\n", st.Goal, rel(paths.Sessions))
		return nil
	}
	// The task goes; what outlives a task stays.
	if _, err := state.NewStore(paths.State).Update(func(cur *state.State) error {
		*cur = *cur.Lasting()
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Task forgotten. The project summary, project memory and usage readings are kept.")
	return nil
}

func cmdMCP() error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	paths, err := project.Find(wd)
	if err != nil {
		return err
	}
	srv := &mcp.Server{
		Store:   state.NewStore(paths.State),
		User:    state.DefaultUserStore(),
		Version: version,
		Agent:   os.Getenv("RELAYX_AGENT"),
	}
	return srv.Serve(os.Stdin, os.Stdout)
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// rel shortens a path for display when it is inside the working directory.
func rel(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	if r := strings.TrimPrefix(path, wd+string(os.PathSeparator)); r != path {
		return r
	}
	return path
}

// count is "1 file" or "3 files".
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
