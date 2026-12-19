// Package usage reads how much of its quota a coding agent has used, through
// the agent's own command-line tool. It never reads credentials and never
// sends a prompt, so a read costs no quota.
package usage

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Window is one usage window of one agent, already normalised.
type Window struct {
	Name        string    `json:"name"`                // "session", "weekly", "weekly Opus", ...
	UsedPercent float64   `json:"used_percent"`        // always 0 to 100
	ResetsAt    time.Time `json:"resets_at,omitempty"` // zero when unknown
	Minutes     int       `json:"minutes,omitempty"`   // window length, 0 when unknown
}

// Snapshot is what one probe read returned.
type Snapshot struct {
	Agent     string    `json:"agent"`
	Available bool      `json:"available"`        // false: this agent or login cannot report usage
	Reason    string    `json:"reason,omitempty"` // why not, when Available is false
	Plan      string    `json:"plan,omitempty"`   // "max", "plus", ... when reported
	Blocked   bool      `json:"blocked,omitempty"`
	Windows   []Window  `json:"windows,omitempty"`
	At        time.Time `json:"at"`
}

// Worst returns the window closest to its limit.
func (s Snapshot) Worst() (Window, bool) {
	if len(s.Windows) == 0 {
		return Window{}, false
	}
	w := s.Windows[0]
	for _, x := range s.Windows[1:] {
		if x.UsedPercent > w.UsedPercent {
			w = x
		}
	}
	return w, true
}

// WorstPercent is the highest used percentage, or 0 with no windows.
func (s Snapshot) WorstPercent() float64 {
	w, _ := s.Worst()
	return w.UsedPercent
}

// ResetsAt is when the agent can work again: the latest reset among the
// windows at or above atPercent (a blocked agent counts every window). Zero
// when unknown.
func (s Snapshot) ResetsAt(atPercent float64) time.Time {
	var t time.Time
	for _, w := range s.Windows {
		if (s.Blocked || w.UsedPercent >= atPercent) && w.ResetsAt.After(t) {
			t = w.ResetsAt
		}
	}
	return t
}

// Probe reads one agent's usage.
type Probe interface {
	Read(ctx context.Context) (Snapshot, error)
}

// Summary is one line for people: "session 34% (resets 17:00), weekly 61%".
func (s Snapshot) Summary(now time.Time) string {
	if !s.Available {
		if s.Reason == "" {
			return "usage not reported"
		}
		return "usage not reported: " + s.Reason
	}
	ws := append([]Window(nil), s.Windows...)
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].UsedPercent > ws[j].UsedPercent })
	var parts []string
	for _, w := range ws {
		parts = append(parts, w.Describe(now))
	}
	out := strings.Join(parts, ", ")
	if out == "" {
		out = "no limits reported"
	}
	if s.Blocked {
		out = "BLOCKED, " + out
	}
	return out
}

// Describe is "weekly 61% (resets Dec 24 16:30)".
func (w Window) Describe(now time.Time) string {
	out := fmt.Sprintf("%s %s", w.Name, Percent(w.UsedPercent))
	if !w.ResetsAt.IsZero() {
		out += " (resets " + When(w.ResetsAt, now) + ")"
	}
	return out
}

// Percent prints 5.7 as "6%" and 99.4 as "99%".
func Percent(p float64) string {
	return fmt.Sprintf("%.0f%%", p)
}

// When prints a time briefly in local time: "17:00" today, "Dec 24 16:30" later.
func When(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}
