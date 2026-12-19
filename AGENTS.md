# Working on relayx

relayx is a Go CLI that passes a coding task from one agent (Claude Code, Codex,
Gemini CLI, Cursor) to the next when the first runs out of quota. The next agent
starts from a short brief instead of reading the project again.

## Rules for agents

1. **Never commit, push, tag or open a pull request.** The person does that.
   Do not run `git commit`, `git push`, `git tag`, `git rebase`, `git reset` or
   `gh pr create`. Reading git (`status`, `diff`, `log`) is fine.
2. **After each change, give a short commit message.** One line, imperative,
   under 60 characters, no trailing period: `Add time budget to supervisor`.
   Put it at the end of your reply in a code block. One message per logical
   change; if you made two unrelated changes, give two messages and say which
   files belong to each.
3. **Plans live in `.plan/`.** It is in `.gitignore`. Read `.plan/PLAN.md`
   before starting, and update it when you finish a roadmap item or learn
   something the next agent needs. Do not put planning notes anywhere else.
4. **Standard library only.** No third-party Go modules without asking first.
   The MCP server is written by hand for this reason.
5. **Run the checks before you say you are done:**
   `gofmt -l . && go vet ./... && go test ./...`
6. **Keep agent-facing text short.** MCP tool descriptions, tool replies and
   the prompts in `internal/supervisor/prompt.go` are paid for in tokens by
   every agent on every run. Saving tokens is the point of this project.

## Layout

| Path | What is there |
|---|---|
| `cmd/relayx/` | The CLI: `init`, `connect`, `run`, `status`, `brief`, `agents`, `usage`, `memory`, `reset`, `mcp` |
| `internal/project/` | Finds the project root and the files under `.relayx/` |
| `internal/config/` | `.relayx/config.json`: the agent chain, how to start each agent, limit patterns |
| `internal/state/` | The shared task state (`state.json`), its lock, and the brief renderer |
| `internal/mcp/` | MCP server over stdio that exposes the state as tools |
| `internal/supervisor/` | Starts agents, detects limits, records handoffs, builds prompts. Two-way agents: `stream.go` (core, Claude stream-json), `appserver.go` (Codex), `acp.go` (Agent Client Protocol) |
| `internal/usage/` | Reads each agent's quota through its own CLI (Claude `get_usage`, `codex app-server`) |
| `internal/proc/` | Process groups: start, interrupt and kill an agent with its helpers |
| `internal/repomap/` | The short repository layout behind the `relayx_map` tool |
| `website/` | Static site for GitHub Pages. Plain HTML, CSS and JS, no build step |
| `.github/workflows/` | `ci.yml` runs the tests, `pages.yml` deploys `website/` |

## The three parts

- **Supervisor** (`internal/supervisor`): sits outside every agent, because an
  agent cannot see its own quota. It reads how an agent ended and decides.
- **Shared state** (`internal/state`, `internal/mcp`): goal, plan, checkpoint,
  decisions, files that matter, dead ends. Agents write it through MCP tools
  while they work, so nothing depends on a last-minute summary.
- **Switch rule** (`internal/supervisor/detect.go` and `classify`): quota over
  `handoff_at` (read by `internal/usage`), a limit message at the end of the
  output, an agent's own `relayx_handoff` call, or a time budget.

## Commands

```bash
make build      # bin/relayx
make test       # gofmt check, vet, tests with the race detector
make install    # go install ./cmd/relayx
make site       # serve website/ on http://localhost:4173
```

## Conventions

- Error messages say what is wrong and what to do about it, in plain words.
- Tests for the supervisor use the test binary itself as a fake agent
  (`RELAYX_TEST_AGENT`); never call a real agent CLI from a test.
- Code must build on Linux, macOS and Windows. Anything Unix-only goes in a
  file with a build tag, as in `proc_unix.go` and `proc_windows.go`.
- If you change a command, a flag or the CLI output, update `README.md` and
  the matching text in `website/index.html` in the same change.
