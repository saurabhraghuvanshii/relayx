// Package mcp is a small Model Context Protocol server over standard input and
// output. It exposes the shared task state as tools, so any agent that speaks
// MCP can read and update it.
//
// Only the parts of the protocol that a tools-only server needs are here:
// initialize, ping, tools/list and tools/call, as newline-delimited JSON-RPC 2.0.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/saurabhraghuvanshii/relayx/internal/state"
)

// Protocol revisions this server can speak, newest first.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const instructions = "Shared task memory for coding agents that take over from each other. " +
	"Call relayx_brief before exploring the repository: it says what is done, what was decided and where to continue. " +
	"While you work, keep it current: relayx_checkpoint after each meaningful step, relayx_decide for choices, " +
	"relayx_touch for files that matter, relayx_fail for dead ends. Keep every entry to one or two sentences."

// Server answers MCP requests for one project.
type Server struct {
	Store *state.Store
	// User is the person's global memory. Nil means none: the brief leaves
	// it out and scope user is refused.
	User    *state.UserStore
	Version string
	// Agent names who is writing. When empty, the name the client gives in
	// initialize is used.
	Agent string

	mu sync.Mutex
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Serve reads requests from in and writes responses to out until in is closed.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 64*1024)
	w := bufio.NewWriter(out)
	for {
		line, err := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			if reply := s.handleLine(line); reply != nil {
				w.Write(reply)
				w.WriteByte('\n')
				if ferr := w.Flush(); ferr != nil {
					return ferr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// handleLine returns the bytes to send back, or nil when nothing is owed
// (notifications get no reply).
func (s *Server) handleLine(line []byte) []byte {
	// Older protocol revisions allow a batch: an array of requests.
	if line[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(line, &batch); err != nil || len(batch) == 0 {
			return mustJSON(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{codeParse, "invalid JSON"}})
		}
		var replies []response
		for _, item := range batch {
			if resp := s.handleOne(item); resp != nil {
				replies = append(replies, *resp)
			}
		}
		if len(replies) == 0 {
			return nil
		}
		return mustJSON(replies)
	}
	resp := s.handleOne(line)
	if resp == nil {
		return nil
	}
	return mustJSON(resp)
}

func (s *Server) handleOne(raw []byte) *response {
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		return &response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{codeParse, "invalid JSON"}}
	}
	isNotification := len(req.ID) == 0
	if req.Method == "" {
		if isNotification {
			return nil // a response to something we never asked; ignore
		}
		return &response{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{codeInvalidRequest, "missing method"}}
	}
	result, rerr := s.dispatch(req)
	if isNotification {
		return nil
	}
	if rerr != nil {
		return &response{JSONRPC: "2.0", ID: req.ID, Error: rerr}
	}
	return &response{JSONRPC: "2.0", ID: req.ID, Result: result}
}

func (s *Server) dispatch(req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		json.Unmarshal(req.Params, &p)
		s.mu.Lock()
		if s.Agent == "" {
			s.Agent = s.runningAgent(p.ClientInfo.Name)
		}
		s.mu.Unlock()
		return map[string]any{
			"protocolVersion": negotiate(p.ProtocolVersion),
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "relayx", "version": s.Version},
			"instructions":    instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": toolList()}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{codeInvalidParams, "params must be an object with name and arguments"}
		}
		tool, ok := toolByName(p.Name)
		if !ok {
			return nil, &rpcError{codeInvalidParams, "unknown tool: " + p.Name}
		}
		text, err := tool.run(s, p.Arguments)
		if err != nil {
			// A failed tool call is a normal result the model can read and fix.
			return toolResult(err.Error(), true), nil
		}
		return toolResult(text, false), nil
	default:
		return nil, &rpcError{codeMethodNotFound, "method not found: " + req.Method}
	}
}

// runningAgent names the writer when RELAYX_AGENT did not reach this server:
// some agents (Codex) start MCP servers without passing their environment on.
// During a relayx run the state says which agent is working, which beats the
// client's own name ("codex-mcp-client").
func (s *Server) runningAgent(client string) string {
	if st, err := s.Store.Load(); err == nil && st.Status == state.StatusRunning && st.Active != "" {
		return st.Active
	}
	return client
}

func (s *Server) agent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Agent
}

func negotiate(requested string) string {
	for _, v := range protocolVersions {
		if v == requested {
			return v
		}
	}
	return protocolVersions[0]
}

func toolResult(text string, isError bool) map[string]any {
	res := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if isError {
		res["isError"] = true
	}
	return res
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		// Everything marshalled here is built from plain maps and strings.
		panic(err)
	}
	return data
}
