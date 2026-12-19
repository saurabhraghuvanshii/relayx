package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/state"
	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// fakeRPC reads JSON-RPC messages from stdin and writes them to stdout.
type fakeRPC struct{ in *bufio.Scanner }

type fakeMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func newFakeRPC() *fakeRPC {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	return &fakeRPC{in: sc}
}

func (f *fakeRPC) next() (fakeMsg, bool) {
	for f.in.Scan() {
		var m fakeMsg
		if json.Unmarshal(f.in.Bytes(), &m) == nil {
			return m, true
		}
	}
	return fakeMsg{}, false
}

func (f *fakeRPC) emit(format string, args ...any) { fmt.Printf(format+"\n", args...) }

func (f *fakeRPC) reply(id json.RawMessage, result string) {
	f.emit(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
}

// text is the first text input of a turn/start or session/prompt.
func inputText(params json.RawMessage) string {
	var p struct {
		Input  []struct{ Text string } `json:"input"`
		Prompt []struct{ Text string } `json:"prompt"`
	}
	json.Unmarshal(params, &p)
	for _, in := range append(p.Input, p.Prompt...) {
		return in.Text
	}
	return ""
}

func writeCheckpoint(store *state.Store, summary string) {
	store.Update(func(s *state.State) error {
		s.Checkpoint = &state.Checkpoint{Summary: summary, By: os.Getenv("RELAYX_AGENT")}
		return nil
	})
}

// fakeAppServer speaks enough of `codex app-server` for the supervisor.
func fakeAppServer(part string, store *state.Store) int {
	f := newFakeRPC()
	turns := 0
	for {
		m, ok := f.next()
		if !ok {
			return 0
		}
		switch m.Method {
		case "initialize":
			f.reply(m.ID, `{"userAgent":"fake"}`)
		case "thread/start":
			if part == "app-refuse" {
				f.emit(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32600,"message":"not signed in"}}`, m.ID)
				continue
			}
			f.reply(m.ID, `{"thread":{"id":"th1"}}`)
		case "turn/start":
			turns++
			id := fmt.Sprintf("tu%d", turns)
			f.reply(m.ID, fmt.Sprintf(`{"turn":{"id":%q,"status":"inProgress"}}`, id))
			text := inputText(m.Params)
			done := func(msg string) {
				f.emit(`{"method":"item/completed","params":{"item":{"type":"agentMessage","text":%q}}}`, msg)
				f.emit(`{"method":"turn/completed","params":{"turn":{"id":%q,"status":"completed"}}}`, id)
			}
			switch {
			case strings.HasPrefix(text, "Stop now"):
				writeCheckpoint(store, "stopped cleanly over app-server")
				done("Checkpoint written.")
			case turns > 1:
				done("You said: " + text)
			case part == "app-soft":
				f.emit(`{"method":"item/started","params":{"item":{"type":"commandExecution","command":"sleep 100"}}}`)
				f.emit(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":96,"windowDurationMins":300,"resetsAt":1798110000}}}}`)
			default:
				f.emit(`{"method":"item/started","params":{"item":{"type":"commandExecution","command":"go test ./..."}}}`)
				f.emit(`{"method":"item/started","params":{"item":{"type":"mcpToolCall","tool":"relayx_checkpoint","arguments":{}}}}`)
				f.emit(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":20,"windowDurationMins":300,"resetsAt":1798110000}}}}`)
				done("Done here.")
			}
		case "turn/interrupt":
			f.reply(m.ID, `{}`)
			var p struct{ TurnID string }
			json.Unmarshal(m.Params, &p)
			f.emit(`{"method":"turn/completed","params":{"turn":{"id":%q,"status":"interrupted"}}}`, p.TurnID)
		}
	}
}

// fakeACP speaks enough Agent Client Protocol for the supervisor.
func fakeACP(part string, store *state.Store) int {
	f := newFakeRPC()
	var pending json.RawMessage // a session/prompt not answered yet
	for {
		m, ok := f.next()
		if !ok {
			return 0
		}
		switch m.Method {
		case "initialize":
			f.reply(m.ID, `{"protocolVersion":1}`)
		case "session/new":
			if !strings.Contains(string(m.Params), `"name":"relayx"`) {
				f.emit(`{"jsonrpc":"2.0","id":%s,"error":{"code":1,"message":"no relayx MCP server given"}}`, m.ID)
				continue
			}
			f.reply(m.ID, `{"sessionId":"s1"}`)
		case "session/prompt":
			text := inputText(m.Params)
			if strings.HasPrefix(text, "Stop now") {
				writeCheckpoint(store, "stopped cleanly over ACP")
				f.reply(m.ID, `{"stopReason":"end_turn"}`)
				continue
			}
			f.emit(`{"method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Hel"}}}}`)
			f.emit(`{"method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"lo."}}}}`)
			f.emit(`{"method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"Run make test","kind":"execute"}}}`)
			f.emit(`{"jsonrpc":"2.0","id":100,"method":"session/request_permission","params":{"sessionId":"s1","toolCall":{"toolCallId":"t1","kind":"execute","title":"Run make test"},"options":[{"optionId":"yes","name":"Allow","kind":"allow_once"},{"optionId":"no","name":"Reject","kind":"reject_once"}]}}`)
			answer, _ := f.next()
			f.emit(`{"method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Permission: %s"}}}}`, strings.ReplaceAll(string(answer.Result), `"`, `'`))
			if part == "acp-slow" {
				pending = m.ID // answered on session/cancel
				continue
			}
			f.reply(m.ID, `{"stopReason":"end_turn"}`)
		case "session/cancel":
			if pending != nil {
				f.reply(pending, `{"stopReason":"cancelled"}`)
				pending = nil
			}
		}
	}
}

func (f *fixture) protocol(agent, name string) {
	a := f.sup.Cfg.Agents[agent]
	a.Protocol = name
	f.sup.Cfg.Agents[agent] = a
}

func TestAppServerAgentRunsAndReportsUsage(t *testing.T) {
	f := setup(t, "app-ok")
	f.protocol("a1", "app-server")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Status != state.StatusDone {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	out := f.out.String()
	for _, want := range []string{"  > shell: go test ./...", "  > relayx_checkpoint", "Done here."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, `"method"`) {
		t.Errorf("raw JSON reached the terminal\n%s", out)
	}
}

func TestAppServerSoftStopAsksForACheckpoint(t *testing.T) {
	f := setup(t, "app-soft", "ok")
	f.protocol("a1", "app-server")
	f.sup.second = 10 * time.Millisecond
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" || res.Handoffs != 1 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	st := f.state()
	if st.Checkpoint == nil || st.Checkpoint.Summary != "stopped cleanly over app-server" {
		t.Errorf("checkpoint = %+v\n%s", st.Checkpoint, f.out)
	}
	if !strings.Contains(st.Handoffs[0].Reason, "96% of its session limit") {
		t.Errorf("reason = %q", st.Handoffs[0].Reason)
	}
}

func TestAppServerRefusalFailsTheRun(t *testing.T) {
	f := setup(t, "app-refuse")
	f.protocol("a1", "app-server")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err == nil || res.Status != state.StatusFailed || !strings.Contains(f.out.String(), "not signed in") {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestACPAgentRunsWithRelayxToolsAndDeclinesCommands(t *testing.T) {
	f := setup(t, "acp-ok")
	f.protocol("a1", "acp")
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Status != state.StatusDone {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	out := f.out.String()
	for _, want := range []string{"Hello.", "  > Run make test", "'optionId':'no'"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
}

func TestACPSoftStopOnTimeBudget(t *testing.T) {
	f := setup(t, "acp-slow", "ok")
	f.protocol("a1", "acp")
	a := f.sup.Cfg.Agents["a1"]
	a.MaxMinutes = 1
	f.sup.Cfg.Agents["a1"] = a
	f.sup.minute = 300 * time.Millisecond
	f.sup.second = 10 * time.Millisecond
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Agent != "a2" {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if c := f.state().Checkpoint; c == nil || c.Summary != "stopped cleanly over ACP" {
		t.Errorf("checkpoint = %+v\n%s", c, f.out)
	}
}

func TestInteractiveRunPassesMessagesToTheAgent(t *testing.T) {
	f := setup(t, "app-ok")
	f.protocol("a1", "app-server")
	f.sup.In = strings.NewReader("\nplease add tests\n/done\n")
	res, err := f.sup.Run(context.Background(), Options{Task: "t", Interactive: true})
	if err != nil || res.Status != state.StatusDone {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	out := f.out.String()
	for _, want := range []string{"is waiting for you", "you > ", "You said: please add tests"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
	st := f.state()
	if len(st.Messages) != 1 || st.Messages[0].Text != "please add tests" {
		t.Errorf("messages = %+v", st.Messages)
	}
	if b := state.Brief(st, nil, state.DefaultBrief); !strings.Contains(b, "- please add tests") {
		t.Errorf("the brief should carry the person's message:\n%s", b)
	}
}

func TestInteractiveSwitchHandsTheConversationOn(t *testing.T) {
	f := setup(t, "app-ok", "ok")
	f.protocol("a1", "app-server")
	f.sup.second = 10 * time.Millisecond
	f.sup.In = strings.NewReader("/switch\n")
	res, err := f.sup.Run(context.Background(), Options{Task: "t", Interactive: true})
	if err != nil || res.Agent != "a2" || res.Handoffs != 1 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	st := f.state()
	if st.Handoffs[0].Reason != "was switched out by the person" {
		t.Errorf("reason = %q", st.Handoffs[0].Reason)
	}
	if st.Checkpoint == nil || st.Checkpoint.Summary != "stopped cleanly over app-server" {
		t.Errorf("checkpoint = %+v\n%s", st.Checkpoint, f.out)
	}
}

func TestInteractiveEndOfInputEndsTheRun(t *testing.T) {
	f := setup(t, "app-ok")
	f.protocol("a1", "app-server")
	f.sup.In = strings.NewReader("")
	res, err := f.sup.Run(context.Background(), Options{Task: "t", Interactive: true})
	if err != nil || res.Status != state.StatusDone {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestLimitOutputIsKeptForNewPatterns(t *testing.T) {
	f := setup(t, "limit", "ok")
	if _, err := f.sup.Run(context.Background(), Options{Task: "t"}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	files, _ := filepath.Glob(filepath.Join(f.paths.Dir, "limits", "*-a1.txt"))
	if len(files) != 1 {
		t.Fatalf("want one saved limit, got %v\n%s", files, f.out)
	}
	data, _ := os.ReadFile(files[0])
	if !strings.Contains(string(data), "hit your usage limit") || !strings.Contains(string(data), "reason: hit a usage or rate limit") {
		t.Errorf("saved:\n%s", data)
	}
}

func TestChainWrapsToAnAgentWhoseLimitReset(t *testing.T) {
	f := setup(t, "limit-once", "limit")
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{40, 10}}}
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err != nil || res.Status != state.StatusDone || res.Agent != "a1" || res.Handoffs != 2 {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
	if !strings.Contains(f.out.String(), "back to a1") {
		t.Errorf("want the wrap reported\n%s", f.out)
	}
}

func TestChainDoesNotWrapForever(t *testing.T) {
	f := setup(t, "limit", "limit")
	f.sup.Probes = map[string]usage.Probe{"a1": &fakeProbe{reads: []float64{10}}}
	res, err := f.sup.Run(context.Background(), Options{Task: "t"})
	if err == nil || res.Status != state.StatusExhausted || strings.Count(f.out.String(), "back to a1") != maxWraps {
		t.Fatalf("outcome = %+v, err = %v\n%s", res, err, f.out)
	}
}

func TestChainDoesNotWrapWithoutAReading(t *testing.T) {
	f := setup(t, "limit", "limit")
	res, _ := f.sup.Run(context.Background(), Options{Task: "t"})
	if res.Status != state.StatusExhausted || strings.Contains(f.out.String(), "back to") {
		t.Fatalf("outcome = %+v\n%s", res, f.out)
	}
}

func TestClaudeEventsRenderShortAndNeverAsJSON(t *testing.T) {
	root := filepath.Join(t.TempDir(), "blog")
	st := newStream(nopCloser{}, claudeStream{root: root})
	var out bytes.Buffer
	for _, line := range []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Write","input":{"file_path":"` + filepath.ToSlash(filepath.Join(root, "posts", "a.html")) + `"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__relayx__relayx_checkpoint","input":{"summary":"x"}}]}}`,
		`{"type":"system","subtype":"permission_denied","tool_name":"Bash","message":"blocked by a safety check"}`,
		`{"type":"system","subtype":"something_new","message":"a string, not an object"}`,
	} {
		st.p.handle(st, []byte(line+"\n"), &out)
	}
	want := "  > Write: posts/a.html\n  > relayx_checkpoint\n  > Bash: not allowed, skipped\n"
	if out.String() != want {
		t.Errorf("rendered:\n%q\nwant:\n%q", out.String(), want)
	}
}

type nopCloser struct{}

func (nopCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopCloser) Close() error                { return nil }

func TestShellCommandDropsTheWrapper(t *testing.T) {
	for in, want := range map[string]string{
		`/bin/bash -lc "ls posts"`:  "ls posts",
		`bash -lc 'grep -c x a.go'`: "grep -c x a.go",
		`go test ./...`:             "go test ./...",
	} {
		if got := shellCommand(in); got != want {
			t.Errorf("shellCommand(%q) = %q, want %q", in, got, want)
		}
	}
}
