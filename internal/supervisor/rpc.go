package supervisor

import (
	"encoding/json"
	"sync"
)

// rpc is the JSON-RPC 2.0 bookkeeping shared by the app-server and ACP
// protocols: request ids, and what each pending request was for.
type rpc struct {
	mu      sync.Mutex
	nextID  int
	pending map[int]string
}

// call sends a request and remembers its method, so the reply can be matched.
func (r *rpc) call(st *stream, method string, params any) {
	r.mu.Lock()
	r.nextID++
	id := r.nextID
	if r.pending == nil {
		r.pending = map[int]string{}
	}
	r.pending[id] = method
	r.mu.Unlock()
	st.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
}

func (r *rpc) notify(st *stream, method string, params any) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	st.send(msg)
}

// reply answers a request the agent sent to relayx.
func (r *rpc) reply(st *stream, id json.RawMessage, result any) {
	st.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (r *rpc) refuse(st *stream, id json.RawMessage, message string) {
	st.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": message}})
}

// rpcMessage is any JSON-RPC message: a request has an id and a method, a
// reply an id and a result or error, a notification only a method.
type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// replyTo returns the method a reply answers, or "" when it is not one of
// ours.
func (r *rpc) replyTo(m rpcMessage) string {
	var id int
	if m.Method != "" || json.Unmarshal(m.ID, &id) != nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	method := r.pending[id]
	delete(r.pending, id)
	return method
}
