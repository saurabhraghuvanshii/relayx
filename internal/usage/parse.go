package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Both sources are marked experimental by their makers. The parsers read only
// the fields they need, treat every field as optional, and never turn a
// missing number into 0%.

// errNoReply means the output never contained the reply being waited for.
var errNoReply = errors.New("no usage reply in the output")

// ---- Claude Code: control request "get_usage" ----

type claudeEnvelope struct {
	Type     string `json:"type"`
	Response *struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Error     string          `json:"error"`
		Response  json.RawMessage `json:"response"`
	} `json:"response"`
}

type claudeUsage struct {
	SubscriptionType    *string                    `json:"subscription_type"`
	RateLimitsAvailable *bool                      `json:"rate_limits_available"`
	RateLimits          map[string]json.RawMessage `json:"rate_limits"`
}

type claudeWindow struct {
	Utilization        *float64 `json:"utilization"`
	UtilizationPrecise *float64 `json:"utilization_precise"`
	ResetsAt           *string  `json:"resets_at"`
	LockedReason       any      `json:"locked_reason"`
}

type claudeLimit struct {
	Kind           string   `json:"kind"`
	Group          string   `json:"group"`
	Percent        *float64 `json:"percent"`
	PercentPrecise *float64 `json:"percent_precise"`
	Severity       string   `json:"severity"`
	ResetsAt       *string  `json:"resets_at"`
	IsActive       *bool    `json:"is_active"`
	Scope          *struct {
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

// claudeNamed are the named windows read when the "limits" list is missing.
var claudeNamed = []struct{ key, name string }{
	{"five_hour", "session"},
	{"seven_day", "weekly"},
	{"seven_day_opus", "weekly Opus"},
	{"seven_day_sonnet", "weekly Sonnet"},
}

// ParseClaude reads the stdout of a get_usage exchange: one JSON object per
// line, of which only the control_response for requestID matters.
func ParseClaude(out []byte, requestID string, now time.Time) (Snapshot, error) {
	snap := Snapshot{Agent: "claude", At: now}
	var reply json.RawMessage
	found := false
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var env claudeEnvelope
		if json.Unmarshal(sc.Bytes(), &env) != nil || env.Type != "control_response" || env.Response == nil {
			continue
		}
		if env.Response.RequestID != requestID {
			continue
		}
		if env.Response.Subtype == "error" {
			return snap, fmt.Errorf("claude refused the usage request: %s", env.Response.Error)
		}
		reply, found = env.Response.Response, true
		break
	}
	if !found {
		return snap, errNoReply
	}

	var u claudeUsage
	if err := json.Unmarshal(reply, &u); err != nil {
		return snap, fmt.Errorf("claude usage reply: %w", err)
	}
	if u.SubscriptionType != nil {
		snap.Plan = *u.SubscriptionType
	}
	if u.RateLimitsAvailable == nil || !*u.RateLimitsAvailable || u.RateLimits == nil {
		snap.Reason = "this login does not report limits (API key, Bedrock or Vertex)"
		return snap, nil
	}
	snap.Available = true

	// Locked windows mean blocked, whatever their percentages say.
	for _, raw := range u.RateLimits {
		var w claudeWindow
		if json.Unmarshal(raw, &w) == nil && w.LockedReason != nil {
			snap.Blocked = true
		}
	}

	// Prefer the normalised "limits" list; fall back to the named windows.
	var limits []claudeLimit
	if raw, ok := u.RateLimits["limits"]; ok && json.Unmarshal(raw, &limits) == nil && len(limits) > 0 {
		for _, l := range limits {
			if l.IsActive != nil && !*l.IsActive {
				continue
			}
			p := firstNumber(l.PercentPrecise, l.Percent)
			if p == nil {
				continue
			}
			snap.Windows = append(snap.Windows, Window{
				Name:        claudeLimitName(l),
				UsedPercent: clamp(*p),
				ResetsAt:    parseISO(l.ResetsAt),
				Minutes:     claudeMinutes(l.Group),
			})
		}
		return snap, nil
	}
	for _, n := range claudeNamed {
		raw, ok := u.RateLimits[n.key]
		if !ok {
			continue
		}
		var w *claudeWindow
		if json.Unmarshal(raw, &w) != nil || w == nil {
			continue
		}
		p := firstNumber(w.UtilizationPrecise, w.Utilization)
		if p == nil {
			continue
		}
		snap.Windows = append(snap.Windows, Window{
			Name:        n.name,
			UsedPercent: clamp(*p),
			ResetsAt:    parseISO(w.ResetsAt),
			Minutes:     claudeMinutes(n.name),
		})
	}
	return snap, nil
}

func claudeLimitName(l claudeLimit) string {
	name := l.Group
	switch {
	case name == "" && l.Kind != "":
		name = l.Kind
	case name == "five_hour":
		name = "session"
	}
	if l.Scope != nil && l.Scope.Model != nil && l.Scope.Model.DisplayName != "" {
		name += " " + l.Scope.Model.DisplayName
	}
	return name
}

func claudeMinutes(group string) int {
	switch {
	case strings.HasPrefix(group, "session"), group == "five_hour":
		return 300
	case strings.HasPrefix(group, "weekly"):
		return 7 * 24 * 60
	}
	return 0
}

// ---- Codex: app-server "account/rateLimits/read" ----

type codexReply struct {
	ID    *int `json:"id"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result *struct {
		OrdinaryUsageAllowed *bool                     `json:"ordinaryUsageAllowed"`
		RateLimits           *codexSnapshot            `json:"rateLimits"`
		RateLimitsByLimitID  map[string]*codexSnapshot `json:"rateLimitsByLimitId"`
	} `json:"result"`
}

type codexSnapshot struct {
	LimitID              *string      `json:"limitId"`
	PlanType             *string      `json:"planType"`
	Primary              *codexWindow `json:"primary"`
	Secondary            *codexWindow `json:"secondary"`
	RateLimitReachedType *string      `json:"rateLimitReachedType"`
	SpendControlReached  *bool        `json:"spendControlReached"`
}

type codexWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int     `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"` // unix seconds
}

// ParseCodex reads app-server stdout and returns the reply with the given id.
func ParseCodex(out []byte, id int, now time.Time) (Snapshot, error) {
	snap := Snapshot{Agent: "codex", At: now}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var r codexReply
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.ID == nil || *r.ID != id {
			continue
		}
		if r.Error != nil {
			// A signed-out Codex answers with an error: that is "not
			// available", not a failure.
			snap.Reason = "codex says: " + r.Error.Message
			return snap, nil
		}
		if r.Result == nil {
			return snap, errNoReply
		}
		return codexSnap(snap, r), nil
	}
	return snap, errNoReply
}

func codexSnap(snap Snapshot, r codexReply) Snapshot {
	res := r.Result
	b := res.RateLimitsByLimitID["codex"]
	if b == nil {
		b = res.RateLimits
	}
	snap.Available = true
	if res.OrdinaryUsageAllowed != nil && !*res.OrdinaryUsageAllowed {
		snap.Blocked = true
	}
	if b == nil {
		return snap
	}
	if b.PlanType != nil {
		snap.Plan = *b.PlanType
	}
	if b.RateLimitReachedType != nil || (b.SpendControlReached != nil && *b.SpendControlReached) {
		snap.Blocked = true
	}
	for _, w := range []*codexWindow{b.Primary, b.Secondary} {
		if w == nil || w.UsedPercent == nil {
			continue
		}
		win := Window{UsedPercent: clamp(*w.UsedPercent)}
		if w.WindowDurationMins != nil {
			win.Minutes = *w.WindowDurationMins
		}
		if w.ResetsAt != nil && *w.ResetsAt > 0 {
			win.ResetsAt = time.Unix(*w.ResetsAt, 0).UTC()
		}
		win.Name = windowName(win.Minutes)
		snap.Windows = append(snap.Windows, win)
	}
	sort.SliceStable(snap.Windows, func(i, j int) bool { return snap.Windows[i].Minutes < snap.Windows[j].Minutes })
	return snap
}

// ParseCodexUpdate reads the params of an app-server
// "account/rateLimits/updated" notification, which a running Codex sends after
// each reply. It reports false for limits other than the main Codex one.
func ParseCodexUpdate(params []byte, now time.Time) (Snapshot, bool) {
	var p struct {
		RateLimits *codexSnapshot `json:"rateLimits"`
	}
	if json.Unmarshal(params, &p) != nil || p.RateLimits == nil {
		return Snapshot{}, false
	}
	if id := p.RateLimits.LimitID; id != nil && *id != "codex" {
		return Snapshot{}, false
	}
	var r codexReply
	r.Result = &struct {
		OrdinaryUsageAllowed *bool                     `json:"ordinaryUsageAllowed"`
		RateLimits           *codexSnapshot            `json:"rateLimits"`
		RateLimitsByLimitID  map[string]*codexSnapshot `json:"rateLimitsByLimitId"`
	}{RateLimits: p.RateLimits}
	snap := codexSnap(Snapshot{Agent: "codex", At: now}, r)
	return snap, len(snap.Windows) > 0 || snap.Blocked
}

// windowName names a window by its length, the way people talk about them.
func windowName(minutes int) string {
	switch {
	case minutes == 0:
		return "limit"
	case minutes <= 24*60:
		return "session"
	case minutes <= 8*24*60:
		return "weekly"
	case minutes <= 31*24*60:
		return "monthly"
	}
	return fmt.Sprintf("%d-day", minutes/(24*60))
}

// ---- helpers ----

func firstNumber(ps ...*float64) *float64 {
	for _, p := range ps {
		if p != nil {
			return p
		}
	}
	return nil
}

func clamp(p float64) float64 {
	switch {
	case p < 0:
		return 0
	case p > 100:
		return 100
	}
	return p
}

func parseISO(s *string) time.Time {
	if s == nil || *s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999Z0700"} {
		if t, err := time.Parse(layout, *s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
