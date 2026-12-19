# relayx

Pass a coding task from one agent to the next when the first runs out of quota,
without the next one reading your project again.

relayx runs the coding agents you already use (Claude Code, Codex, Gemini CLI,
Cursor) one after another on the same task. When one hits its usage limit, the
next starts from a short brief: what is done, what was decided, which files
matter and where to continue.

It runs on your machine and uses your own subscriptions. relayx only starts the
official CLIs you are already signed into. It never reads or stores a login.

## Demo

[![The 3-minute demo: Claude starts a blog, runs out of time, and Codex finishes it from the brief](website/demo-poster.jpg)](https://saurabhraghuvanshii.github.io/relayx/#demo)

Three minutes, no prior knowledge needed: installing relayx, setting your
preferences, and a real run on Claude and Codex subscriptions. Claude starts
building a small blog, relayx stops it and hands the task to Codex with a short
brief, and Codex finishes it. For the demo, Claude gets a 1-minute time budget
to stand in for its quota limit.
[Watch it on the website](https://saurabhraghuvanshii.github.io/relayx/#demo)
or [download the MP4](website/demo.mp4).

## How it works

Three parts, one binary:

- **Supervisor.** `relayx run` starts an agent and watches how it ends. An agent
  cannot see its own quota, so this decision sits outside it.
- **Shared task state.** Agents record the plan, checkpoints, decisions, files
  that matter and dead ends through MCP tools while they work. Nothing depends
  on a last-minute summary from an agent that has already run out.
- **Switch rule.** The agent's quota reaching a threshold (90% by default),
  a limit message at the end of its output, the agent asking to be relieved,
  or a time budget passes the task to the next agent in the chain.
- **Usage.** For Claude Code and Codex, relayx reads how much of each usage
  window is used through the CLI's own interface, without sending a prompt.
  An agent already at its limit is skipped, a running one is stopped before
  it fails, and when every agent is out relayx says when each one resets.

```
$ relayx run "add a /health endpoint with a test"
relayx | starting claude on a new task
...
relayx | claude reached 91% of its session limit (resets 17:00), asking it to stop
relayx | claude reached 91% of its session limit (resets 17:00). Passing the task to codex
relayx | starting codex with a brief of about 347 tokens
...
relayx | codex finished the task
```

## Install

On Linux or macOS (Intel or ARM), one command:

```bash
curl -fsSL https://saurabhraghuvanshii.github.io/relayx/install.sh | sh
```

It downloads the latest release for your machine, checks it against
`checksums.txt`, and puts `relayx` in `/usr/local/bin` (or `~/.local/bin` when
that is not writable; set `RELAYX_INSTALL_DIR` to choose). To do the same by
hand:

```bash
curl -fsSL "https://github.com/saurabhraghuvanshii/relayx/releases/latest/download/relayx_$(uname -s | tr A-Z a-z)_$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/').tar.gz" | tar -xz relayx
```

```bash
sudo mv relayx /usr/local/bin/
```

On Windows, download `relayx_windows_amd64.zip` from the
[releases page](https://github.com/saurabhraghuvanshii/relayx/releases) and put
`relayx.exe` in a folder on your `PATH`. `checksums.txt` there lists the
SHA-256 of every file.

Or build from source with Go 1.22 or newer:

```bash
go install github.com/saurabhraghuvanshii/relayx/cmd/relayx@latest
```

Or clone it and run `make install`. Either way `relayx` lands in
`$(go env GOPATH)/bin`. Make sure that folder is on your `PATH`.

## Use

In your project:

```bash
relayx init
```

```bash
relayx agents
```

```bash
relayx connect gemini cursor
```

`relayx run` hands Claude Code and Codex the relayx tools itself, on their
command line, so they need no setup. Gemini CLI and Cursor read MCP servers
only from files, which `relayx connect` writes.

```bash
relayx run "your task"
```

| Command | What it does |
|---|---|
| `relayx init [--chain claude,codex]` | Creates `.relayx/` with a config you can edit |
| `relayx connect [agent...]` | Registers the relayx MCP server with an agent, for Gemini CLI, Cursor, or working by hand |
| `relayx run "task"` | Works on a task, switching agents on a limit |
| `relayx run` | Continues the current task |
| `relayx run --dry-run "task"` | Shows the command and prompt without starting anything |
| `relayx run -i "task"` | Works on a task as a conversation: you reply between turns, and at a limit the next agent picks it up |
| `relayx status` | Shows the goal, progress, handoffs and brief size |
| `relayx brief` | Prints what the next agent would be given |
| `relayx agents` | Shows the chain, which agents are installed, and their usage |
| `relayx usage` (or `relayx --usage`) | Shows each agent's quota as bars, with reset times. Costs no quota |
| `relayx usage --watch [--every 60]` | Keeps the usage screen open and refreshes it |
| `relayx usage --json` | The same readings as JSON, for scripts and editors |
| `relayx memory` | Shows the project summary, the project facts and your preferences |
| `relayx memory about "text"` | Says what this project is. Every agent on it reads this first |
| `relayx memory add "fact"` | Adds a fact about this project |
| `relayx memory add --global "preference"` | Adds a preference of yours that holds in every project |
| `relayx memory forget [--global] <n>` | Drops fact or preference number `n` |
| `relayx reset --yes` | Forgets the current task. The project summary, project memory and usage readings stay |
| `relayx mcp` | Runs the MCP server. Agents start this themselves |

`relayx run` exits with 0 when the task is finished, 2 when every agent in the
chain is out of quota, 130 when you interrupt it, and 1 on any other error.

### Checking usage

```
$ relayx --usage
relayx usage  Dec 19 16:07

  claude   max plan · hands off at 90%
    session        ██████████████████████░░  93%   resets 17:31 (in 1h 24m)
    weekly         ███████████████░░░░░░┊░░  61%   resets Dec 24 18:07 (in 5d 2h)
  codex    plus plan · hands off at 90%
    session        ███████████████████░░┊░░  78%   resets 19:27 (in 3h 20m)
    weekly         █████░░░░░░░░░░░░░░░░┊░░  22%   resets Dec 26 08:07 (in 6d 16h)
  gemini   usage not reported by this agent
```

The `┊` mark is where relayx hands the task on. Bars are green, then yellow
from 75%, then red at the handoff point. Set `NO_COLOR=1` to turn colour off.

### Talking to the agent

```bash
relayx run -i "add a login page"
```

After each turn relayx waits for you:

```
relayx | claude is waiting for you. Type a message; /switch passes the work to the next agent, /done ends.
you > use the existing session table, not a new one
```

Your messages go to the agent and into the task state, so if the agent runs
out of quota mid-conversation, the next one gets them in its brief and carries
on. `/switch` hands over yourself (after a checkpoint), `/done` or Ctrl+D ends
the run. This needs agents with a `protocol` (Claude Code and Codex have one by
default); an agent without one works on the task without your messages.

### Remembering across tasks and projects

relayx keeps two memories, and the first agent on every new task gets both:

- **Project memory** belongs to one project and lives in its
  `.relayx/state.json`. It holds a short summary of what the project is and
  facts such as "the tests need Docker running". An agent working on one
  project never sees another project's memory. Set the summary with
  `relayx memory about`, add facts with `relayx memory add`. Agents use
  `relayx_note` with scope `about` or `project`.
- **Your preferences** hold in every project: the languages, packages, tools
  and style you choose, such as "prefers pnpm over npm". Agents save one with
  `relayx_note` scope `user` when you state or show a lasting preference, and
  you add one with `relayx memory add --global`. They live on your machine in
  `~/.config/relayx/memory.json` (`~/Library/Application Support/relayx` on
  macOS, `%AppData%\relayx` on Windows; set `RELAYX_HOME` to use another
  folder). Nothing is sent anywhere.

Neither a new task nor `relayx reset` clears them. `relayx memory` shows both,
and `relayx memory forget` drops an entry an agent got wrong.

### Using it by hand

You do not need `relayx run`. If you prefer to work in each agent's own
interactive window, run `relayx connect` once and the agents will keep the task
state up to date through the MCP tools. When you switch agents yourself, tell
the new one: "call relayx_brief and continue".

## The tools agents get

| Tool | Purpose |
|---|---|
| `relayx_brief` | Read the task brief. Called first, before exploring the repository |
| `relayx_checkpoint` | Record where the work stands and what comes next |
| `relayx_set_goal` | Set the task goal |
| `relayx_set_plan` | Replace the plan with an ordered list of steps |
| `relayx_update_step` | Mark a step todo, doing, done or dropped |
| `relayx_decide` | Record a decision so the next agent does not reopen it |
| `relayx_touch` | Note a file that matters and why |
| `relayx_fail` | Record an approach that did not work |
| `relayx_note` | Save a fact. `scope`: `task` (default), `project` (kept for future tasks), `user` (your preference, every project) or `about` (what this project is) |
| `relayx_handoff` | Ask to be replaced by the next agent |
| `relayx_map` | Get the repository layout in a few lines instead of listing the tree |

## Configuration

`relayx init` writes `.relayx/config.json`. The parts you are most likely to change:

```json
{
  "chain": ["claude", "codex", "gemini"],
  "agents": {
    "claude": {
      "command": "claude",
      "args": ["-p", "{{prompt}}", "--permission-mode", "acceptEdits", "--allowedTools", "mcp__relayx",
               "--mcp-config", "{\"mcpServers\":{\"relayx\":{\"command\":\"{{relayx}}\",\"args\":[\"mcp\"]}}}"],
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
  file that holds it, and `{{relayx}}` by the full path of relayx itself (so
  agents can start the relayx MCP server even when relayx is not on `PATH`).
  Set `"prompt_via": "stdin"` to pipe the prompt instead.
- `protocol` talks to the agent over a two-way channel instead of handing it
  one prompt: `stream-json` for Claude Code, `app-server` for Codex (both on by
  default), `acp` (Agent Client Protocol) for Gemini CLI and other agents that
  speak it. relayx shows the agent's replies and tool calls, sees its usage
  after every reply, and stops it softly: it interrupts the turn, asks for a
  checkpoint, and waits up to 90 seconds for it before ending. It also makes
  `relayx run -i` possible. Without a protocol, the prompt goes in `args`.
  For Codex, `app-server` takes its sandbox and approval settings from the
  `-c` flags in `args`; to use `codex exec` instead, drop `protocol` and use
  `"args": ["exec", "--sandbox", "workspace-write", "{{prompt}}", ...]`.
  For Gemini CLI over ACP use `"args": ["--acp"]` and `"protocol": "acp"`:
  relayx then hands it the relayx tools itself, and allows reads, edits and
  searches but declines shell commands it is asked to approve. ACP is
  checked against the protocol, not yet against a real Gemini CLI.
- `order` is `chain` (always start with the first agent) or `headroom` (start
  with the agent that has the most quota left; agents that report nothing
  come after, in chain order). When the last agent in the chain stops, relayx
  goes back to an earlier one whose usage is under its `handoff_at` again
  (at most three times a run).
- `wait_minutes` lets a run wait for the first limit to reset when every agent
  is out, then carry on. relayx prints when it will resume; Ctrl+C stops the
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

  A usage read that fails never stops a run: relayx falls back to reading the
  agent's output for a limit message.

The default `args` give agents permission to edit files in the project. Read
them before your first run and tighten or loosen them to suit you.

## Files

| Path | Commit it? | What it is |
|---|---|---|
| `.relayx/config.json` | Yes | The chain and how to start each agent |
| `.relayx/state.json` | No | The task state. Ignored by `.relayx/.gitignore` |
| `.relayx/sessions/` | No | Each agent's prompt and full output, per run |
| `.relayx/limits/` | No | The end of an agent's output whenever it stopped on a limit message or an unknown error. If relayx missed a limit, the wording is here: add it to `strong_limit_patterns` |

## What it does not do yet

- **Read quota for Gemini CLI and Cursor.** Only Claude Code and Codex report
  usage. For the others the switch happens when the limit is hit.
- **Stop Cursor softly.** Agents without a `protocol` are interrupted, and the
  next agent continues from their last checkpoint, which the relayx tools ask
  them to write as they go.
- **Sync memory between machines.** Both memories are local files. To share
  your preferences, keep `memory.json` in something you already sync and point
  `RELAYX_HOME` at it.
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
