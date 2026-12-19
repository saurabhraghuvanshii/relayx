package state

import (
	"fmt"
	"strings"

	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// BriefOptions cap how much of each list goes into a brief. The newest entries
// are kept, because they are the ones the next agent most needs.
type BriefOptions struct {
	MaxDecisions int
	MaxFiles     int
	MaxAttempts  int
	MaxNotes     int
	MaxMessages  int
	MaxMemory    int
	MaxPrefs     int
	MaxChanged   int
	MaxTailLines int
}

// DefaultBrief is the size used unless a caller asks for something else.
var DefaultBrief = BriefOptions{
	MaxDecisions: 12,
	MaxFiles:     25,
	MaxAttempts:  10,
	MaxNotes:     8,
	MaxMessages:  5,
	MaxMemory:    15,
	MaxPrefs:     15,
	MaxChanged:   40,
	MaxTailLines: 15,
}

// Brief renders the state as the short document an incoming agent reads
// instead of exploring the repository again. prefs is the person's global
// memory, the same in every project.
func Brief(s *State, prefs []Note, o BriefOptions) string {
	var b strings.Builder
	b.WriteString("# relayx brief\n")

	if s.Goal != "" {
		fmt.Fprintf(&b, "\n## Goal\n%s\n", s.Goal)
	} else {
		b.WriteString("\nNo goal recorded yet. Call relayx_set_goal once you know the task.\n")
	}
	writeAbout(&b, s)

	var last *Handoff
	if n := len(s.Handoffs); n > 0 {
		last = &s.Handoffs[n-1]
		fmt.Fprintf(&b, "\n## Handoff\n%s stopped: %s.", last.From, last.Reason)
		if n > 1 {
			fmt.Fprintf(&b, " This task has changed hands %d times.", n)
		}
		b.WriteString("\n")
		if line := quotaLine(s); line != "" {
			b.WriteString(line + "\n")
		}
	}

	if items := tail(s.Messages, o.MaxMessages); len(items) > 0 {
		b.WriteString("\n## What the person said (newest last)\n")
		writeOmitted(&b, len(s.Messages), len(items))
		for _, m := range items {
			writeItem(&b, clipText(m.Text, 400), "")
		}
	}

	if c := s.Checkpoint; c != nil {
		fmt.Fprintf(&b, "\n## Where things stand\n%s\n", c.Summary)
		if c.Next != "" {
			fmt.Fprintf(&b, "Next: %s\n", c.Next)
		}
		if c.By != "" {
			fmt.Fprintf(&b, "(checkpoint by %s, %s)\n", c.By, c.At.Format("2006-01-02 15:04 MST"))
		}
	}

	if len(s.Plan) > 0 {
		b.WriteString("\n## Plan\n")
		for _, st := range s.Plan {
			fmt.Fprintf(&b, "%s %d. %s\n", stepMark(st.Status), st.ID, st.Text)
		}
	}

	if items := tail(s.Decisions, o.MaxDecisions); len(items) > 0 {
		b.WriteString("\n## Decisions already made\n")
		writeOmitted(&b, len(s.Decisions), len(items))
		for _, d := range items {
			writeItem(&b, d.Text, d.Why)
		}
	}

	if items := tail(s.Files, o.MaxFiles); len(items) > 0 {
		b.WriteString("\n## Files that matter\n")
		writeOmitted(&b, len(s.Files), len(items))
		for _, f := range items {
			writeItem(&b, f.Path, f.Note)
		}
	}

	if items := tail(s.Attempts, o.MaxAttempts); len(items) > 0 {
		b.WriteString("\n## Tried and failed (do not repeat)\n")
		writeOmitted(&b, len(s.Attempts), len(items))
		for _, a := range items {
			writeItem(&b, a.What, a.Why)
		}
	}

	writeMemory(&b, s, prefs, o)

	if items := tail(s.Notes, o.MaxNotes); len(items) > 0 {
		b.WriteString("\n## Notes\n")
		writeOmitted(&b, len(s.Notes), len(items))
		for _, n := range items {
			writeItem(&b, n.Text, "")
		}
	}

	if last != nil {
		if items := head(last.Changed, o.MaxChanged); len(items) > 0 {
			b.WriteString("\n## Uncommitted changes at handoff (git status)\n")
			for _, line := range items {
				fmt.Fprintf(&b, "    %s\n", line)
			}
			if extra := len(last.Changed) - len(items); extra > 0 {
				fmt.Fprintf(&b, "    ... and %d more\n", extra)
			}
		}
		// The raw output is only worth its tokens when the agent left no
		// checkpoint of its own.
		if s.Checkpoint == nil && last.Tail != "" {
			lines := tail(strings.Split(strings.TrimRight(last.Tail, "\n"), "\n"), o.MaxTailLines)
			fmt.Fprintf(&b, "\n## Last output from %s\n", last.From)
			for _, line := range lines {
				fmt.Fprintf(&b, "    %s\n", line)
			}
		}
	}
	return b.String()
}

// Context is what a new task's first agent learns before it starts: what the
// project is, what the person prefers and what earlier tasks found out. It is
// "" when there is nothing to say beyond the hint to write a summary.
func Context(s *State, prefs []Note, o BriefOptions) string {
	var b strings.Builder
	writeAbout(&b, s)
	writeMemory(&b, s, prefs, o)
	return b.String()
}

func writeAbout(b *strings.Builder, s *State) {
	if s.About != "" {
		fmt.Fprintf(b, "\n## This project\n%s\n", s.About)
		return
	}
	b.WriteString("\nNo project summary yet. Once you know what this project is, save one with relayx_note scope about.\n")
}

func writeMemory(b *strings.Builder, s *State, prefs []Note, o BriefOptions) {
	if items := tail(s.Memory, o.MaxMemory); len(items) > 0 {
		b.WriteString("\n## Project memory (from earlier tasks)\n")
		writeOmitted(b, len(s.Memory), len(items))
		for _, n := range items {
			writeItem(b, n.Text, "")
		}
	}
	if items := tail(prefs, o.MaxPrefs); len(items) > 0 {
		b.WriteString("\n## The person's preferences (all projects; follow unless the task says otherwise)\n")
		writeOmitted(b, len(prefs), len(items))
		for _, n := range items {
			writeItem(b, n.Text, "")
		}
	}
}

// quotaLine is one line on the incoming agent's own quota, from its latest
// reading, or "" when there is none worth its tokens.
func quotaLine(s *State) string {
	snap, ok := s.Usage[s.Active]
	if s.Active == "" || !ok || !snap.Available || len(snap.Windows) == 0 {
		return ""
	}
	var parts []string
	for _, w := range snap.Windows {
		p := w.Name + " " + usage.Percent(w.UsedPercent) + " used"
		if !w.ResetsAt.IsZero() {
			p += " (resets " + w.ResetsAt.Local().Format("Jan 2 15:04 MST") + ")"
		}
		parts = append(parts, p)
	}
	return "Your quota: " + strings.Join(parts, ", ") + "."
}

// EstimateTokens is a rough size for a piece of text: about four characters
// per token. It is for showing people the order of magnitude, nothing more.
func EstimateTokens(text string) int {
	return (len(text) + 3) / 4
}

func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func stepMark(status string) string {
	switch status {
	case Done:
		return "[x]"
	case Doing:
		return "[~]"
	case Dropped:
		return "[-]"
	default:
		return "[ ]"
	}
}

func writeItem(b *strings.Builder, text, detail string) {
	if detail != "" {
		fmt.Fprintf(b, "- %s: %s\n", text, detail)
		return
	}
	fmt.Fprintf(b, "- %s\n", text)
}

func writeOmitted(b *strings.Builder, total, shown int) {
	if total > shown {
		fmt.Fprintf(b, "(%d older entries left out)\n", total-shown)
	}
}

func tail[T any](items []T, max int) []T {
	if max > 0 && len(items) > max {
		return items[len(items)-max:]
	}
	return items
}

func head[T any](items []T, max int) []T {
	if max > 0 && len(items) > max {
		return items[:max]
	}
	return items
}
