package usage

import (
	"os"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The fixture is a real reply from a Max login, captured 2026-12-19.
func TestParseClaudeRealMax(t *testing.T) {
	out := strings.ReplaceAll(string(read(t, "claude-max.jsonl")), `"relayx-1"`, `"x"`)
	s, err := ParseClaude([]byte(out), "x", now)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Available || s.Blocked || s.Plan != "max" {
		t.Fatalf("got %+v", s)
	}
	// Only the active entry of "limits" counts; the scoped one is inactive.
	if len(s.Windows) != 1 {
		t.Fatalf("windows = %+v", s.Windows)
	}
	w := s.Windows[0]
	if w.Name != "weekly" || w.UsedPercent != 5.7 || w.Minutes != 7*24*60 {
		t.Fatalf("window = %+v", w)
	}
	if want := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC); !w.ResetsAt.Equal(want) {
		t.Fatalf("resets %v, want %v", w.ResetsAt, want)
	}
}

func TestParseClaudeNamedWindowsFallback(t *testing.T) {
	out := `{"type":"control_response","response":{"subtype":"success","request_id":"x","response":{"subscription_type":"pro","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":91,"resets_at":"2026-12-19T15:00:00Z"},"seven_day":{"utilization":null,"resets_at":null},"seven_day_opus":null}}}}`
	s, err := ParseClaude([]byte(out), "x", now)
	if err != nil {
		t.Fatal(err)
	}
	// seven_day has no number: it is left out, not reported as 0%.
	if len(s.Windows) != 1 || s.Windows[0].Name != "session" || s.Windows[0].UsedPercent != 91 {
		t.Fatalf("got %+v", s.Windows)
	}
}

func TestParseClaudeLockedIsBlocked(t *testing.T) {
	out := `{"type":"control_response","response":{"subtype":"success","request_id":"x","response":{"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":99.6,"locked_reason":"limit"}}}}}`
	s, _ := ParseClaude([]byte(out), "x", now)
	if !s.Blocked {
		t.Fatalf("want blocked: %+v", s)
	}
}

func TestParseClaudeAPIKeyIsUnavailable(t *testing.T) {
	out := `{"type":"control_response","response":{"subtype":"success","request_id":"x","response":{"subscription_type":null,"rate_limits_available":false,"rate_limits":null}}}`
	s, err := ParseClaude([]byte(out), "x", now)
	if err != nil || s.Available || s.Reason == "" {
		t.Fatalf("got %+v, %v", s, err)
	}
}

func TestParseClaudeErrors(t *testing.T) {
	if _, err := ParseClaude([]byte(`{"type":"control_response","response":{"subtype":"error","request_id":"x","error":"nope"}}`), "x", now); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("error reply: %v", err)
	}
	// Another request's reply and garbage are skipped.
	if _, err := ParseClaude([]byte("garbage\n{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"other\",\"response\":{}}}\n"), "x", now); err != errNoReply {
		t.Fatalf("got %v", err)
	}
}

// The fixture is a real reply from a Plus login, captured 2026-12-19.
func TestParseCodexRealPlus(t *testing.T) {
	s, err := ParseCodex(read(t, "codex-plus.jsonl"), 2, now)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Available || s.Blocked || s.Plan != "plus" || len(s.Windows) != 2 {
		t.Fatalf("got %+v", s)
	}
	if s.Windows[0].Name != "session" || s.Windows[0].Minutes != 300 || s.Windows[1].Name != "weekly" {
		t.Fatalf("windows = %+v", s.Windows)
	}
	if !s.Windows[0].ResetsAt.Equal(time.Unix(1797692735, 0)) {
		t.Fatalf("reset = %v", s.Windows[0].ResetsAt)
	}
}

func TestParseCodexBlocked(t *testing.T) {
	for _, body := range []string{
		`{"ordinaryUsageAllowed":false,"rateLimits":{"primary":{"usedPercent":40}}}`,
		`{"rateLimits":{"primary":{"usedPercent":99.2},"rateLimitReachedType":"rate_limit_reached"}}`,
		`{"rateLimits":{"spendControlReached":true}}`,
	} {
		s, err := ParseCodex([]byte(`{"id":2,"result":`+body+`}`), 2, now)
		if err != nil || !s.Blocked {
			t.Errorf("%s: got %+v, %v", body, s, err)
		}
	}
	// null means unknown, not blocked.
	s, _ := ParseCodex([]byte(`{"id":2,"result":{"ordinaryUsageAllowed":null,"rateLimits":{"primary":{"usedPercent":10}}}}`), 2, now)
	if s.Blocked {
		t.Fatal("null ordinaryUsageAllowed must not block")
	}
}

func TestParseCodexSignedOut(t *testing.T) {
	out := `{"id":1,"result":{}}
{"method":"configWarning","params":{}}
{"error":{"code":-32600,"message":"codex account authentication required to read rate limits"},"id":2}`
	s, err := ParseCodex([]byte(out), 2, now)
	if err != nil || s.Available || !strings.Contains(s.Reason, "authentication") {
		t.Fatalf("got %+v, %v", s, err)
	}
}

func TestSummaryAndResets(t *testing.T) {
	s := Snapshot{Available: true, Windows: []Window{
		{Name: "session", UsedPercent: 34, ResetsAt: now.Add(2 * time.Hour)},
		{Name: "weekly", UsedPercent: 95, ResetsAt: now.Add(72 * time.Hour)},
	}}
	if w, _ := s.Worst(); w.Name != "weekly" {
		t.Fatalf("worst = %v", w)
	}
	got := s.Summary(now)
	if !strings.HasPrefix(got, "weekly 95% (resets ") || !strings.Contains(got, "session 34%") {
		t.Fatalf("summary = %q", got)
	}
	if !s.ResetsAt(90).Equal(now.Add(72 * time.Hour)) {
		t.Fatalf("resets = %v", s.ResetsAt(90))
	}
	if (Snapshot{Reason: "no probe"}).Summary(now) != "usage not reported: no probe" {
		t.Fatal("unavailable summary")
	}
}

func TestDefaultKind(t *testing.T) {
	for cmd, want := range map[string]string{
		"claude": KindClaude, "/usr/bin/claude": KindClaude, "Codex.exe": KindCodex,
		"gemini": KindNone, "cursor-agent": KindNone,
	} {
		if got := DefaultKind(cmd); got != want {
			t.Errorf("%s: got %s, want %s", cmd, got, want)
		}
	}
}

func TestParseCodexUpdate(t *testing.T) {
	now := time.Unix(1797691000, 0)
	params := []byte(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":2,"windowDurationMins":300,"resetsAt":1797695141},"secondary":{"usedPercent":0,"windowDurationMins":10080,"resetsAt":1798281941},"planType":"plus","rateLimitReachedType":null}}`)
	snap, ok := ParseCodexUpdate(params, now)
	if !ok || snap.Blocked || len(snap.Windows) != 2 || snap.Windows[0].Name != "session" || snap.Windows[0].UsedPercent != 2 {
		t.Fatalf("got %+v ok=%v", snap, ok)
	}
	if _, ok := ParseCodexUpdate([]byte(`{"rateLimits":{"limitId":"other","primary":{"usedPercent":50}}}`), now); ok {
		t.Fatal("a limit other than codex should be ignored")
	}
	snap, ok = ParseCodexUpdate([]byte(`{"rateLimits":{"limitId":"codex","rateLimitReachedType":"primary"}}`), now)
	if !ok || !snap.Blocked {
		t.Fatalf("reached limit should block: %+v", snap)
	}
}
