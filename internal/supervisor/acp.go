package supervisor

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
)

// acp drives an agent over Agent Client Protocol (JSON-RPC over stdio), which
// Gemini CLI and others speak. A session is one conversation; session/prompt
// runs a turn and its reply carries the stop reason; session/cancel ends a
// turn early. relayx hands the agent its MCP server in session/new, so the
// agent needs no MCP setup of its own.
type acp struct {
	rpc
	root string

	mu      sync.Mutex
	session string
	active  bool
	queue   []string
	text    strings.Builder // message chunks not yet printed
}

func (a *acp) begin(st *stream, prompt string) {
	a.mu.Lock()
	a.queue = append(a.queue, prompt)
	a.active = true
	a.mu.Unlock()
	a.call(st, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]any{"name": "relayx", "version": "1"},
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false},
	})
}

func (a *acp) say(st *stream, text string) {
	a.mu.Lock()
	a.active = true
	if a.session == "" {
		a.queue = append(a.queue, text)
		a.mu.Unlock()
		return
	}
	session := a.session
	a.mu.Unlock()
	a.prompt(st, session, text)
}

func (a *acp) prompt(st *stream, session, text string) {
	a.call(st, "session/prompt", map[string]any{"sessionId": session, "prompt": []any{map[string]any{"type": "text", "text": text}}})
}

func (a *acp) interrupt(st *stream) {
	a.mu.Lock()
	active, session := a.active, a.session
	a.mu.Unlock()
	if !active || session == "" {
		st.finish(streamResult{isError: true, text: "no turn was running"})
		return
	}
	a.notify(st, "session/cancel", map[string]any{"sessionId": session})
}

// flush prints the agent's message text gathered so far.
func (a *acp) flush(out io.Writer) {
	a.mu.Lock()
	t := strings.TrimSpace(a.text.String())
	a.text.Reset()
	a.mu.Unlock()
	if t != "" {
		fmt.Fprintln(out, t)
	}
}

func (a *acp) handle(st *stream, line []byte, out io.Writer) {
	var m rpcMessage
	if json.Unmarshal(line, &m) != nil || (m.Method == "" && len(m.ID) == 0) {
		out.Write(line)
		return
	}
	switch {
	case m.Method == "":
		a.onReply(st, m, out)
	case len(m.ID) > 0:
		a.onRequest(st, m)
	case m.Method == "session/update":
		a.onUpdate(m.Params, out)
	}
}

func (a *acp) onUpdate(params json.RawMessage, out io.Writer) {
	var p struct {
		Update struct {
			Kind    string `json:"sessionUpdate"`
			Content *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Title string `json:"title"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	switch u := p.Update; u.Kind {
	case "agent_message_chunk":
		if u.Content != nil && u.Content.Type == "text" {
			a.mu.Lock()
			a.text.WriteString(u.Content.Text)
			a.mu.Unlock()
		}
	case "tool_call":
		a.flush(out)
		if u.Title != "" {
			fmt.Fprintf(out, "  > %s\n", clip(strings.Join(strings.Fields(u.Title), " "), 100))
		}
	}
}

func (a *acp) onReply(st *stream, m rpcMessage, out io.Writer) {
	method := a.replyTo(m)
	if method == "" {
		return
	}
	if m.Error != nil {
		a.flush(out)
		msg := fmt.Sprintf("agent refused %s: %s", method, m.Error.Message)
		fmt.Fprintln(out, msg)
		a.mu.Lock()
		a.active = false
		a.mu.Unlock()
		st.finish(streamResult{isError: true, text: msg})
		return
	}
	switch method {
	case "initialize":
		a.call(st, "session/new", map[string]any{
			"cwd":        a.root,
			"mcpServers": []any{map[string]any{"name": "relayx", "command": selfPath(), "args": []string{"mcp"}, "env": []any{}}},
		})
	case "session/new":
		var r struct {
			SessionID string `json:"sessionId"`
		}
		json.Unmarshal(m.Result, &r)
		a.mu.Lock()
		a.session = r.SessionID
		queue := a.queue
		a.queue = nil
		a.mu.Unlock()
		for _, text := range queue {
			a.prompt(st, r.SessionID, text)
		}
	case "session/prompt":
		a.flush(out)
		var r struct {
			StopReason string `json:"stopReason"`
		}
		json.Unmarshal(m.Result, &r)
		a.mu.Lock()
		a.active = false
		a.mu.Unlock()
		res := streamResult{text: r.StopReason}
		switch r.StopReason {
		case "end_turn", "":
		default: // cancelled, refusal, max_tokens, max_turn_requests
			res.isError = true
			fmt.Fprintf(out, "turn ended: %s\n", r.StopReason)
		}
		st.finish(res)
	}
}

// onRequest answers the agent's own requests. Nobody is at the keyboard, so
// permission follows Gemini's auto_edit mode: reading, searching, editing and
// relayx's own tools are allowed; running commands, deleting and fetching are
// declined once, and the agent carries on without them. relayx offers no file
// system or terminal of its own.
func (a *acp) onRequest(st *stream, m rpcMessage) {
	if m.Method != "session/request_permission" {
		a.refuse(st, m.ID, "relayx cannot answer "+m.Method)
		return
	}
	var p struct {
		ToolCall struct {
			Kind  string `json:"kind"`
			Title string `json:"title"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	json.Unmarshal(m.Params, &p)
	kinds := []string{"reject_once", "reject_always"}
	if allowed(p.ToolCall.Kind, p.ToolCall.Title) {
		kinds = []string{"allow_once", "allow_always"}
	}
	for _, kind := range kinds {
		for _, o := range p.Options {
			if o.Kind == kind {
				a.reply(st, m.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": o.OptionID}})
				return
			}
		}
	}
	a.reply(st, m.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

// allowed says whether a tool call may run without a person's yes.
func allowed(kind, title string) bool {
	switch kind {
	case "read", "edit", "search", "think":
		return true
	}
	return strings.Contains(title, "relayx_")
}
