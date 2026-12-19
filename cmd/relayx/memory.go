package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/relayx/internal/state"
)

// cmdMemory shows and changes what relayx remembers beyond one task: what the
// project is, facts about the project, and the person's preferences, which
// hold in every project. Agents add to them with relayx_note; every brief
// shows them.
func cmdMemory(args []string, out io.Writer) error {
	verb := ""
	if len(args) > 0 {
		verb, args = args[0], args[1:]
	}
	global := false
	if len(args) > 0 && (args[0] == "--global" || args[0] == "-g") {
		global, args = true, args[1:]
	}
	user := state.DefaultUserStore()

	// Global preferences need no project.
	if global {
		switch verb {
		case "add":
			text, err := memoryText(args, `relayx memory add --global "prefers pnpm over npm"`)
			if err != nil {
				return err
			}
			if _, err := user.Update(func(m *state.UserMemory) error {
				m.Remember(state.Note{Text: text, At: time.Now().UTC()})
				return nil
			}); err != nil {
				return err
			}
			fmt.Fprintln(out, "Remembered for every project.")
			return nil
		case "forget":
			n, err := memoryNumber(args, "relayx memory forget --global 2")
			if err != nil {
				return err
			}
			var gone string
			_, err = user.Update(func(m *state.UserMemory) error {
				if n < 1 || n > len(m.Prefs) {
					return fmt.Errorf("there is no preference %d: `relayx memory` lists %d", n, len(m.Prefs))
				}
				gone = m.Prefs[n-1].Text
				m.Prefs = append(m.Prefs[:n-1], m.Prefs[n:]...)
				return nil
			})
			if err == nil {
				fmt.Fprintf(out, "Forgot: %s\n", gone)
			}
			return err
		}
		return fmt.Errorf("--global goes with add or forget, not %q", verb)
	}

	paths, _, err := open()
	if err != nil {
		return err
	}
	store := state.NewStore(paths.State)
	switch verb {
	case "", "list":
		st, err := store.Load()
		if err != nil {
			return err
		}
		m, err := user.Load()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "This project:")
		if st.About == "" {
			fmt.Fprintln(out, "  No summary yet. Set one with: relayx memory about \"what this project is\"")
		} else {
			fmt.Fprintf(out, "  %s\n", st.About)
		}
		fmt.Fprintln(out, "\nProject facts:")
		listNotes(out, st.Memory, `relayx memory add "the tests need docker running"`)
		fmt.Fprintln(out, "\nYour preferences (every project):")
		listNotes(out, m.Prefs, `relayx memory add --global "prefers pnpm over npm"`)
		if user.Path != "" {
			fmt.Fprintf(out, "  (kept in %s)\n", user.Path)
		}
		return nil
	case "about":
		if len(args) == 0 {
			st, err := store.Load()
			if err != nil {
				return err
			}
			if st.About == "" {
				fmt.Fprintln(out, "No summary yet. Set one with: relayx memory about \"what this project is\"")
			} else {
				fmt.Fprintln(out, st.About)
			}
			return nil
		}
		text, err := memoryText(args, "")
		if err != nil {
			return err
		}
		_, err = store.Update(func(st *state.State) error {
			st.SetAbout(text)
			return nil
		})
		if err == nil {
			fmt.Fprintln(out, "Saved. Every agent on this project sees it first.")
		}
		return err
	case "add":
		text, err := memoryText(args, `relayx memory add "the tests need docker running"`)
		if err != nil {
			return err
		}
		_, err = store.Update(func(st *state.State) error {
			st.Remember(state.Note{Text: text, At: store.Now().UTC()})
			return nil
		})
		if err == nil {
			fmt.Fprintln(out, "Remembered. Every agent on this project sees it in its brief.")
		}
		return err
	case "forget":
		n, err := memoryNumber(args, "relayx memory forget 2")
		if err != nil {
			return err
		}
		var gone string
		_, err = store.Update(func(st *state.State) error {
			if n < 1 || n > len(st.Memory) {
				return fmt.Errorf("there is no fact %d: `relayx memory` lists %d", n, len(st.Memory))
			}
			gone = st.Memory[n-1].Text
			st.Memory = append(st.Memory[:n-1], st.Memory[n:]...)
			return nil
		})
		if err == nil {
			fmt.Fprintf(out, "Forgot: %s\n", gone)
		}
		return err
	}
	return fmt.Errorf("unknown memory command %q: use list, about, add or forget", verb)
}

func listNotes(out io.Writer, notes []state.Note, example string) {
	if len(notes) == 0 {
		fmt.Fprintf(out, "  None yet. Add one with: %s\n", example)
		return
	}
	for i, m := range notes {
		by := m.By
		if by == "" {
			by = "you"
		}
		fmt.Fprintf(out, "%3d. %s  (%s, %s)\n", i+1, m.Text, by, m.At.Local().Format("Jan 2"))
	}
}

func memoryText(args []string, example string) (string, error) {
	text := strings.TrimSpace(strings.Join(args, " "))
	if text == "" {
		return "", errors.New("say what to remember: " + example)
	}
	return text, nil
}

func memoryNumber(args []string, example string) (int, error) {
	if len(args) != 1 {
		return 0, errors.New("give the number to forget, as `relayx memory` lists it: " + example)
	}
	n, err := strconv.Atoi(args[0])
	if err != nil {
		return 0, fmt.Errorf("%q is not a number from `relayx memory`", args[0])
	}
	return n, nil
}
