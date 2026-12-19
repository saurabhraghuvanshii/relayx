package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/relayx/internal/state"
)

type reply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

// talk sends the lines to a fresh server and returns one reply per response line.
func talk(t *testing.T, srv *Server, lines ...string) []reply {
	t.Helper()
	var out bytes.Buffer
	if err := srv.Serve(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var replies []reply
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var r reply
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("reply is not JSON: %s", line)
		}
		replies = append(replies, r)
	}
	return replies
}

func newServer(t *testing.T) *Server {
	t.Helper()
	return &Server{Store: state.NewStore(filepath.Join(t.TempDir(), "state.json")), Version: "test"}
}

func call(id int, name, args string) string {
	return `{"jsonrpc":"2.0","id":` + string(rune('0'+id)) + `,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func text(t *testing.T, r reply) (string, bool) {
	t.Helper()
	var res struct {
		Content []struct{ Text string }
		IsError bool
	}
	if err := json.Unmarshal(r.Result, &res); err != nil || len(res.Content) == 0 {
		t.Fatalf("not a tool result: %s", r.Result)
	}
	return res.Content[0].Text, res.IsError
}

func TestInitializeNegotiatesVersionAndSkipsNotifications(t *testing.T) {
	srv := newServer(t)
	replies := talk(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"claude-code"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	)
	if len(replies) != 2 {
		t.Fatalf("want 2 replies (the notification gets none), got %d", len(replies))
	}
	var init struct {
		ProtocolVersion string
		Capabilities    map[string]any
		Instructions    string
	}
	json.Unmarshal(replies[0].Result, &init)
	if init.ProtocolVersion != "2025-06-18" {
		t.Errorf("protocolVersion = %q", init.ProtocolVersion)
	}
	if _, ok := init.Capabilities["tools"]; !ok {
		t.Error("tools capability missing")
	}
	if init.Instructions == "" {
		t.Error("instructions missing")
	}
	if srv.agent() != "claude-code" {
		t.Errorf("agent = %q, want the client's name", srv.agent())
	}
}

func TestUnknownVersionGetsNewestSupported(t *testing.T) {
	if got := negotiate("1999-01-01"); got != protocolVersions[0] {
		t.Errorf("got %q", got)
	}
}

func TestToolsListHasSchemas(t *testing.T) {
	replies := talk(t, newServer(t), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var res struct {
		Tools []struct {
			Name        string
			Description string
			InputSchema map[string]any
		}
	}
	json.Unmarshal(replies[0].Result, &res)
	if len(res.Tools) != len(tools) {
		t.Fatalf("got %d tools, want %d", len(res.Tools), len(tools))
	}
	for _, tool := range res.Tools {
		if tool.Description == "" || tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s is not fully described", tool.Name)
		}
	}
}

func TestToolsWriteStateAndBriefReadsIt(t *testing.T) {
	srv := newServer(t)
	srv.Agent = "claude"
	replies := talk(t, srv,
		call(1, "relayx_set_goal", `{"goal":"add login"}`),
		call(2, "relayx_set_plan", `{"steps":["schema","handler"]}`),
		call(3, "relayx_update_step", `{"id":1,"status":"done"}`),
		call(4, "relayx_checkpoint", `{"summary":"schema migrated","next":"write handler"}`),
		call(5, "relayx_decide", `{"decision":"sessions over JWT","why":"revocation"}`),
		call(6, "relayx_touch", `{"path":"auth/handler.go","note":"entry point"}`),
		call(7, "relayx_fail", `{"what":"bcrypt 14","why":"slow tests"}`),
		call(8, "relayx_note", `{"text":"run tests with make test"}`),
		call(9, "relayx_brief", `{}`),
	)
	if len(replies) != 9 {
		t.Fatalf("got %d replies", len(replies))
	}
	for i, r := range replies[:8] {
		if got, isErr := text(t, r); got != "ok" || isErr {
			t.Errorf("call %d: got %q (error=%v), want a bare ok", i+1, got, isErr)
		}
	}
	brief, _ := text(t, replies[8])
	for _, want := range []string{"add login", "[x] 1. schema", "schema migrated", "sessions over JWT", "auth/handler.go", "bcrypt 14", "make test"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief is missing %q", want)
		}
	}
	st, _ := srv.Store.Load()
	if st.Checkpoint.By != "claude" {
		t.Errorf("checkpoint by %q, want claude", st.Checkpoint.By)
	}
}

func TestHandoffRequestIsRecorded(t *testing.T) {
	srv := newServer(t)
	replies := talk(t, srv, call(1, "relayx_handoff", `{"reason":"told I am near my limit"}`))
	if got, _ := text(t, replies[0]); !strings.Contains(got, "stop working") {
		t.Errorf("reply = %q", got)
	}
	st, _ := srv.Store.Load()
	if st.HandoffRequest == nil || st.HandoffRequest.Reason != "told I am near my limit" {
		t.Errorf("request = %+v", st.HandoffRequest)
	}
}

func TestBadCallsAreErrorsTheModelCanRead(t *testing.T) {
	replies := talk(t, newServer(t),
		call(1, "relayx_checkpoint", `{"summary":"  "}`),
		call(2, "relayx_update_step", `{"id":7,"status":"done"}`),
		call(3, "relayx_set_plan", `{"steps":"not a list"}`),
		call(4, "no_such_tool", `{}`),
		`{"jsonrpc":"2.0","id":5,"method":"resources/list"}`,
		`not json`,
	)
	if len(replies) != 6 {
		t.Fatalf("got %d replies", len(replies))
	}
	for i, want := range []string{"summary is required", "no step 7", "input schema"} {
		got, isErr := text(t, replies[i])
		if !isErr || !strings.Contains(got, want) {
			t.Errorf("call %d: got %q (error=%v), want an error containing %q", i+1, got, isErr, want)
		}
	}
	if replies[3].Error == nil || replies[3].Error.Code != codeInvalidParams {
		t.Errorf("unknown tool: %+v", replies[3].Error)
	}
	if replies[4].Error == nil || replies[4].Error.Code != codeMethodNotFound {
		t.Errorf("unknown method: %+v", replies[4].Error)
	}
	if replies[5].Error == nil || replies[5].Error.Code != codeParse {
		t.Errorf("bad JSON: %+v", replies[5].Error)
	}
}

func TestBatchGetsOneArrayBack(t *testing.T) {
	var out bytes.Buffer
	srv := newServer(t)
	in := `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"ping"}]` + "\n"
	if err := srv.Serve(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var replies []reply
	if err := json.Unmarshal(out.Bytes(), &replies); err != nil || len(replies) != 2 {
		t.Fatalf("want an array of 2 replies, got %s", out.String())
	}
}

func TestMapDescribesTheProject(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".relayx"), 0o755)
	os.MkdirAll(filepath.Join(root, "src"), 0o755)
	os.WriteFile(filepath.Join(root, "README.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("x"), 0o644)
	srv := &Server{Store: state.NewStore(filepath.Join(root, ".relayx", "state.json")), Version: "test"}
	got, isErr := text(t, talk(t, srv, call(1, "relayx_map", `{}`))[0])
	if isErr || !strings.Contains(got, "2 files") || !strings.Contains(got, "./ README.md") || !strings.Contains(got, "src/ 1") {
		t.Errorf("map = %q", got)
	}
}

func TestNoteScopes(t *testing.T) {
	srv := newServer(t)
	srv.Agent = "claude"
	srv.User = state.NewUserStore(filepath.Join(t.TempDir(), "relayx", "memory.json"))
	talk(t, srv,
		call(1, "relayx_note", `{"text":"prefers pnpm","scope":"user"}`),
		call(2, "relayx_note", `{"text":"a todo app in Next.js","scope":"about"}`),
		call(3, "relayx_note", `{"text":"dev server is pnpm dev","scope":"project"}`),
		call(4, "relayx_note", `{"text":"only now","scope":"task"}`),
	)
	st, _ := srv.Store.Load()
	if st.About != "a todo app in Next.js" || len(st.Memory) != 1 || len(st.Notes) != 1 {
		t.Fatalf("state = %+v", st)
	}
	m, err := srv.User.Load()
	if err != nil || len(m.Prefs) != 1 || m.Prefs[0].Text != "prefers pnpm" || m.Prefs[0].By != "claude" {
		t.Fatalf("user memory = %+v, %v", m, err)
	}
	brief, _ := text(t, talk(t, srv, call(5, "relayx_brief", `{}`))[0])
	for _, want := range []string{"## This project", "a todo app", "prefers pnpm", "pnpm dev"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief is missing %q:\n%s", want, brief)
		}
	}
	if _, isErr := text(t, talk(t, srv, call(6, "relayx_note", `{"text":"x","scope":"forever"}`))[0]); !isErr {
		t.Error("an unknown scope should be an error")
	}
	srv.User = nil
	if _, isErr := text(t, talk(t, srv, call(7, "relayx_note", `{"text":"x","scope":"user"}`))[0]); !isErr {
		t.Error("scope user without a global memory should be an error")
	}
}

func TestNoteWithKeepGoesToProjectMemory(t *testing.T) {
	srv := newServer(t)
	srv.Agent = "codex"
	talk(t, srv,
		call(1, "relayx_note", `{"text":"tests need docker","keep":true}`),
		call(2, "relayx_note", `{"text":"Tests need docker","keep":true}`),
		call(3, "relayx_note", `{"text":"only for this task"}`),
	)
	st, _ := srv.Store.Load()
	if len(st.Memory) != 1 || st.Memory[0].By != "codex" || len(st.Notes) != 1 {
		t.Fatalf("memory = %+v, notes = %+v", st.Memory, st.Notes)
	}
}

func TestWriterIsTheRunningAgentWhenTheEnvironmentIsLost(t *testing.T) {
	srv := newServer(t)
	srv.Store.Update(func(st *state.State) error { st.Status, st.Active = state.StatusRunning, "codex"; return nil })
	talk(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"codex-mcp-client"}}}`,
		call(2, "relayx_checkpoint", `{"summary":"done"}`),
	)
	st, _ := srv.Store.Load()
	if st.Checkpoint == nil || st.Checkpoint.By != "codex" {
		t.Fatalf("checkpoint = %+v", st.Checkpoint)
	}
}
