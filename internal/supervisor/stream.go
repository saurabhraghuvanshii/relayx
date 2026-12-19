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

	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// A two-way agent is driven over a channel: relayx sends the prompt as a
// message, reads every event the agent emits, and can interrupt a turn and
// send one more message. That allows a soft stop ("write a checkpoint, then
// end") instead of killing the agent mid-edit, and it lets a person keep
// talking to the agent between turns.
//
// stream is the part every protocol shares; proto is the wire format:
// Claude Code's stream-json, Codex's app-server, or Agent Client Protocol.

// stopMessage is what the agent gets after an interrupt. Keep it short: it is
// paid for in tokens.
const stopMessage = "Stop now: %s. Call relayx_checkpoint with where things stand and the next step, then end your turn. Do no other work."

// streamFlags are added to the agent's args for the stream-json protocol.
var streamFlags = []string{"--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}

// streamResult is the end of one turn.
type streamResult struct {
	isError bool
	text    string
}

// proto is one agent's wire format. Its methods run with the stream's
// lock not held; handle runs on the reader goroutine.
type proto interface {
	begin(st *stream, prompt string) // any handshake, then the first turn
	say(st *stream, text string)     // one more turn
	interrupt(st *stream)            // end the current turn early
	handle(st *stream, line []byte, out io.Writer)
}

// stream drives one two-way agent.
type stream struct {
	mu     sync.Mutex
	stdin  io.WriteCloser
	closed bool
	p      proto

	results chan streamResult   // one per finished turn
	limits  chan usage.Snapshot // live usage, newest wins
	last    streamResult
}

func newStream(stdin io.WriteCloser, p proto) *stream {
	return &stream{stdin: stdin, p: p, results: make(chan streamResult, 8), limits: make(chan usage.Snapshot, 1)}
}

// newProto returns the wire format for a protocol name from the config.
func newProto(name, root string) proto {
	switch name {
	case "app-server":
		return &appServer{root: root}
	case "acp":
		return &acp{root: root}
	}
	return claudeStream{root: root}
}

func (st *stream) begin(prompt string) { st.p.begin(st, prompt) }
func (st *stream) say(text string)     { st.p.say(st, text) }
func (st *stream) interrupt()          { st.p.interrupt(st) }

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

// finish reports the end of a turn without ever blocking the reader; eight
// unread turns is far more than happens.
func (st *stream) finish(r streamResult) {
	select {
	case st.results <- r:
	default:
	}
}

// limit reports a usage reading, keeping only the newest.
func (st *stream) limit(snap usage.Snapshot) {
	st.mu.Lock()
	defer st.mu.Unlock()
	select {
	case <-st.limits:
	default:
	}
	st.limits <- snap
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
			st.p.handle(st, line, out)
		}
		if err != nil {
			return
		}
	}
}

// ---- Claude Code stream-json ----

// claudeStream speaks Claude Code's stream-json. root is the project folder,
// so file paths in tool calls are shown relative to it.
type claudeStream struct{ root string }

func (claudeStream) begin(st *stream, prompt string) { st.send(userMessage(prompt)) }
func (claudeStream) say(st *stream, text string)     { st.send(userMessage(text)) }
func (claudeStream) interrupt(st *stream) {
	st.send(map[string]any{"type": "control_request", "request_id": "relayx-stop", "request": map[string]any{"subtype": "interrupt"}})
}
func (c claudeStream) handle(st *stream, line []byte, out io.Writer) { st.render(line, out, c.root) }

func userMessage(text string) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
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

func (st *stream) render(line []byte, out io.Writer, root string) {
	// Read the type first: events differ in shape (a "message" is an object
	// in one and a string in another), and an event this code does not know
	// must never be printed as raw JSON.
	var head struct {
		Type     string `json:"type"`
		Subtype  string `json:"subtype"`
		ToolName string `json:"tool_name"`
	}
	if json.Unmarshal(line, &head) != nil || head.Type == "" {
		out.Write(line) // not an event: pass it through
		return
	}
	if head.Type == "system" && head.Subtype == "permission_denied" {
		fmt.Fprintf(out, "  > %s: not allowed, skipped\n", toolName(head.ToolName))
		return
	}
	var ev event
	if json.Unmarshal(line, &ev) != nil {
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
				fmt.Fprintf(out, "  > %s%s\n", toolName(c.Name), toolHint(c.Input, root))
			}
		}
	case "result":
		res := streamResult{isError: ev.IsError || strings.HasPrefix(ev.Subtype, "error"), text: ev.Result}
		if res.isError && strings.TrimSpace(ev.Result) != "" {
			fmt.Fprintln(out, strings.TrimSpace(ev.Result))
		}
		st.finish(res)
	case "rate_limit_event":
		if snap, ok := limitSnapshot(ev); ok {
			st.limit(snap)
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

// toolHint is a short view of a tool call's input: its command, path or
// pattern. Paths inside root are shown relative to it.
func toolHint(input json.RawMessage, root string) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "description"} {
		if v, ok := in[k].(string); ok && v != "" {
			if k == "file_path" || k == "path" {
				v = relTo(root, v)
			}
			v = strings.Join(strings.Fields(v), " ")
			return ": " + clip(v, 100)
		}
	}
	return ""
}

// toolName drops the MCP prefix: mcp__relayx__relayx_brief is relayx_brief.
func toolName(name string) string {
	if strings.HasPrefix(name, "mcp__") {
		if i := strings.LastIndex(name, "__"); i > len("mcp_") {
			return name[i+2:]
		}
	}
	return name
}
