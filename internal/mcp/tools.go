package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/saurabhraghuvanshii/relayx/internal/repomap"
	"github.com/saurabhraghuvanshii/relayx/internal/state"
)

// tool is one MCP tool: its public description and what it does.
//
// Descriptions and replies are kept short on purpose. Every agent pays for the
// tool list in each session, and for each reply, so words here cost tokens.
type tool struct {
	name        string
	description string
	schema      map[string]any
	run         func(s *Server, args json.RawMessage) (string, error)
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func object(required []string, props map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

var tools = []tool{
	{
		name:        "relayx_brief",
		description: "Read the task brief: goal, current checkpoint, plan, decisions, files that matter and dead ends. Call this first, before exploring the repository.",
		schema:      object(nil, map[string]any{}),
		run: func(s *Server, _ json.RawMessage) (string, error) {
			st, err := s.Store.Load()
			if err != nil {
				return "", err
			}
			return state.Brief(st, s.User.Prefs(), state.DefaultBrief), nil
		},
	},
	{
		name:        "relayx_map",
		description: "Repository layout in a few lines: file kinds, top-level files, folders with sizes. Use instead of listing the tree.",
		schema:      object(nil, map[string]any{}),
		run: func(s *Server, _ json.RawMessage) (string, error) {
			// The state file lives at <root>/.relayx/state.json.
			return repomap.Map(filepath.Dir(filepath.Dir(s.Store.Path))), nil
		},
	},
	{
		name:        "relayx_checkpoint",
		description: "Record where the work stands right now and what comes next. Replaces the previous checkpoint. Call after each meaningful step.",
		schema: object([]string{"summary"}, map[string]any{
			"summary": str("What is done and what state the code is in, in one to three sentences."),
			"next":    str("The very next action for whoever continues."),
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ Summary, Next string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("summary", a.Summary); err != nil {
				return "", err
			}
			return s.update(func(st *state.State) error {
				st.Checkpoint = &state.Checkpoint{
					Summary: strings.TrimSpace(a.Summary),
					Next:    strings.TrimSpace(a.Next),
					By:      s.agent(),
					At:      s.Store.Now().UTC(),
				}
				return nil
			})
		},
	},
	{
		name:        "relayx_set_goal",
		description: "Set the task goal. Only needed when the brief has no goal or the person changed the task.",
		schema:      object([]string{"goal"}, map[string]any{"goal": str("The task, as the person stated it.")}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ Goal string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("goal", a.Goal); err != nil {
				return "", err
			}
			return s.update(func(st *state.State) error {
				st.Goal = strings.TrimSpace(a.Goal)
				return nil
			})
		},
	},
	{
		name:        "relayx_set_plan",
		description: "Replace the plan with an ordered list of steps. Steps are numbered from 1; a step worded as before keeps its status.",
		schema: object([]string{"steps"}, map[string]any{
			"steps": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "One short line per step."},
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ Steps []string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if len(a.Steps) == 0 {
				return "", errors.New("steps is empty: give at least one step")
			}
			return s.update(func(st *state.State) error {
				st.SetPlan(a.Steps)
				return nil
			})
		},
	},
	{
		name:        "relayx_update_step",
		description: "Change one plan step's status.",
		schema: object([]string{"id", "status"}, map[string]any{
			"id":     map[string]any{"type": "integer", "description": "Step number from the plan."},
			"status": map[string]any{"type": "string", "enum": []string{state.Todo, state.Doing, state.Done, state.Dropped}},
			"text":   str("New wording for the step, if it changed."),
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct {
				ID     int
				Status string
				Text   string
			}
			if err := decode(args, &a); err != nil {
				return "", err
			}
			return s.update(func(st *state.State) error {
				return st.UpdateStep(a.ID, a.Status, a.Text)
			})
		},
	},
	{
		name:        "relayx_decide",
		description: "Record a decision so the next agent does not reopen it.",
		schema: object([]string{"decision"}, map[string]any{
			"decision": str("What was decided."),
			"why":      str("The reason, in one sentence."),
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ Decision, Why string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("decision", a.Decision); err != nil {
				return "", err
			}
			return s.update(func(st *state.State) error {
				st.Decisions = append(st.Decisions, state.Decision{
					Text: strings.TrimSpace(a.Decision), Why: strings.TrimSpace(a.Why),
					By: s.agent(), At: s.Store.Now().UTC(),
				})
				return nil
			})
		},
	},
	{
		name:        "relayx_touch",
		description: "Note a file that matters for this task and why, so the next agent opens it directly instead of searching.",
		schema: object([]string{"path"}, map[string]any{
			"path": str("Path relative to the project root."),
			"note": str("What is in it or what you changed there."),
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ Path, Note string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("path", a.Path); err != nil {
				return "", err
			}
			return s.update(func(st *state.State) error {
				st.TouchFile(a.Path, a.Note, s.agent(), s.Store.Now().UTC())
				return nil
			})
		},
	},
	{
		name:        "relayx_fail",
		description: "Record an approach that did not work, so nobody tries it again.",
		schema: object([]string{"what"}, map[string]any{
			"what": str("What was tried."),
			"why":  str("Why it failed."),
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ What, Why string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("what", a.What); err != nil {
				return "", err
			}
			return s.update(func(st *state.State) error {
				st.Attempts = append(st.Attempts, state.Attempt{
					What: strings.TrimSpace(a.What), Why: strings.TrimSpace(a.Why),
					By: s.agent(), At: s.Store.Now().UTC(),
				})
				return nil
			})
		},
	},
	{
		name:        "relayx_note",
		description: "Save a fact the next agent would otherwise have to rediscover.",
		schema: object([]string{"text"}, map[string]any{
			"text": str("The fact, in one or two sentences."),
			"scope": map[string]any{"type": "string", "enum": []string{"task", "project", "user", "about"},
				"description": "task (default): this task only. project: a lasting fact about this project (command, convention, gotcha). " +
					"user: the person's lasting preference for every project (language, package, tool, style), seen in what they ask for or choose. " +
					"about: replaces the short summary of what this project is."},
		}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct {
				Text  string
				Scope string
				Keep  bool // the older form of scope "project"
			}
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("text", a.Text); err != nil {
				return "", err
			}
			scope := a.Scope
			if scope == "" && a.Keep {
				scope = "project"
			}
			n := state.Note{Text: strings.TrimSpace(a.Text), By: s.agent(), At: s.Store.Now().UTC()}
			switch scope {
			case "", "task":
				return s.update(func(st *state.State) error { st.Notes = append(st.Notes, n); return nil })
			case "project":
				return s.update(func(st *state.State) error { st.Remember(n); return nil })
			case "about":
				return s.update(func(st *state.State) error { st.SetAbout(n.Text); return nil })
			case "user":
				if _, err := s.User.Update(func(m *state.UserMemory) error { m.Remember(n); return nil }); err != nil {
					return "", err
				}
				return "ok", nil
			}
			return "", fmt.Errorf("scope must be task, project, user or about, not %q", scope)
		},
	},
	{
		name:        "relayx_handoff",
		description: "Ask to be replaced by the next agent, for example when you are told you are near a usage limit. Checkpoint first, then stop working after calling this.",
		schema:      object([]string{"reason"}, map[string]any{"reason": str("Why you are handing off.")}),
		run: func(s *Server, args json.RawMessage) (string, error) {
			var a struct{ Reason string }
			if err := decode(args, &a); err != nil {
				return "", err
			}
			if err := need("reason", a.Reason); err != nil {
				return "", err
			}
			_, err := s.update(func(st *state.State) error {
				st.HandoffRequest = &state.Request{Reason: strings.TrimSpace(a.Reason), By: s.agent(), At: s.Store.Now().UTC()}
				return nil
			})
			if err != nil {
				return "", err
			}
			return "handoff requested; stop working now", nil
		},
	},
}

// update applies a change and answers "ok". Replies stay this short because
// the agent pays to read them.
func (s *Server) update(fn func(*state.State) error) (string, error) {
	if _, err := s.Store.Update(fn); err != nil {
		return "", err
	}
	return "ok", nil
}

func toolList() []map[string]any {
	list := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		list = append(list, map[string]any{
			"name":        t.name,
			"description": t.description,
			"inputSchema": t.schema,
		})
	}
	return list
}

func toolByName(name string) (tool, bool) {
	for _, t := range tools {
		if t.name == name {
			return t, true
		}
	}
	return tool{}, false
}

func decode(args json.RawMessage, into any) error {
	if len(args) == 0 || string(args) == "null" {
		return nil
	}
	if err := json.Unmarshal(args, into); err != nil {
		return fmt.Errorf("arguments do not match the tool's input schema: %v", err)
	}
	return nil
}

func need(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", name)
	}
	return nil
}
