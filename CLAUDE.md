# CLAUDE.md

@AGENTS.md

The rules in AGENTS.md apply to Claude Code exactly as written. The two that
matter most:

- Never commit or push. No `git commit`, no `git push`, no pull requests.
- End every reply that changed files with a short commit message in a code
  block, so the person can commit it themselves.

Plans and notes go in `.plan/` (gitignored). Read `.plan/PLAN.md` first.
