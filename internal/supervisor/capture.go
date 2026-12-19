package supervisor

import (
	"io"
	"regexp"
	"strings"
	"sync"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)

// capture passes an agent's output through to the terminal and the log file
// while remembering the last lines, which are what limit detection reads.
type capture struct {
	mu      sync.Mutex
	sinks   []io.Writer
	max     int
	lines   []string
	partial strings.Builder
}

func newCapture(max int, sinks ...io.Writer) *capture {
	if max < 1 {
		max = 1
	}
	return &capture{max: max, sinks: sinks}
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.sinks {
		if w != nil {
			w.Write(p) // a failing sink must not stop the agent
		}
	}
	for _, b := range p {
		if b == '\n' {
			c.push(c.partial.String())
			c.partial.Reset()
			continue
		}
		c.partial.WriteByte(b)
	}
	return len(p), nil
}

func (c *capture) push(line string) {
	line = strings.TrimRight(ansi.ReplaceAllString(line, ""), "\r \t")
	// Progress bars redraw one line with carriage returns; keep the last draw.
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	c.lines = append(c.lines, line)
	if len(c.lines) > c.max {
		c.lines = c.lines[len(c.lines)-c.max:]
	}
}

// Tail returns the last lines seen, oldest first, including an unfinished line.
func (c *capture) Tail() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]string(nil), c.lines...)
	if c.partial.Len() > 0 {
		out = append(out, strings.TrimRight(ansi.ReplaceAllString(c.partial.String(), ""), "\r \t"))
	}
	return out
}
