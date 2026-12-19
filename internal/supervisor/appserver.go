package supervisor

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/usage"
)

// appServer drives Codex through `codex app-server`: JSON-RPC over stdio.
// A thread is one conversation; each message relayx sends starts a turn, and
// turn/interrupt ends one early. Codex reports its quota after every reply
// in account/rateLimits/updated.
type appServer struct {
	rpc
	root string

	mu      sync.Mutex
	thread  string
	turn    string   // the running turn, once Codex has named it
	active  bool     // a turn was asked for and has not completed
	stopReq bool     // interrupt as soon as the turn has an id
	queue   []string // messages waiting for the thread to exist
}

func (a *appServer) begin(st *stream, prompt string) {
	a.mu.Lock()
	a.queue = append(a.queue, prompt)
	a.active = true
	a.mu.Unlock()
	a.call(st, "initialize", map[string]any{"clientInfo": map[string]any{"name": "relayx", "version": "1"}})
}

func (a *appServer) say(st *stream, text string) {
	a.mu.Lock()
	a.active = true
	if a.thread == "" {
		a.queue = append(a.queue, text)
		a.mu.Unlock()
		return
	}
	thread := a.thread
	a.mu.Unlock()
	a.startTurn(st, thread, text)
}

func (a *appServer) startTurn(st *stream, thread, text string) {
	a.call(st, "turn/start", map[string]any{"threadId": thread, "input": []any{map[string]any{"type": "text", "text": text}}})
}

func (a *appServer) interrupt(st *stream) {
	a.mu.Lock()
	switch {
	case !a.active:
		a.mu.Unlock()
		st.finish(streamResult{isError: true, text: "no turn was running"})
		return
	case a.turn == "":
		a.stopReq = true // sent when the turn id arrives
		a.mu.Unlock()
		return
	}
	thread, turn := a.thread, a.turn
	a.mu.Unlock()
	a.call(st, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn})
}

type codexItem struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Command string          `json:"command"`
	Tool    string          `json:"tool"`
	Query   string          `json:"query"`
	Args    json.RawMessage `json:"arguments"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (a *appServer) handle(st *stream, line []byte, out io.Writer) {
	var m rpcMessage
	if json.Unmarshal(line, &m) != nil || (m.Method == "" && len(m.ID) == 0) {
		out.Write(line)
		return
	}
	if m.Method == "" {
		a.onReply(st, m, out)
		return
	}
	if len(m.ID) > 0 {
		a.onRequest(st, m)
		return
	}
	var p struct {
		Turn *struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
		Item      *codexItem `json:"item"`
		WillRetry bool       `json:"willRetry"`
		Error     *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "turn/started":
		if p.Turn != nil {
			a.setTurn(st, p.Turn.ID)
		}
	case "turn/completed":
		a.mu.Lock()
		a.active, a.turn, a.stopReq = false, "", false
		a.mu.Unlock()
		res := streamResult{}
		if p.Turn != nil && p.Turn.Status != "completed" {
			res.isError = true
			res.text = p.Turn.Status
			if p.Turn.Error != nil && p.Turn.Error.Message != "" {
				res.text = p.Turn.Error.Message
				fmt.Fprintln(out, strings.TrimSpace(res.text))
			}
		}
		st.finish(res)
	case "item/started":
		if it := p.Item; it != nil {
			switch it.Type {
			case "commandExecution":
				fmt.Fprintf(out, "  > shell: %s\n", clip(shellCommand(it.Command), 100))
			case "mcpToolCall":
				fmt.Fprintf(out, "  > %s%s\n", it.Tool, toolHint(it.Args, a.root))
			case "webSearch":
				fmt.Fprintf(out, "  > search: %s\n", clip(it.Query, 100))
			}
		}
	case "item/completed":
		if it := p.Item; it != nil {
			switch it.Type {
			case "agentMessage":
				if t := strings.TrimSpace(it.Text); t != "" {
					fmt.Fprintln(out, t)
				}
			case "fileChange":
				var paths []string
				for _, c := range it.Changes {
					paths = append(paths, relTo(a.root, c.Path))
				}
				if len(paths) > 0 {
					fmt.Fprintf(out, "  > edit: %s\n", clip(strings.Join(paths, ", "), 100))
				}
			}
		}
	case "account/rateLimits/updated":
		if snap, ok := usage.ParseCodexUpdate(m.Params, time.Now()); ok {
			st.limit(snap)
		}
	case "error":
		if p.Error != nil && !p.WillRetry {
			fmt.Fprintln(out, strings.TrimSpace(p.Error.Message))
		}
	}
}

func (a *appServer) onReply(st *stream, m rpcMessage, out io.Writer) {
	method := a.replyTo(m)
	if method == "" {
		return
	}
	if m.Error != nil {
		msg := fmt.Sprintf("codex refused %s: %s", method, m.Error.Message)
		fmt.Fprintln(out, msg)
		if method != "turn/interrupt" {
			a.mu.Lock()
			a.active = false
			a.mu.Unlock()
			st.finish(streamResult{isError: true, text: msg})
		}
		return
	}
	switch method {
	case "initialize":
		a.notify(st, "initialized", nil)
		a.call(st, "thread/start", map[string]any{"cwd": a.root})
	case "thread/start":
		var r struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		json.Unmarshal(m.Result, &r)
		a.mu.Lock()
		a.thread = r.Thread.ID
		queue := a.queue
		a.queue = nil
		a.mu.Unlock()
		for _, text := range queue {
			a.startTurn(st, r.Thread.ID, text)
		}
	case "turn/start":
		var r struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		json.Unmarshal(m.Result, &r)
		a.setTurn(st, r.Turn.ID)
	}
}

// setTurn records the running turn and sends an interrupt asked for before
// the turn had an id.
func (a *appServer) setTurn(st *stream, id string) {
	a.mu.Lock()
	if id == "" || !a.active {
		a.mu.Unlock()
		return
	}
	a.turn = id
	stop := a.stopReq
	a.stopReq = false
	thread := a.thread
	a.mu.Unlock()
	if stop {
		a.call(st, "turn/interrupt", map[string]any{"threadId": thread, "turnId": id})
	}
}

// onRequest answers Codex's own questions. Nobody is at the keyboard to
// approve anything: the sandbox and approval policy in the agent's config
// decide, so requests that still arrive are declined.
func (a *appServer) onRequest(st *stream, m rpcMessage) {
	switch m.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		a.reply(st, m.ID, map[string]any{"decision": "decline"})
	case "execCommandApproval", "applyPatchApproval":
		a.reply(st, m.ID, map[string]any{"decision": "denied"})
	case "mcpServer/elicitation/request":
		a.reply(st, m.ID, map[string]any{"action": "decline"})
	case "item/tool/requestUserInput":
		a.reply(st, m.ID, map[string]any{"answers": map[string]any{}})
	default:
		a.refuse(st, m.ID, "relayx cannot answer "+m.Method)
	}
}

// relTo shows path relative to root when it lies inside it.
// shellCommand is the command a person would type: Codex reports it wrapped
// as /bin/bash -lc "...", which is noise in the output.
func shellCommand(cmd string) string {
	cmd = strings.Join(strings.Fields(cmd), " ")
	for _, sh := range []string{"/bin/bash -lc ", "bash -lc ", "/bin/zsh -lc ", "zsh -lc ", "/bin/sh -c ", "sh -c "} {
		if rest, ok := strings.CutPrefix(cmd, sh); ok {
			if n := len(rest); n >= 2 && (rest[0] == '"' || rest[0] == '\'') && rest[n-1] == rest[0] {
				rest = rest[1 : n-1]
			}
			return rest
		}
	}
	return cmd
}

func relTo(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}
