package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/baton/internal/usage"
)

// Claude Code's stream-json mode is a two-way channel: baton sends the prompt
// as a message, reads every event the agent emits, and can interrupt it and
// send one more message. That allows a soft stop: "write a checkpoint, then
// end", instead of killing the agent mid-edit.

// stopMessage is what the agent gets after an interrupt. Keep it short: it is
// paid for in tokens.
const stopMessage = "Stop now: %s. Call baton_checkpoint with where things stand and the next step, then end your turn. Do no other work."

// streamFlags are added to the agent's args when stream_json is on.
var streamFlags = []string{"--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}

// streamResult is the end of one turn.
type streamResult struct {
	isError bool
	text    string
}

// stream drives one agent in stream-json mode.
type stream struct {
	mu     sync.Mutex
	stdin  io.WriteCloser
	closed bool

	results chan streamResult   // one per finished turn
	limits  chan usage.Snapshot // from rate_limit_event, newest wins
	last    streamResult
}

func newStream(stdin io.WriteCloser) *stream {
	return &stream{stdin: stdin, results: make(chan streamResult, 8), limits: make(chan usage.Snapshot, 1)}
}

// send writes one JSON message to the agent.
func (st *stream) send(v any) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return
	}
	data, _ := json.Marshal(v)
	st.stdin.Write(append(data, '\n'))
}

// errSoftTimeout means the agent did not finish a turn in time.
var errSoftTimeout = errors.New("no reply in time")

// checkpointSeconds is how long an agent gets to write its checkpoint.
const checkpointSeconds = 90

func (st *stream) isClosed() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.closed
}

func (st *stream) close() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.closed {
		st.closed = true
		st.stdin.Close()
	}
}

func userMessage(text string) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
}

// read renders the agent's events as text into out and reports turn ends and
// usage. It returns when the agent's stdout closes.
func (st *stream) read(r io.Reader, out io.Writer, raw io.Writer) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if raw != nil {
				raw.Write(line)
			}
			st.render(line, out)
		}
		if err != nil {
			return
		}
	}
}

type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Message *struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
	IsError       bool   `json:"is_error"`
	Result        string `json:"result"`
	RateLimitInfo *struct {
		Status         string `json:"status"`
		ResetsAt       int64  `json:"resetsAt"`
		RateLimitType  string `json:"rateLimitType"`
		UnifiedWindows map[string]struct {
			Utilization *float64 `json:"utilization"`
			ResetsAt    int64    `json:"resetsAt"`
			Status      string   `json:"status"`
		} `json:"unifiedWindows"`
	} `json:"rate_limit_info"`
}

func (st *stream) render(line []byte, out io.Writer) {
	var ev event
	if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
		out.Write(line) // not an event: pass it through
		return
	}
	switch ev.Type {
	case "assistant":
		if ev.Message == nil {
			return
		}
		for _, c := range ev.Message.Content {
			switch c.Type {
			case "text":
				if t := strings.TrimSpace(c.Text); t != "" {
					fmt.Fprintln(out, t)
				}
			case "tool_use":
				fmt.Fprintf(out, "  > %s%s\n", c.Name, toolHint(c.Input))
			}
		}
	case "result":
		res := streamResult{isError: ev.IsError || strings.HasPrefix(ev.Subtype, "error"), text: ev.Result}
		if res.isError && strings.TrimSpace(ev.Result) != "" {
			fmt.Fprintln(out, strings.TrimSpace(ev.Result))
		}
		select { // never block the reader; eight turns is far more than happens
		case st.results <- res:
		default:
		}
	case "rate_limit_event":
		if snap, ok := limitSnapshot(ev); ok {
			select { // keep only the newest
			case <-st.limits:
			default:
			}
			st.limits <- snap
		}
	}
}

// limitSnapshot turns a rate_limit_event into a usage reading. Utilization
// here is 0 to 1 and times are unix seconds.
func limitSnapshot(ev event) (usage.Snapshot, bool) {
	info := ev.RateLimitInfo
	if info == nil {
		return usage.Snapshot{}, false
	}
	snap := usage.Snapshot{Available: true, Blocked: info.Status == "rejected", At: time.Now()}
	for key, w := range info.UnifiedWindows {
		if w.Status == "rejected" {
			snap.Blocked = true
		}
		if w.Utilization == nil {
			continue
		}
		win := usage.Window{Name: windowLabel(key), UsedPercent: *w.Utilization * 100}
		if w.ResetsAt > 0 {
			win.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
		}
		snap.Windows = append(snap.Windows, win)
	}
	if len(snap.Windows) == 0 && !snap.Blocked {
		return snap, false
	}
	return snap, true
}

func windowLabel(key string) string {
	switch key {
	case "five_hour":
		return "session"
	case "seven_day":
		return "weekly"
	}
	return strings.ReplaceAll(key, "_", " ")
}

// toolHint is a short view of a tool call's input: its command, path or pattern.
func toolHint(input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "description"} {
		if v, ok := in[k].(string); ok && v != "" {
			v = strings.Join(strings.Fields(v), " ")
			return ": " + clip(v, 100)
		}
	}
	return ""
}
