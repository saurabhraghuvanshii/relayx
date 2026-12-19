package usage

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a fake claude or codex: when RELAYX_TEST_PROBE is
// set it plays that part instead of running the tests.
func TestMain(m *testing.M) {
	if part := os.Getenv("RELAYX_TEST_PROBE"); part != "" {
		os.Exit(fakeCLI(part))
	}
	os.Exit(m.Run())
}

func fakeCLI(part string) int {
	in := bufio.NewScanner(os.Stdin)
	switch part {
	case "claude-ok":
		for in.Scan() {
		}
		fmt.Println(`{"type":"active_goal"}`)
		fmt.Printf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":42,"resets_at":"2026-12-19T15:00:00Z"}}}}}`+"\n", claudeRequestID)
		return 0
	case "codex-ok":
		// Answers only once all three lines arrived, then waits for stdin to
		// close, like the real server.
		for n := 0; n < 3 && in.Scan(); n++ {
		}
		fmt.Println(`{"id":1,"result":{}}`)
		fmt.Println(`{"method":"configWarning","params":{}}`)
		fmt.Println(`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":80,"windowDurationMins":300,"resetsAt":1797692735}}}}`)
		for in.Scan() {
		}
		return 0
	case "codex-signed-out":
		for n := 0; n < 3 && in.Scan(); n++ {
		}
		fmt.Println(`{"error":{"code":-32600,"message":"codex account authentication required to read rate limits"},"id":2}`)
		for in.Scan() {
		}
		return 0
	case "garbage":
		fmt.Println("this is not json")
		return 0
	case "exit-early":
		return 3
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	return 99
}

func fake(t *testing.T, kind, part string) Probe {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return New(kind, "agent", self, []string{"RELAYX_TEST_PROBE=" + part})
}

func TestClaudeProbe(t *testing.T) {
	s, err := fake(t, KindClaude, "claude-ok").Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Agent != "agent" || !s.Available || s.WorstPercent() != 42 {
		t.Fatalf("got %+v", s)
	}
}

func TestCodexProbe(t *testing.T) {
	s, err := fake(t, KindCodex, "codex-ok").Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !s.Available || s.WorstPercent() != 80 || s.Windows[0].Name != "session" {
		t.Fatalf("got %+v", s)
	}
}

func TestCodexSignedOutIsUnavailable(t *testing.T) {
	s, err := fake(t, KindCodex, "codex-signed-out").Read(context.Background())
	if err != nil || s.Available {
		t.Fatalf("got %+v, %v", s, err)
	}
}

func TestProbeFailures(t *testing.T) {
	for _, part := range []string{"garbage", "exit-early"} {
		for _, kind := range []string{KindClaude, KindCodex} {
			s, err := fake(t, kind, part).Read(context.Background())
			if err == nil || s.Available {
				t.Errorf("%s/%s: got %+v, %v", kind, part, s, err)
			}
		}
	}
	if _, err := New(KindClaude, "a", "relayx-no-such-command", nil).Read(context.Background()); err == nil {
		t.Error("missing command: want an error")
	}
}

func TestProbeTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := fake(t, KindCodex, "hang").Read(ctx)
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("got %v", err)
	}
	if time.Since(began) > 5*time.Second {
		t.Fatalf("took %v", time.Since(began))
	}
}

func TestNoneProbe(t *testing.T) {
	s, err := New(KindNone, "gemini", "gemini", nil).Read(context.Background())
	if err != nil || s.Available || s.Agent != "gemini" {
		t.Fatalf("got %+v, %v", s, err)
	}
}
