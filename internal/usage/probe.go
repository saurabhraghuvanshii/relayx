package usage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/proc"
)

// Timeout bounds one probe read, start to exit.
const Timeout = 20 * time.Second

// Kinds of probe a config can name.
const (
	KindClaude = "claude"
	KindCodex  = "codex"
	KindNone   = "none"
)

// DefaultKind picks a probe from the agent's command: "claude" for Claude
// Code, "codex" for Codex, "none" for anything else.
func DefaultKind(command string) string {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(command)), ".exe")
	switch base {
	case "claude":
		return KindClaude
	case "codex":
		return KindCodex
	}
	return KindNone
}

// New returns the probe of the given kind for an agent started with command.
// env is added to the probe's environment, as it is to the agent's.
func New(kind, agent, command string, env []string) Probe {
	switch kind {
	case KindClaude:
		return &Claude{Agent: agent, Command: command, Env: env}
	case KindCodex:
		return &Codex{Agent: agent, Command: command, Env: env}
	}
	return None{Agent: agent}
}

// None is the probe for agents that cannot report usage.
type None struct{ Agent string }

func (n None) Read(context.Context) (Snapshot, error) {
	return Snapshot{Agent: n.Agent, Reason: "this agent has no usage probe", At: time.Now()}, nil
}

// Claude reads Claude Code's usage with a "get_usage" control request. No
// prompt is sent and no model is called.
type Claude struct {
	Agent   string
	Command string
	Env     []string
}

const claudeRequestID = "relayx-usage"

func (c *Claude) Read(ctx context.Context) (Snapshot, error) {
	req := fmt.Sprintf(`{"type":"control_request","request_id":%q,"request":{"subtype":"get_usage","skip_behaviors":true}}`, claudeRequestID)
	// No MCP servers, no saved session: start as little as possible.
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--no-session-persistence", "--strict-mcp-config"}
	out, err := exchange(ctx, c.Command, args, c.Env, []string{req}, false, func(line []byte) bool {
		return bytes.Contains(line, []byte(`"control_response"`)) && bytes.Contains(line, []byte(claudeRequestID))
	})
	snap, perr := ParseClaude(out, claudeRequestID, time.Now())
	snap.Agent = c.Agent
	if perr != nil {
		return snap, firstErr(err, perr)
	}
	return snap, nil
}

// Codex reads Codex's usage through `codex app-server`, a JSON-RPC server on
// stdio.
type Codex struct {
	Agent   string
	Command string
	Env     []string
}

func (c *Codex) Read(ctx context.Context) (Snapshot, error) {
	lines := []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"relayx","title":null,"version":"0.1.0"},"capabilities":null}}`,
		`{"method":"initialized"}`,
		// No params: older app-servers reject any.
		`{"id":2,"method":"account/rateLimits/read"}`,
	}
	// stdin stays open until the reply arrives; closing it ends the server.
	out, err := exchange(ctx, c.Command, []string{"app-server"}, c.Env, lines, true, func(line []byte) bool {
		var r struct {
			ID *int `json:"id"`
		}
		return json.Unmarshal(line, &r) == nil && r.ID != nil && *r.ID == 2
	})
	snap, perr := ParseCodex(out, 2, time.Now())
	snap.Agent = c.Agent
	if perr != nil {
		return snap, firstErr(err, perr)
	}
	return snap, nil
}

// exchange starts command, writes input lines, and reads stdout until a line
// matches done, the process exits, or ctx ends. It returns everything read.
// The process and its helpers are always gone when it returns.
func exchange(ctx context.Context, command string, args, env, input []string, keepOpen bool, done func([]byte) bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	cmd := exec.Command(command, args...)
	// Run outside the project: no project hooks, settings or MCP servers.
	cmd.Dir = os.TempDir()
	cmd.Env = append(os.Environ(), env...)
	proc.Isolate(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("could not start %s: %w", command, err)
	}

	go func() {
		for _, l := range input {
			io.WriteString(stdin, l+"\n")
		}
		if !keepOpen {
			stdin.Close()
		}
	}()

	type result struct {
		out     []byte
		matched bool
	}
	read := make(chan result, 1)
	go func() {
		var buf bytes.Buffer
		r := bufio.NewReaderSize(stdout, 64*1024)
		for {
			line, err := r.ReadBytes('\n')
			buf.Write(line)
			if len(line) > 0 && done(bytes.TrimSpace(line)) {
				read <- result{buf.Bytes(), true}
				return
			}
			if err != nil {
				read <- result{buf.Bytes(), false}
				return
			}
		}
	}()

	var res result
	var runErr error
	select {
	case res = <-read:
		if !res.matched {
			runErr = fmt.Errorf("%s exited without answering", filepath.Base(command))
		}
	case <-ctx.Done():
		runErr = fmt.Errorf("%s did not answer within %s", filepath.Base(command), Timeout)
	}
	stdin.Close()
	proc.Kill(cmd)
	cmd.Wait()
	if res.out == nil {
		// Timed out: the reader ends once Wait closes the pipe.
		select {
		case res = <-read:
		case <-time.After(time.Second):
		}
	}
	return res.out, runErr
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return errors.New("unknown error")
}
