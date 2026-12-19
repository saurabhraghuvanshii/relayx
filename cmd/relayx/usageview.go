package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/config"
	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

const barWidth = 24

// palette is the set of ANSI codes the usage screen uses; all empty when the
// output is not a terminal.
type palette struct{ bold, dim, green, yellow, red, reset string }

func colors(out io.Writer) palette {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return palette{}
	}
	f, ok := out.(*os.File)
	if !ok {
		return palette{}
	}
	if st, err := f.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return palette{}
	}
	return palette{bold: "\x1b[1m", dim: "\x1b[2m", green: "\x1b[32m", yellow: "\x1b[33m", red: "\x1b[31m", reset: "\x1b[0m"}
}

// level picks a colour the way Claude's own meter does: warning from 75%,
// and red from the agent's handoff threshold.
func (p palette) level(pct, handoffAt float64) string {
	red := handoffAt
	if red <= 0 {
		red = config.DefaultHandoffAt
	}
	switch {
	case pct >= red:
		return p.red
	case pct >= 75:
		return p.yellow
	}
	return p.green
}

// bar draws pct as a filled bar with a tick where the handoff happens.
func bar(pct, handoffAt float64) (filled, rest string) {
	n := int(pct/100*barWidth + 0.5)
	if n > barWidth {
		n = barWidth
	}
	tick := -1
	if handoffAt > 0 && handoffAt < 100 {
		tick = int(handoffAt / 100 * barWidth)
	}
	var f, r strings.Builder
	for i := 0; i < barWidth; i++ {
		switch {
		case i < n:
			f.WriteString("█")
		case i == tick:
			r.WriteString("┊")
		default:
			r.WriteString("░")
		}
	}
	return f.String(), r.String()
}

// until is "in 4h 38m" or "in 5d 2h".
func until(t, now time.Time) string {
	d := t.Sub(now)
	if d <= 0 {
		return "now"
	}
	d = d.Round(time.Minute)
	days, hours, mins := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	switch {
	case days > 0:
		return fmt.Sprintf("in %dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("in %dh %dm", hours, mins)
	}
	return fmt.Sprintf("in %dm", mins)
}

// renderUsage draws the usage screen: one block per agent, a bar per window.
func renderUsage(out io.Writer, cfg config.Config, names []string, got map[string]reading, inChain map[string]bool, now time.Time, p palette) {
	fmt.Fprintf(out, "%srelayx usage%s  %s%s%s\n\n", p.bold, p.reset, p.dim, now.Format("Jan 2 15:04"), p.reset)
	for _, name := range names {
		r := got[name]
		u := cfg.Agents[name].UsageSettings()
		head := fmt.Sprintf("  %s%-8s%s", p.bold, name, p.reset)
		switch {
		case !r.Installed:
			fmt.Fprintf(out, "%s %snot installed%s\n", head, p.dim, p.reset)
			continue
		case r.Error != "":
			fmt.Fprintf(out, "%s %susage not reported: %s%s\n", head, p.dim, r.Error, p.reset)
			continue
		case r.Usage == nil:
			fmt.Fprintf(out, "%s %susage not reported by this agent%s\n", head, p.dim, p.reset)
			continue
		}
		s := r.Usage
		info := []string{}
		if s.Plan != "" {
			info = append(info, s.Plan+" plan")
		}
		if inChain[name] && u.HandoffAt > 0 {
			info = append(info, fmt.Sprintf("hands off at %s", usage.Percent(u.HandoffAt)))
		}
		if !inChain[name] {
			info = append(info, "not in the chain")
		}
		fmt.Fprintf(out, "%s %s%s%s", head, p.dim, strings.Join(info, " · "), p.reset)
		if s.Blocked {
			fmt.Fprintf(out, "  %sBLOCKED%s", p.red, p.reset)
		}
		fmt.Fprintln(out)

		ws := append([]usage.Window(nil), s.Windows...)
		sort.SliceStable(ws, func(i, j int) bool { return ws[i].Minutes < ws[j].Minutes })
		if len(ws) == 0 {
			fmt.Fprintf(out, "    %sno limits reported%s\n", p.dim, p.reset)
		}
		for _, w := range ws {
			filled, rest := bar(w.UsedPercent, u.HandoffAt)
			c := p.level(w.UsedPercent, u.HandoffAt)
			line := fmt.Sprintf("    %-14s %s%s%s%s%s%s %4s", w.Name, c, filled, p.reset, p.dim, rest, p.reset, usage.Percent(w.UsedPercent))
			if !w.ResetsAt.IsZero() {
				line += fmt.Sprintf("   %sresets %s (%s)%s", p.dim, usage.When(w.ResetsAt, now), until(w.ResetsAt, now), p.reset)
			}
			fmt.Fprintln(out, line)
		}
	}
}
