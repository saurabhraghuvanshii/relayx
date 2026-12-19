package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/baton/internal/config"
	"github.com/saurabhraghuvanshii/baton/internal/project"
	"github.com/saurabhraghuvanshii/baton/internal/state"
	"github.com/saurabhraghuvanshii/baton/internal/supervisor"
	"github.com/saurabhraghuvanshii/baton/internal/usage"
)

// reading is one agent's usage as the CLI shows it.
type reading struct {
	Agent     string          `json:"agent"`
	Installed bool            `json:"installed"`
	Usage     *usage.Snapshot `json:"usage,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// line is the usage text shown next to an agent.
func (r reading) line(now time.Time) string {
	switch {
	case !r.Installed:
		return "not installed"
	case r.Error != "":
		return "usage could not be read: " + r.Error
	case r.Usage == nil:
		return "usage not reported by this agent"
	}
	s := r.Usage.Summary(now)
	if r.Usage.Plan != "" {
		s = r.Usage.Plan + " plan: " + s
	}
	return s
}

// readUsage probes the named agents at the same time. A read costs no quota.
func readUsage(cfg config.Config, names []string) map[string]reading {
	out := make(map[string]reading, len(names))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, name := range names {
		agent := cfg.Agents[name]
		r := reading{Agent: name}
		if _, err := exec.LookPath(agent.Command); err != nil {
			out[name] = r
			continue
		}
		r.Installed = true
		p := supervisor.ProbeFor(name, agent)
		if p == nil {
			out[name] = r
			continue
		}
		wg.Add(1)
		go func(name string, r reading) {
			defer wg.Done()
			snap, err := p.Read(context.Background())
			if err != nil {
				r.Error = err.Error()
			} else {
				snap.Agent = name
				if snap.Available {
					r.Usage = &snap
				} else {
					r.Error = snap.Reason
				}
			}
			mu.Lock()
			out[name] = r
			mu.Unlock()
		}(name, r)
	}
	wg.Wait()
	return out
}

// agentNames is the chain in order, then the other defined agents by name.
func agentNames(cfg config.Config) (chain, others []string) {
	in := map[string]bool{}
	for _, n := range cfg.Chain {
		in[n] = true
	}
	for n := range cfg.Agents {
		if !in[n] {
			others = append(others, n)
		}
	}
	sort.Strings(others)
	return cfg.Chain, others
}

func cmdUsage(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	paths, cfg, err := open()
	inProject := err == nil
	if errors.Is(err, project.ErrNotFound) {
		cfg, err = config.Default(), nil
	}
	if err != nil {
		return err
	}
	chain, others := agentNames(cfg)
	names := append(append([]string(nil), chain...), others...)
	got := readUsage(cfg, names)

	// Keep the readings, so `baton status` and the next brief can use them.
	if inProject {
		state.NewStore(paths.State).Update(func(s *state.State) error {
			for _, r := range got {
				if r.Usage != nil {
					s.SetUsage(*r.Usage)
				}
			}
			return nil
		})
	}

	if *asJSON {
		list := make([]reading, 0, len(names))
		for _, n := range names {
			list = append(list, got[n])
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(list)
	}
	now := time.Now()
	for _, n := range names {
		fmt.Fprintf(out, "%-8s %s\n", n, got[n].line(now))
	}
	return nil
}
