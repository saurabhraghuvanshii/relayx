# baton

Pass a coding task from one agent to the next when the first runs out of quota,
without the next one reading your project again.

baton runs the coding agents you already use (Claude Code, Codex, Gemini CLI,
Cursor) one after another on the same task. When one hits its usage limit, the
next starts from a short brief: what is done, what was decided, which files
matter and where to continue.

It runs on your machine and uses your own subscriptions. baton only starts the
official CLIs you are already signed into. It never reads or stores a login.

## How it works

Three parts, one binary:

- **Supervisor.** `baton run` starts an agent and watches how it ends. An agent
  cannot see its own quota, so this decision sits outside it.
- **Shared task state.** Agents record the plan, checkpoints, decisions, files
  that matter and dead ends through MCP tools while they work. Nothing depends
  on a last-minute summary from an agent that has already run out.
- **Switch rule.** The agent's quota reaching a threshold (90% by default),
  a limit message at the end of its output, the agent asking to be relieved,
  or a time budget passes the task to the next agent in the chain.
- **Usage.** For Claude Code and Codex, baton reads how much of each usage
  window is used through the CLI's own interface, without sending a prompt.
  An agent already at its limit is skipped, a running one is stopped before
  it fails, and when every agent is out baton says when each one resets.

```
$ baton run "add a /health endpoint with a test"
baton | starting claude on a new task
...
baton | claude reached 91% of its session limit (resets 17:00), asking it to stop
baton | claude reached 91% of its session limit (resets 17:00). Passing the task to codex
baton | starting codex with a brief of about 347 tokens
...
baton | codex finished the task
```

## Install

Requires Go 1.22 or newer.

```bash
git clone https://github.com/saurabhraghuvanshii/baton
```

```bash
cd baton && make install
```

Or without cloning:

```bash
go install github.com/saurabhraghuvanshii/baton/cmd/baton@latest
```

Either way `baton` lands in `$(go env GOPATH)/bin`. Make sure that folder is
on your `PATH`.

## Use

In your project:

```bash
baton init
```

```bash
baton agents
```

```bash
baton connect gemini cursor
```

`baton run` hands Claude Code and Codex the baton tools itself, on their
command line, so they need no setup. Gemini CLI and Cursor read MCP servers
only from files, which `baton connect` writes.

```bash
baton run "your task"
```

| Command | What it does |
|---|---|
| `baton init [--chain claude,codex]` | Creates `.baton/` with a config you can edit |
| `baton connect [agent...]` | Registers the baton MCP server with an agent, for Gemini CLI, Cursor, or working by hand |
| `baton run "task"` | Works on a task, switching agents on a limit |
| `baton run` | Continues the current task |
| `baton run --dry-run "task"` | Shows the command and prompt without starting anything |
| `baton run -i "task"` | Works on a task as a conversation: you reply between turns, and at a limit the next agent picks it up |
| `baton status` | Shows the goal, progress, handoffs and brief size |
| `baton brief` | Prints what the next agent would be given |
| `baton agents` | Shows the chain, which agents are installed, and their usage |
| `baton usage` (or `baton --usage`) | Shows each agent's quota as bars, with reset times. Costs no quota |
| `baton usage --watch [--every 60]` | Keeps the usage screen open and refreshes it |
| `baton usage --json` | The same readings as JSON, for scripts and editors |
| `baton memory` | Lists the facts baton keeps across tasks |
| `baton memory add "fact"` | Adds a fact every future agent sees in its brief |
| `baton memory forget <n>` | Drops fact number `n` |
| `baton reset --yes` | Forgets the current task. Project memory and usage readings stay |
| `baton mcp` | Runs the MCP server. Agents start this themselves |

`baton run` exits with 0 when the task is finished, 2 when every agent in the
chain is out of quota, 130 when you interrupt it, and 1 on any other error.

### Checking usage

```
$ baton --usage
baton usage  Dec 19 16:07

  claude   max plan · hands off at 90%
    session        ██████████████████████░░  93%   resets 17:31 (in 1h 24m)
    weekly         ███████████████░░░░░░┊░░  61%   resets Dec 24 18:07 (in 5d 2h)
  codex    plus plan · hands off at 90%
    session        ███████████████████░░┊░░  78%   resets 19:27 (in 3h 20m)
    weekly         █████░░░░░░░░░░░░░░░░┊░░  22%   resets Dec 26 08:07 (in 6d 16h)
  gemini   usage not reported by this agent
```

The `┊` mark is where baton hands the task on. Bars are green, then yellow
from 75%, then red at the handoff point. Set `NO_COLOR=1` to turn colour off.

### Talking to the agent

```bash
baton run -i "add a login page"
```

After each turn baton waits for you:

```
baton | claude is waiting for you. Type a message; /switch passes the work to the next agent, /done ends.
you > use the existing session table, not a new one
```

Your messages go to the agent and into the task state, so if the agent runs
out of quota mid-conversation, the next one gets them in its brief and carries
on. `/switch` hands over yourself (after a checkpoint), `/done` or Ctrl+D ends
the run. This needs agents with a `protocol` (Claude Code and Codex have one by
default); an agent without one works on the task without your messages.

### Remembering across tasks

Facts that outlive one task, such as "the tests need Docker running", go into
the project memory. Add them with `baton memory add`, or an agent saves one with
`baton_note` and `keep: true`. Every brief lists them, and neither a new task
nor `baton reset` clears them.

### Using it by hand

You do not need `baton run`. If you prefer to work in each agent's own
interactive window, run `baton connect` once and the agents will keep the task
state up to date through the MCP tools. When you switch agents yourself, tell
the new one: "call baton_brief and continue".

## The tools agents get

| Tool | Purpose |
|---|---|
| `baton_brief` | Read the task brief. Called first, before exploring the repository |
| `baton_checkpoint` | Record where the work stands and what comes next |
| `baton_set_goal` | Set the task goal |
| `baton_set_plan` | Replace the plan with an ordered list of steps |
| `baton_update_step` | Mark a step todo, doing, done or dropped |
| `baton_decide` | Record a decision so the next agent does not reopen it |
| `baton_touch` | Note a file that matters and why |
| `baton_fail` | Record an approach that did not work |
| `baton_note` | Save a project fact the next agent would have to rediscover; `keep: true` keeps it for future tasks |
| `baton_handoff` | Ask to be replaced by the next agent |
| `baton_map` | Get the repository layout in a few lines instead of listing the tree |

## Configuration

`baton init` writes `.baton/config.json`. The parts you are most likely to change:

```json
{
  "chain": ["claude", "codex", "gemini"],
  "agents": {
    "claude": {
      "command": "claude",
      "args": ["-p", "{{prompt}}", "--permission-mode", "acceptEdits", "--allowedTools", "mcp__baton",
               "--mcp-config", "{\"mcpServers\":{\"baton\":{\"command\":\"{{baton}}\",\"args\":[\"mcp\"]}}}"],
      "protocol": "stream-json",
      "max_minutes": 0
    }
  },
  "order": "chain",
  "wait_minutes": 0,
  "on_error": "stop"
}
```

- `chain` is the order agents take over.
- `args` is how the agent is started without a person at the keyboard.
  `{{prompt}}` is replaced by the prompt and `{{prompt_file}}` by the path of a
  file that holds it, and `{{baton}}` by the full path of baton itself (so
  agents can start the baton MCP server even when baton is not on `PATH`).
  Set `"prompt_via": "stdin"` to pipe the prompt instead.
- `protocol` talks to the agent over a two-way channel instead of handing it
  one prompt: `stream-json` for Claude Code, `app-server` for Codex (both on by
  default), `acp` (Agent Client Protocol) for Gemini CLI and other agents that
  speak it. baton shows the agent's replies and tool calls, sees its usage
  after every reply, and stops it softly: it interrupts the turn, asks for a
  checkpoint, and waits up to 90 seconds for it before ending. It also makes
  `baton run -i` possible. Without a protocol, the prompt goes in `args`.
  For Codex, `app-server` takes its sandbox and approval settings from the
  `-c` flags in `args`; to use `codex exec` instead, drop `protocol` and use
  `"args": ["exec", "--sandbox", "workspace-write", "{{prompt}}", ...]`.
  For Gemini CLI over ACP use `"args": ["--acp"]` and `"protocol": "acp"`:
  baton then hands it the baton tools itself, and allows reads, edits and
  searches but declines shell commands it is asked to approve. ACP is
  checked against the protocol, not yet against a real Gemini CLI.
- `order` is `chain` (always start with the first agent) or `headroom` (start
  with the agent that has the most quota left; agents that report nothing
  come after, in chain order). When the last agent in the chain stops, baton
  goes back to an earlier one whose usage is under its `handoff_at` again
  (at most three times a run).
- `wait_minutes` lets a run wait for the first limit to reset when every agent
  is out, then carry on. baton prints when it will resume; Ctrl+C stops the
  wait and keeps the task. 0, the default, ends the run instead.
- `max_minutes` stops an agent after that much time and hands the task on.
- `strong_limit_patterns` and `weak_limit_patterns` are the regular expressions
  that recognise a limit. A strong pattern counts whatever the exit code; a
  weak one (such as `rate limit`) only when the agent also exited with an error.
- `on_error` is `stop` or `handoff`: what to do when an agent fails for a
  reason that is not a limit.
- `usage` (per agent, optional) controls the quota checks:

  ```json
  "usage": { "probe": "claude", "handoff_at": 90, "skip_at": 98, "poll_seconds": 120 }
  ```

  | Field | Default | Meaning |
  |---|---|---|
  | `probe` | from the command | `claude`, `codex` or `none` |
  | `handoff_at` | 90 | Stop a running agent when its fullest window reaches this percentage. 0 turns it off |
  | `skip_at` | 98 | Do not start an agent at or above this percentage |
  | `poll_seconds` | 120 | How often usage is read during a run. At least 60 |

  A usage read that fails never stops a run: baton falls back to reading the
  agent's output for a limit message.

The default `args` give agents permission to edit files in the project. Read
them before your first run and tighten or loosen them to suit you.

## Files

| Path | Commit it? | What it is |
|---|---|---|
| `.baton/config.json` | Yes | The chain and how to start each agent |
| `.baton/state.json` | No | The task state. Ignored by `.baton/.gitignore` |
| `.baton/sessions/` | No | Each agent's prompt and full output, per run |
| `.baton/limits/` | No | The end of an agent's output whenever it stopped on a limit message or an unknown error. If baton missed a limit, the wording is here: add it to `strong_limit_patterns` |

## What it does not do yet

- **Read quota for Gemini CLI and Cursor.** Only Claude Code and Codex report
  usage. For the others the switch happens when the limit is hit.
- **Stop Cursor softly.** Agents without a `protocol` are interrupted, and the
  next agent continues from their last checkpoint, which the baton tools ask
  them to write as they go.
- **Sync memory with an outside service.** The project memory lives in
  `.baton/state.json`.
- **Guarantee the patterns.** Limit detection reads the agent's own error text.
  If an agent changes its wording, add a pattern to the config.
- **Cursor.** A `cursor` agent is defined but is the least tested of the four.

## Development

```bash
make test
```

See `AGENTS.md` for the layout and the rules agents follow in this repository.
The website in `website/` is plain HTML, CSS and JavaScript; `make site` serves
it locally and `.github/workflows/pages.yml` deploys it to GitHub Pages.

## License

MIT. See `LICENSE`.
