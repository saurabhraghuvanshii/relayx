package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/relayx/internal/state"
)

// cmdMemory lists, adds or drops the facts relayx keeps across tasks. Agents
// add to it with relayx_note and keep: true; every brief shows it.
func cmdMemory(args []string, out io.Writer) error {
	paths, _, err := open()
	if err != nil {
		return err
	}
	store := state.NewStore(paths.State)
	verb := ""
	if len(args) > 0 {
		verb, args = args[0], args[1:]
	}
	switch verb {
	case "", "list":
		st, err := store.Load()
		if err != nil {
			return err
		}
		if len(st.Memory) == 0 {
			fmt.Fprintln(out, "Nothing remembered yet. Add a fact with: relayx memory add \"fact\"")
			return nil
		}
		for i, m := range st.Memory {
			by := m.By
			if by == "" {
				by = "you"
			}
			fmt.Fprintf(out, "%3d. %s  (%s, %s)\n", i+1, m.Text, by, m.At.Local().Format("Jan 2"))
		}
		return nil
	case "add":
		text := strings.TrimSpace(strings.Join(args, " "))
		if text == "" {
			return errors.New("say what to remember: relayx memory add \"the tests need docker running\"")
		}
		_, err := store.Update(func(st *state.State) error {
			st.Remember(state.Note{Text: text, At: store.Now().UTC()})
			return nil
		})
		if err == nil {
			fmt.Fprintln(out, "Remembered. Every agent sees it in its brief.")
		}
		return err
	case "forget":
		if len(args) != 1 {
			return errors.New("give the number to forget, as `relayx memory` lists it: relayx memory forget 2")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return fmt.Errorf("%q is not a number from `relayx memory`", args[0])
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
	return fmt.Errorf("unknown memory command %q: use list, add or forget", verb)
}
