package supervisor

import (
	"fmt"
	"strings"

	"github.com/saurabhraghuvanshii/relayx/internal/state"
)

// protocol is appended to every prompt. It is the whole contract between an
// agent and relayx, so it stays short: the agent pays for it on every start.
const protocol = `You are running under relayx, which passes this task to another coding agent if you run out of quota. Keep the shared task state current with the relayx MCP tools so that handoff is cheap:
- relayx_set_plan once you have a plan, relayx_update_step as steps finish.
- relayx_checkpoint after each meaningful step: what is done and what is next.
- relayx_decide for choices, relayx_touch for files that matter, relayx_fail for dead ends.
- relayx_note scope project for lasting facts about this project; scope user when the person shows a lasting preference (language, package, tool, style).
- Before you finish, mark the steps you did done and write a final checkpoint.
Keep every entry to one or two sentences. If the relayx tools are not available, carry on without them.`

// kickoffPrompt is what the first agent on a new task receives: the task, the
// protocol and what relayx already knows about the project and the person.
func kickoffPrompt(task, context string) string {
	return strings.TrimSpace(task) + "\n\n---\n" + protocol + "\n" + context
}

// continuePrompt is what an agent receives when it takes over mid-task.
func continuePrompt(s *state.State, prefs []state.Note) string {
	var b strings.Builder
	if n := len(s.Handoffs); n > 0 {
		last := s.Handoffs[n-1]
		fmt.Fprintf(&b, "You are taking over a task that another coding agent (%s) was working on. It stopped: %s.\n\n", last.From, last.Reason)
	} else {
		b.WriteString("You are continuing a task that was started earlier.\n\n")
	}
	b.WriteString("Do not explore the repository from scratch. The brief below is the shared task state. " +
		"Trust it, open only the files it names plus whatever the next step needs, and continue from where things stand.\n\n")
	b.WriteString(protocol)
	b.WriteString("\n\n---\n")
	b.WriteString(state.Brief(s, prefs, state.DefaultBrief))
	return b.String()
}
