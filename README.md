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
- **Switch rule.** A limit message at the end of an agent's output, an agent
  asking to be relieved, or a time budget passes the task to the next agent in
  the chain.

```
$ baton run "add a /health endpoint with a test"
baton | starting claude on a new task
...
baton | limit detected in claude's output: You've hit your usage limit.
baton | claude hit a usage or rate limit. Passing the task to codex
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
baton connect claude cursor gemini codex
```

```bash
baton run "your task"
```

| Command | What it does |
|---|---|
| `baton init [--chain claude,codex]` | Creates `.baton/` with a config you can edit |
| `baton connect [agent...]` | Registers the baton MCP server with your agents |
| `baton run "task"` | Works on a task, switching agents on a limit |
| `baton run` | Continues the current task |
| `baton run --dry-run "task"` | Shows the command and prompt without starting anything |
| `baton status` | Shows the goal, progress, handoffs and brief size |
| `baton brief` | Prints what the next agent would be given |
| `baton agents` | Shows the chain and which agents are installed |
| `baton reset --yes` | Forgets the current task |
| `baton mcp` | Runs the MCP server. Agents start this themselves |

`baton run` exits with 0 when the task is finished, 2 when every agent in the
chain is out of quota, 130 when you interrupt it, and 1 on any other error.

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
| `baton_note` | Save a project fact the next agent would have to rediscover |
| `baton_handoff` | Ask to be replaced by the next agent |

## Configuration

`baton init` writes `.baton/config.json`. The parts you are most likely to change:

```json
{
  "chain": ["claude", "codex", "gemini"],
  "agents": {
    "claude": {
      "command": "claude",
      "args": ["-p", "{{prompt}}", "--permission-mode", "acceptEdits", "--allowedTools", "mcp__baton"],
      "max_minutes": 0
    }
  },
  "on_error": "stop"
}
```

- `chain` is the order agents take over.
- `args` is how the agent is started without a person at the keyboard.
  `{{prompt}}` is replaced by the prompt and `{{prompt_file}}` by the path of a
  file that holds it. Set `"prompt_via": "stdin"` to pipe the prompt instead.
- `max_minutes` stops an agent after that much time and hands the task on.
- `strong_limit_patterns` and `weak_limit_patterns` are the regular expressions
  that recognise a limit. A strong pattern counts whatever the exit code; a
  weak one (such as `rate limit`) only when the agent also exited with an error.
- `on_error` is `stop` or `handoff`: what to do when an agent fails for a
  reason that is not a limit.

The default `args` give agents permission to edit files in the project. Read
them before your first run and tighten or loosen them to suit you.

## Files

| Path | Commit it? | What it is |
|---|---|---|
| `.baton/config.json` | Yes | The chain and how to start each agent |
| `.baton/state.json` | No | The task state. Ignored by `.baton/.gitignore` |
| `.baton/sessions/` | No | Each agent's prompt and full output, per run |

## What it does not do yet

- **Interactive sessions.** `baton run` starts agents in their non-interactive
  mode. Driving interactive sessions through Agent Client Protocol is next.
- **Read your remaining quota.** No agent CLI reports it in a common way, so the
  switch happens when the limit is hit, not before. The time budget is the only
  early switch.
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
