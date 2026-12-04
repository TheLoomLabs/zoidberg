package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// recordCmd is zoidberg record: a shell session becomes an action.
func recordCmd() *cobra.Command {
	var shell, save string
	var notes bool
	cmd := &cobra.Command{
		Use:   "record <system> <resource> <action> [--save list.sh]",
		Short: "Do the work in a shell and have it become an action, a step for each command",
		Long: `Start a shell (your own, bash or zsh), let you do the work as you always do,
and when you type exit make an action of it, in the tool in the current
directory: one step for each command you ran, in order, the way
new --from a script makes them.

Before anything is written the commands are listed as they will be written,
with what became of each: a failed command is left out, so is one that only
looks (ls, cat, git status, kubectl get), and an interactive session (an
editor, psql with no command, ssh with no command, a shell) is a manual step
that shows the command and waits for a person. cd, export and set are state,
carried to the steps after them. On a terminal you are asked before it is
written; --save writes the list to a script file instead, to edit and give to
new --from.

A secret on a command line (-pPASSWORD, --token=..., an Authorization header,
a password in a URL, NAME_TOKEN=value) is replaced, in the list and everywhere
else, by a variable that reads it from the environment the run starts with
(${PASSWORD}, ${TOKEN}), and the same value on any other line is replaced too.
A line that only sets a credential is left out. A password typed at a prompt
(sudo, ssh, psql, read -s) is never a command line, so it is never seen.
Nothing typed is written to a file while you work: the commands travel to
this process through a pipe and are kept in memory. These are patterns, not a
proof: read the list. Start a line with a space to keep it out of the
recording. Your own shell history is not changed.`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := action{System: args[0], Resource: args[1], Name: args[2]}
			if err := checkAction(a); err != nil {
				return err
			}
			if save != "" {
				if _, err := os.Lstat(save); err == nil {
					return fmt.Errorf("%s exists already", save)
				}
			} else if err := checkNewAction(".", a); err != nil {
				return err
			}
			if shell == "" {
				shell = os.Getenv("SHELL")
			}
			if shell == "" {
				shell = "bash"
			}
			kind, err := recordShellKind(shell)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(cmd.ErrOrStderr(), "recording %s in %s: do the work, then type exit. A line that starts with a space is not recorded.\n", a.path(), kind)
			caps, err := recordSession(shell, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			lines := prepareRecording(caps)
			printRecording(out, lines)

			steps := 0
			for _, l := range lines {
				if l.Use != useLeft {
					steps++
				}
			}
			if steps == 0 {
				return errors.New("nothing was left to make a step of: nothing was written")
			}
			if save != "" {
				text := recordingScript(a.path(), kind, lines, false)
				if err := writeNew(save, []byte(text)); err != nil {
					return err
				}
				fmt.Fprintf(out, "wrote %s: edit it, then: zoidberg new %s --from %s\n(an interactive session is a comment there: it is not a step until you write one)\n", save, a.path(), save)
				return nil
			}
			if terminal(cmd.InOrStdin()) {
				fmt.Fprintf(out, "Make %s from these? [y/N] ", a.path())
				answer, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if s := strings.ToLower(strings.TrimSpace(answer)); s != "y" && s != "yes" {
					return errors.New("not written; run it again, or use --save to edit the list first")
				}
			}
			if a.Script, err = recordedDraft(a.path(), kind, lines); err != nil {
				if strings.HasPrefix(err.Error(), "no commands found") {
					return errors.New("only lines of state (cd, export, set) were left: there is no step to make, so nothing was written")
				}
				return fmt.Errorf("%w\n(the recording as a script: use --save FILE to write it, and fix it there; its line numbers are the ones above)", err)
			}
			file, existing, err := newAction(".", a)
			if err != nil {
				return err
			}
			if existing {
				fmt.Fprintf(out, "registered existing %s in %s\n", file, registry)
				return nil
			}
			fmt.Fprintf(out, "created %s with %s from the recording and updated %s\n", file, plural(len(a.Script.Steps), "step"), registry)
			if notes {
				printScriptNotes(out, a.Script)
			} else {
				printScriptSummary(out, a.Script, "record --notes")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&shell, "shell", "", "the shell to record: bash or zsh (default $SHELL)")
	cmd.Flags().BoolVar(&notes, "notes", false, "print every note about the action made, not only what needs a look before a run")
	cmd.Flags().StringVar(&save, "save", "", "write the cleaned list of commands to this script file instead of making the action")
	return cmd
}

// printRecording lists every recorded command as it will be written, and what
// became of it.
func printRecording(w io.Writer, lines []recLine) {
	if len(lines) == 0 {
		fmt.Fprintln(w, "no commands were recorded")
		return
	}
	fmt.Fprintf(w, "recorded %s, as they will be written:\n", plural(len(lines), "command"))
	var names []string
	for _, l := range lines {
		label := "step"
		if l.State {
			label = "state: carried to the steps after it"
		}
		switch l.Use {
		case useManual:
			label = "manual step: " + l.Why
		case useLeft:
			label = "left out: " + l.Why
		}
		first, rest, more := strings.Cut(l.Text, "\n")
		if more {
			first += " ... (" + plural(strings.Count(rest, "\n")+1, "more line") + ")"
		}
		fmt.Fprintf(w, "%4d  %s\n        %s\n", l.Number, first, label)
		for _, n := range l.Names {
			if !contains(names, n) {
				names = append(names, n)
			}
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(w, "a secret on a command line was replaced by %s: the run reads each from its environment, and stops at a step when one is not set; keep the values out of the tool's files\n", "${"+strings.Join(names, "}, ${")+"}")
	}
	fmt.Fprintln(w, "read the list: a secret in a form no pattern knows is not replaced")
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// writeNew writes data to a new file, never over one that exists.
func writeNew(file string, data []byte) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		os.Remove(file)
		return err
	}
	return nil
}

// terminal says r is a terminal.
func terminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// checkNewAction is what newAction would refuse, asked before a recording
// starts, so that the work is not done for nothing.
func checkNewAction(dir string, a action) error {
	reg, err := os.ReadFile(filepath.Join(dir, registry))
	if err != nil {
		return fmt.Errorf("no %s in %s; run zoidberg record inside a project made by zoidberg init", registry, dir)
	}
	actions, err := scan(dir)
	if err != nil {
		return err
	}
	for _, b := range actions {
		switch {
		case b.path() == a.path() && bytes.Contains(reg, []byte("\t"+a.Func()+"(),")):
			return fmt.Errorf("%s already exists, in %s", a.path(), b.File)
		case b.Func() == a.Func() && b.path() != a.path():
			return fmt.Errorf("%s and %s (in %s) would have the same Go function name %s; choose another name", a.path(), b.path(), b.File, a.Func())
		}
	}
	return nil
}
