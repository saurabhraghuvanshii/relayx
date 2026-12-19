package supervisor

import (
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/relayx/internal/config"
)

func TestLimitHitWithDefaultPatterns(t *testing.T) {
	cfg := config.Default()
	strong, _ := config.Compile(cfg.StrongLimit)
	weak, _ := config.Compile(cfg.WeakLimit)

	cases := []struct {
		name string
		tail string
		exit int
		want bool
	}{
		{"claude style", "Claude AI usage limit reached|1765000000", 1, true},
		{"codex style", "You've hit your usage limit. Upgrade to Pro or try again in 3 hours.", 1, true},
		{"gemini style", "Error: [429] RESOURCE_EXHAUSTED: Quota exceeded for quota metric", 1, true},
		{"api error body", `{"type":"error","error":{"type":"rate_limit_error"}}`, 1, true},
		{"strong, clean exit, last line", "Weekly limit reached. Resets Monday.", 0, true},
		{"weak, error exit", "request failed: 429 Too Many Requests", 1, true},
		{"weak, clean exit", "Added retry on 429 Too Many Requests.", 0, false},
		{"strong but early, clean exit", "Documented the usage limit.\nb\nc\nd\nDone.", 0, false},
		{"ordinary failure", "panic: nil pointer dereference", 2, false},
		{"ordinary success", "All tests pass.", 0, false},
	}
	for _, c := range cases {
		_, got := limitHit(strings.Split(c.tail, "\n"), c.exit, strong, weak)
		if got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCaptureKeepsCleanLastLines(t *testing.T) {
	c := newCapture(2)
	c.Write([]byte("one\ntw"))
	c.Write([]byte("o\n\x1b[31mthree\x1b[0m\r\nprogress 10%\rprogress 100%\npart"))
	got := strings.Join(c.Tail(), "|")
	if got != "three|progress 100%|part" {
		t.Errorf("tail = %q", got)
	}
}
