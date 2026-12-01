package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// captured is a command line the shell ran, and its exit status.
type captured struct {
	Status  int
	Command string
	// Alias says the command's first word is an alias or a function of the shell
	// it was typed in.
	Alias bool
}

// How a recorded command is used.
const (
	useStep   = "step"   // a step, or a line of state that the steps after it get
	useManual = "manual" // an interactive session: a manual step
	useLeft   = "left"   // left out, and why
)

// recLine is one recorded command, cleaned, and what became of it.
type recLine struct {
	Number int // the order it was typed in, from 1
	Text   string
	Use    string
	Why    string // for a command left out or made manual
	// Manual says what kind of manual step it is: "" for an interactive
	// session, hereDoc or quotedHereDoc.
	Manual string
	// Names are the variables its secrets were replaced by.
	Names []string
	// State says the line only sets state (cd, export, set): the steps after it
	// get it, and it is not a step of its own.
	State bool
}

var segmentSplit = regexp.MustCompile(`\|\||&&|\||;`)

// lookOnly are programs that only show something, and the filters that go
// after them: a recorded one has no work to repeat. env is not here, nor sed or
// awk: they run or write things.
var lookOnly = map[string]bool{
	"ls": true, "ll": true, "la": true, "cat": true, "less": true, "more": true, "head": true,
	"tail": true, "pwd": true, "clear": true, "history": true, "man": true, "which": true,
	"type": true, "whoami": true, "ps": true, "top": true, "htop": true, "df": true, "du": true,
	"printenv": true, "file": true, "wc": true, "watch": true, "id": true, "uname": true,
	"hostname": true, "uptime": true, "free": true, "grep": true, "egrep": true, "sort": true,
	"uniq": true, "cut": true, "tr": true, "jq": true, "column": true, "stat": true,
}

// lookSub are programs that only look when their subcommand is one that does.
var lookSub = map[string][]string{
	"git":     {"status", "log", "diff", "show"},
	"kubectl": {"get", "describe", "logs", "top"},
	"docker":  {"ps", "logs", "inspect", "images"},
}

// onlyLooks says a line shows something and changes nothing. A redirection makes
// any command a step (tee is not on the list, so it is one too); date and git branch only look when bare.
func onlyLooks(line string) bool {
	if strings.ContainsAny(line, ">`") || strings.Contains(line, "$(") {
		return false
	}
	for _, seg := range segmentSplit.Split(line, -1) {
		w := strings.Fields(seg)
		if len(w) == 0 {
			continue
		}
		prog := w[0]
		switch {
		case assignRE.MatchString(prog):
			return false
		case lookOnly[prog]:
		case prog == "date" || (prog == "git" && len(w) == 2 && w[1] == "branch"):
			if len(w) > 1 && prog == "date" {
				return false
			}
		case lookSub[prog] != nil:
			sub := ""
			for _, x := range w[1:] {
				if !strings.HasPrefix(x, "-") {
					sub = x
					break
				}
			}
			if !slices.Contains(lookSub[prog], sub) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

var editors = map[string]bool{"vi": true, "vim": true, "nvim": true, "nano": true, "emacs": true, "pico": true, "ed": true, "view": true, "vimdiff": true}

// repls are programs that open a session of their own when they are given no
// command: the flags that give one are what a session doesn't need.
var repls = map[string][]string{
	"psql":      {"-c", "-f", "-l", "--command", "--file", "--list", "-V", "--version"},
	"mysql":     {"-e", "--execute", "-V", "--version"},
	"mariadb":   {"-e", "--execute", "-V", "--version"},
	"mongosh":   {"--eval", "--file", "--version"},
	"mongo":     {"--eval", "--version"},
	"python":    {"-c", "-m", "-V", "--version"},
	"python3":   {"-c", "-m", "-V", "--version"},
	"node":      {"-e", "--eval", "-p", "-v", "--version"},
	"irb":       {"-e", "--version"},
	"ipython":   {"-c", "--version"},
	"bash":      {"-c", "--version"},
	"zsh":       {"-c", "--version"},
	"sh":        {"-c"},
	"su":        {"-c"},
	"sqlite3":   {},
	"redis-cli": {},
}

// wrappers are what goes in front of a command without being it.
var wrappers = map[string]bool{"sudo": true, "env": true, "command": true, "time": true, "nohup": true, "nice": true, "exec": true, "doas": true}

// sshFlagsWithArg are the ssh options that take the next word as their value.
var sshFlagsWithArg = map[string]bool{"-i": true, "-p": true, "-l": true, "-o": true, "-J": true, "-F": true, "-L": true, "-R": true, "-D": true, "-E": true, "-b": true, "-c": true, "-m": true, "-S": true, "-w": true}

// interactive says a line opens a session a person works in, and names the
// program: an editor, a database prompt, a shell, ssh with no command.
func interactive(line string) (string, bool) {
	if strings.Contains(line, "<") {
		return "", false // its input is given
	}
	for _, seg := range segmentSplit.Split(line, -1) {
		w := strings.Fields(seg)
		sudo := false
		for len(w) > 0 && (wrappers[w[0]] || assignRE.MatchString(w[0])) {
			if w[0] == "sudo" || w[0] == "doas" {
				sudo = true
			}
			w = w[1:]
			for sudo && len(w) > 0 && strings.HasPrefix(w[0], "-") {
				if w[0] == "-i" || w[0] == "-s" {
					return "a shell", true
				}
				if w[0] == "-u" || w[0] == "-g" || w[0] == "-h" {
					w = w[1:]
				}
				if len(w) > 0 {
					w = w[1:]
				}
			}
		}
		if len(w) == 0 {
			continue
		}
		prog := filepath.Base(w[0])
		rest := w[1:]
		switch {
		case editors[prog]:
			return prog, true
		case prog == "ssh" || prog == "mosh" || prog == "telnet":
			var pos []string
			for i := 0; i < len(rest); i++ {
				switch {
				case sshFlagsWithArg[rest[i]]:
					i++
				case strings.HasPrefix(rest[i], "-"):
				default:
					pos = append(pos, rest[i])
				}
			}
			if len(pos) <= 1 {
				return prog, true
			}
		case (prog == "docker" || prog == "kubectl" || prog == "podman") && len(rest) > 0 && (rest[0] == "exec" || rest[0] == "run" || rest[0] == "attach"):
			it := false
			for _, x := range rest {
				if x == "-it" || x == "-ti" || x == "--tty" || x == "-t" {
					it = true
				}
			}
			if it {
				return prog + " " + rest[0], true
			}
		case repls[prog] != nil:
			given := false
			for _, x := range rest {
				if slices.Contains(repls[prog], x) || strings.HasPrefix(x, "--eval=") || strings.HasPrefix(x, "--command=") || strings.HasPrefix(x, "--execute=") {
					given = true
				}
				// python script.py, node app.js: a program to run is a command.
				if !strings.HasPrefix(x, "-") && (prog == "python" || prog == "python3" || prog == "node" || prog == "irb" || prog == "sh" || prog == "bash" || prog == "zsh") {
					given = true
				}
				if prog == "sqlite3" && !strings.HasPrefix(x, "-") && len(rest) > 1 {
					given = true
				}
				if prog == "redis-cli" && !strings.HasPrefix(x, "-") && !flagValueOf(rest, x) {
					given = true
				}
				if prog == "su" && x == "-c" {
					given = true
				}
			}
			if !given {
				return prog, true
			}
		}
	}
	return "", false
}

// flagValueOf says word is the value of the flag before it in rest, as in
// redis-cli -h host.
func flagValueOf(rest []string, word string) bool {
	for i := 1; i < len(rest); i++ {
		if rest[i] == word && strings.HasPrefix(rest[i-1], "-") && len(rest[i-1]) == 2 {
			return true
		}
	}
	return false
}

// The kinds of manual step that are not an interactive session.
const (
	hereDoc       = "heredoc"
	quotedHereDoc = "quoted"
	aliasOrFunc   = "alias"
)

// definesRE finds what a line defines for the shell: a function or an alias.
var definesRE = regexp.MustCompile(`^\s*(?:function\s+([A-Za-z_][\w.-]*)|([A-Za-z_][\w.-]*)\s*\(\)|alias\s+([A-Za-z_][\w.-]*)=)`)

var quotedHereDocRE = regexp.MustCompile(`<<-?\s*(?:'[^']*'|"[^"]*"|\\\w)`)

// manualInstruction is what a manual step shows for an interactive session.
func manualInstruction(cmd string) string { return manualText("", cmd) }

// manualText is the instruction of a manual step of the kind: the cleaned
// command, and what to do.
func manualText(kind, cmd string) string {
	lead := "The recording had an interactive session here:"
	tail := "Do the same by hand and say what you did, or replace this step with one that does the work."
	switch kind {
	case hereDoc:
		lead = "A here-document was written here, and the shell's history doesn't keep its text:"
		tail = "Do the same by hand and say what you did, or replace this step with one that writes the file."
	case aliasOrFunc:
		lead = "This command is an alias or a function of the shell it was typed in, which the tool does not have:"
		tail = "Write out what it does and make that a step, or do it by hand and say what you did."
	case quotedHereDoc:
		lead = "A secret was in a quoted here-document here, where a variable is not read, so it is not in the text below:"
		tail = "Do the same by hand and say what you did, or replace this step with one that writes the file, with the secret from the environment."
	}
	var b strings.Builder
	b.WriteString(lead + "\n\n")
	for l := range strings.SplitSeq(cmd, "\n") {
		b.WriteString("    " + l + "\n")
	}
	b.WriteString("\n" + tail)
	return b.String()
}

// prepareRecording cleans every recorded command and says what becomes of it:
// a step, a manual step, or left out with the reason. A secret found on one line
// is replaced on every other line that has the same value, before or after it.
func prepareRecording(caps []captured) []recLine {
	names := newSecretNames()
	lines := make([]recLine, len(caps))
	clean := make([]cleaned, len(caps))
	for i, c := range caps {
		clean[i] = names.clean(strings.TrimRight(c.Command, "\n"))
	}
	defined := map[string]bool{} // what an earlier line of the recording defined
	for i, c := range caps {
		cl := clean[i]
		l := recLine{Number: i + 1, Names: cl.Names}
		if cl.Unsafe {
			l.Text = "(the line still looks like it holds a secret, so it is not shown)"
			l.Use, l.Why = useLeft, "it could not be cleaned of a secret"
			lines[i] = l
			continue
		}
		text, more := names.learn(cl.Text)
		l.Text = text
		l.Names = append(l.Names, more...)
		switch {
		case strings.TrimSpace(text) == "":
			l.Use, l.Why = useLeft, "it is empty"
		case c.Status != 0:
			l.Use, l.Why = useLeft, fmt.Sprintf("it failed (exit %d)", c.Status)
		case cl.CredentialOnly:
			l.Use, l.Why = useLeft, "it only sets a credential: keep it in the environment the run starts with"
		default:
			if prog, ok := interactive(text); ok {
				l.Use, l.Why = useManual, "an interactive session ("+prog+")"
			} else if first := firstWord(text); c.Alias && !defined[first] {
				l.Use, l.Manual, l.Why = useManual, aliasOrFunc, first+" is an alias or a function of your shell, which the tool does not have"
			} else if len(l.Names) > 0 && quotedHereDocRE.MatchString(text) {
				// A variable is not read in a quoted here-document: the file would
				// get the text ${NAME}, not the secret.
				l.Use, l.Manual, l.Why = useManual, quotedHereDoc, "a secret in a quoted here-document, which can't read a variable"
			} else if onlyLooks(text) {
				l.Use, l.Why = useLeft, "it only looks, there is nothing to repeat"
			} else {
				l.Use = useStep
				// Whatever slice 1 refuses on its own is left out, with its reason.
				_, err := parseScript("recording", []byte("#!/usr/bin/env bash\n"+text+"\n"))
				if err != nil && strings.HasPrefix(err.Error(), "no commands found") {
					l.State = true
				} else if err != nil {
					if strings.Contains(err.Error(), "here-document") && strings.Contains(err.Error(), "never closed") {
						// bash's history keeps the line without the body: the change
						// was made there, so it is a manual step, as an editor is.
						l.Use, l.Manual, l.Why = useManual, hereDoc, "a here-document: the shell's history doesn't keep its text"
					} else {
						l.Use, l.Why = useLeft, strings.TrimPrefix(err.Error(), "line 2: ")
					}
				}
			}
		}
		lines[i] = l
		if c.Status == 0 {
			if m := definesRE.FindStringSubmatch(text); m != nil {
				defined[m[1]+m[2]+m[3]] = true
			}
		}
	}
	return lines
}

// firstWord is the first word of a command line.
func firstWord(text string) string {
	if f := strings.Fields(text); len(f) > 0 {
		return f[0]
	}
	return ""
}

// recordingMarker is the text of the step that stands for a manual step while
// the recording is read as a script.
const recordingMarker = ": recorded-interactive"

// recordingScript is the recording as the script slice 1 reads. With manual
// false (for a file to edit) an interactive session is a comment above the
// next command instead, which `new --from` does not make a step of.
func recordingScript(name, shell string, lines []recLine, forDraft bool) string {
	var b strings.Builder
	b.WriteString("#!/usr/bin/env " + shell + "\n")
	b.WriteString("# " + name + ", recorded from a shell session\n\n")
	for _, l := range lines {
		switch l.Use {
		case useStep:
			b.WriteString(l.Text + "\n")
		case useManual:
			if forDraft {
				fmt.Fprintf(&b, "%s %d\n", recordingMarker, l.Number)
			} else {
				for line := range strings.SplitSeq(l.Text, "\n") {
					b.WriteString("# by hand (an interactive session): " + line + "\n")
				}
			}
		}
	}
	return b.String()
}

var markerStepRE = regexp.MustCompile(`^` + regexp.QuoteMeta(recordingMarker) + ` (\d+)$`)

// recordedDraft reads the recording as a script, and makes a manual step of each
// interactive session in it.
func recordedDraft(name, shell string, lines []recLine) (*scriptDraft, error) {
	d, err := parseScript("recording", []byte(recordingScript(name, shell, lines, true)))
	if err != nil {
		return nil, err
	}
	d.Recorded = true
	// A secret the recording replaced is read from the environment of the run: a
	// step stops, naming the variable, when it is not set, instead of running with
	// an empty value (mysql -p"" asks for a password nobody is there to type).
	var required []string
	for _, l := range lines {
		if l.Use == useLeft {
			continue
		}
		for _, n := range l.Names {
			if !contains(required, n) {
				required = append(required, n)
			}
		}
	}
	if len(required) > 0 {
		var pre []preludeLine
		for _, n := range required {
			pre = append(pre, preludeLine{Text: `: "${` + n + `:?` + n + ` is not set: give it in the environment of the run}"`})
		}
		d.Prelude = append(pre, d.Prelude...)
		for i := range d.Steps {
			d.Steps[i].Prelude += len(pre)
		}
	}
	seen := map[string]bool{}
	for _, s := range d.Steps {
		if !markerStepRE.MatchString(s.Text) {
			seen[s.Name] = true
		}
	}
	for i := range d.Steps {
		s := &d.Steps[i]
		m := markerStepRE.FindStringSubmatch(s.Text)
		if m == nil {
			continue
		}
		var cmd, kind string
		for _, l := range lines {
			if fmt.Sprint(l.Number) == m[1] {
				cmd, kind = l.Text, l.Manual
			}
		}
		s.Manual = manualText(kind, cmd)
		s.Name = uniqueName("by-hand-"+commandName(cmd, i+1), seen)
		s.Text = cmd
		s.Notes, s.Comment = nil, nil
	}
	return d, nil
}
