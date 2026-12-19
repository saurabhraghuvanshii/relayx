package supervisor

import (
	"regexp"
	"strings"
)

// successTail is how many final lines are checked when an agent exits cleanly.
// It is small on purpose: an agent that finished a task about rate limiting
// will mention limits in its summary, and that must not look like a quota error.
const successTail = 3

// limitHit reports whether the end of an agent's output says it ran out of
// quota, and the line that says so.
//
// A strong pattern counts whatever the exit code, but after a clean exit only
// the last few lines are read. A weak pattern counts only after an error exit.
func limitHit(tail []string, exitCode int, strong, weak []*regexp.Regexp) (string, bool) {
	lines := nonEmpty(tail)
	if exitCode == 0 {
		if len(lines) > successTail {
			lines = lines[len(lines)-successTail:]
		}
		return firstMatch(lines, strong)
	}
	if line, ok := firstMatch(lines, strong); ok {
		return line, true
	}
	return firstMatch(lines, weak)
}

func firstMatch(lines []string, patterns []*regexp.Regexp) (string, bool) {
	// Read from the end: the last thing an agent printed is the best evidence.
	for i := len(lines) - 1; i >= 0; i-- {
		for _, re := range patterns {
			if re.MatchString(lines[i]) {
				return strings.TrimSpace(lines[i]), true
			}
		}
	}
	return "", false
}

func nonEmpty(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}
