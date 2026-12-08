package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/TheLoomLabs/zoidberg/cli"
)

// Limits on a script: a hand-written one is far below both.
const (
	maxScriptBytes = 1 << 20
	maxScriptSteps = 500
)

// scriptStep is one step of an imported script: one command, or one block.
type scriptStep struct {
	Name string
	// Comment is the comment lines directly above the command, without the #.
	Comment []string
	// Text is the command as the script has it: its lines, with continuation
	// lines and here-documents.
	Text string
	// Line is where the command starts in the script, counting from 1.
	Line int
	// Bodies are the lines of Text, counting from 0, that are the bodies of its
	// here-documents: text for a command, not shell. The scanner finds them.
	Bodies []int
	// Block says the step is a whole if, for, while, case or { } block.
	Block bool
	// Prelude is how many of the script's state lines come before the step:
	// only those are put in front of it.
	Prelude int
	// Notes are things to check about the step, one line each.
	Notes []string
	// Manual, when set, makes the step one a person does: the instruction it
	// shows. A recording makes them for the interactive sessions in it.
	Manual string
}

// preludeLine is a line that sets state the commands after it depend on.
type preludeLine struct {
	Text string
	Line int
}

// scriptParam is a variable the script reads and doesn't set.
type scriptParam struct {
	// Var is the shell variable, such as HOST; Flag is its parameter name,
	// host. Positional is the script's argument number for $1, $2 and so on,
	// 0 for a named variable.
	Var, Flag  string
	Positional int
	Required   bool
	// Renamed says the flag is not the variable's name, since a flag every action
	// takes has that name (a script that reads $TARGET): the script still sees $TARGET.
	Renamed bool
	// Default is the setting's default, for a script that gives one (X=${X:-staging}); Defaulted
	// says it has one, which may be "" (X=${X:-}).
	Default   string
	Defaulted bool
	// Secret says the parameter takes a secret reference, never the secret (--secret NAME):
	// its default is env:NAME, the step gets the variable resolved from it, and it is not one
	// of the arguments the shell gets.
	Secret bool
}

// keptVar is a variable of the script that gives itself a default and is not made a
// parameter, and why: the import says so, since a person who expects a flag looks for it.
type keptVar struct{ Var, Why string }

// scriptDraft is a parsed script, ready to become an action. The step-making
// is here, apart from the reading of a script, so that a list of commands from
// another source can become a draft the same way.
type scriptDraft struct {
	// Source is the script's file name, for the comments in the action.
	Source string
	// Title is the script's header comment, or "".
	Title string
	// Interp is the shell that runs each step: the one the script names.
	Interp  string
	Prelude []preludeLine
	Params  []scriptParam
	Steps   []scriptStep
	// Secrets are the variables the script reads that look like credentials:
	// they stay in the environment, and are not parameters.
	Secrets []string
	// Kept are the variables that give themselves a default and stay as the script has them.
	Kept []keptVar
	// Warnings are things to check before committing, said when the action is
	// made: a literal that looks like a secret, a background job, and so on.
	Warnings []string
	// Recorded says the draft is from a recorded shell session, not a script.
	Recorded bool
}

// readScript reads and parses the script in file, reading at most one byte
// over the size limit.
func readScript(file string) (*scriptDraft, error) {
	data, err := readFrom(file, maxScriptBytes)
	if err != nil {
		return nil, err
	}
	d, err := parseScript(filepath.Base(file), data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return d, nil
}

// readFrom reads a regular file of at most limit bytes (one byte more is read,
// so that a larger file is seen as one).
func readFrom(file string, limit int) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", file)
	}
	return io.ReadAll(io.LimitReader(f, int64(limit)+1))
}

// fromKind says whether the file --from names is a script or a runbook: a
// .sh or .bash file, or one whose first line is a #! naming a shell, is a
// script; a #! naming anything else is refused; the rest is a runbook.
func fromKind(file string, head []byte) (script bool, err error) {
	line, _, _ := strings.Cut(string(head), "\n")
	if shebang, ok := strings.CutPrefix(strings.TrimPrefix(line, "\ufeff"), "#!"); ok {
		interp := shebangShell(shebang)
		if interp == "" {
			word := strings.Fields(shebang)
			name := "that program"
			if len(word) > 0 {
				name = filepath.Base(word[0])
				if name == "env" && len(word) > 1 {
					name = filepath.Base(word[len(word)-1])
				}
			}
			return false, fmt.Errorf("%s starts with #!%s, which is not a shell: --from reads shell scripts and Markdown runbooks. To use a script in another language as a step, see the script package (docs/guides/script-steps.md)", file, strings.TrimSpace(shebang)+" ("+name+")")
		}
		return true, nil
	}
	switch strings.ToLower(filepath.Ext(file)) {
	case ".sh", ".bash":
		return true, nil
	}
	return false, nil
}

// shebangShell is the shell a #! line (without the #!) names, or "" when it
// names another program.
func shebangShell(shebang string) string {
	f := strings.Fields(shebang)
	if len(f) == 0 {
		return ""
	}
	name := filepath.Base(f[0])
	if name == "env" {
		for _, w := range f[1:] {
			if !strings.HasPrefix(w, "-") {
				name = filepath.Base(w)
				break
			}
		}
	}
	switch name {
	case "sh", "bash", "dash", "zsh", "ksh", "ksh93", "mksh", "pdksh":
		return name
	}
	return ""
}

// shellFamily is the shell whose manual lists what the interpreter sets: ksh93, mksh and pdksh are ksh's family,
// and a step runs in the one the script names.
func shellFamily(interp string) string {
	switch interp {
	case "ksh93", "mksh", "pdksh":
		return "ksh"
	}
	return interp
}

// The words that open and close a compound command.
var (
	openers = map[string]bool{"if": true, "for": true, "while": true, "until": true, "select": true, "case": true}
	closers = map[string]bool{"fi": true, "done": true, "esac": true}
)

// scanner reads a script's lines one at a time and knows when a command is
// complete: its quotes and brackets are closed, it doesn't end in a
// continuation, and the compound command it began is closed.
type scanner struct {
	stack     []byte // open '"', '$' for $( ), '(' , '`' and '{' for ${ }
	sq        bool
	compound  int
	brace     int
	cases     int
	cmdPos    bool
	cont      bool // the line ended in a backslash or an operator
	word      []byte
	quoted    bool // the word has a quote in it
	heredocs  []heredoc
	fn        int      // 1 after the word function at a command position, 2 after its name
	firstWord string   // the first word of the command
	list      []string // every word at the top level of the command, quotes and all
	words     int
	err       string
}

type heredoc struct {
	delim string
	tabs  bool
}

func (s *scanner) top() byte {
	if len(s.stack) == 0 {
		return 0
	}
	return s.stack[len(s.stack)-1]
}

func (s *scanner) push(c byte) { s.stack = append(s.stack, c) }
func (s *scanner) pop()        { s.stack = s.stack[:len(s.stack)-1] }

// complete says the command read so far is whole.
func (s *scanner) complete() bool {
	return len(s.stack) == 0 && !s.sq && s.compound == 0 && s.brace == 0 && !s.cont && len(s.heredocs) == 0
}

// endWord finishes the word being read and updates what is next.
func (s *scanner) endWord() {
	if len(s.word) == 0 && !s.quoted {
		return
	}
	w := string(s.word)
	q := s.quoted
	s.word, s.quoted = s.word[:0], false
	if s.words == 0 {
		s.firstWord = w
	}
	s.words++
	s.list = append(s.list, w)
	if s.fn == 1 && !q {
		// function name { ...; } or function name () { ...; }: the name is followed by the body's
		// brace, which opens at a command position as it does after name().
		s.fn, s.cmdPos = 2, true
		return
	}
	s.fn = 0
	if !s.cmdPos || q {
		s.cmdPos = false
		return
	}
	switch {
	case openers[w]:
		s.compound++
		s.cmdPos = w != "for" && w != "select" && w != "case"
		if w == "case" {
			s.cases++
		}
	case closers[w]:
		s.compound--
		if w == "esac" {
			s.cases--
		}
		s.cmdPos = false
	case w == "then" || w == "do" || w == "else" || w == "elif" || w == "!" || w == "time":
		s.cmdPos = true
	case w == "function":
		s.fn, s.cmdPos = 1, false
	case w == "{":
		s.brace++
		s.cmdPos = true
	case w == "}":
		s.brace--
		s.cmdPos = false
	default:
		s.cmdPos = false
	}
}

// line reads one physical line. It returns an error text when the line shows
// the command can't be followed.
func (s *scanner) line(l string) {
	if s.cont && len(s.stack) == 0 && !s.sq && strings.TrimSpace(l) == "" {
		return // a blank line doesn't end a command that goes on
	}
	if len(s.stack) == 0 && !s.sq && !s.cont {
		s.cmdPos = true // a new line starts a command, unless the last one went on
	}
	s.cont = false
	lastOp := "" // the operator the line ends in, if its last word is one
	for i := 0; i < len(l); i++ {
		c := l[i]
		if s.sq {
			j := strings.IndexByte(l[i:], '\'')
			if j < 0 {
				return
			}
			i += j
			s.sq = false
			continue
		}
		top := s.top()
		if c == '\\' {
			if i == len(l)-1 {
				s.cont = true
				return
			}
			if top == 0 {
				s.word = append(s.word, l[i+1])
				s.quoted = true
			}
			i++
			continue
		}
		if top == '"' {
			switch {
			case c == '"':
				s.pop()
			case c == '$' && i+1 < len(l) && l[i+1] == '(':
				s.push('$')
				i++
			case c == '$' && i+1 < len(l) && l[i+1] == '{':
				s.push('{')
				i++
			case c == '`':
				s.push('`')
			}
			continue
		}
		base := top == 0
		switch c {
		case '\'':
			s.sq = true
			if base {
				s.quoted = true
			}
		case '"':
			s.push('"')
			if base {
				s.quoted = true
			}
		case '`':
			if top == '`' {
				s.pop()
			} else {
				s.push('`')
			}
			if base {
				s.quoted = true
			}
		case '$':
			switch {
			case i+1 < len(l) && l[i+1] == '(':
				s.push('$')
				i++
			case i+1 < len(l) && l[i+1] == '{':
				s.push('{')
				i++
			}
			if base {
				s.word = append(s.word, '$')
			}
		case '}':
			if top == '{' {
				s.pop()
			} else if base {
				s.word = append(s.word, c)
			}
		case '(':
			s.push('(')
		case ')':
			if top == '(' || top == '$' {
				s.pop()
				if len(s.stack) == 0 {
					s.endWord()
					s.cmdPos = true // after f() or a subshell or a case pattern
				}
			} else if base {
				s.endWord()
				s.cmdPos = true // a case pattern ends
			}
		case '#':
			if base && len(s.word) == 0 && !s.quoted {
				i = len(l) // a comment
			} else if base {
				s.word = append(s.word, c)
			}
		case '<':
			if base && strings.HasPrefix(l[i:], "<<<") {
				// A here-string (cmd <<< "$X") is a word for the command, not a here-document.
				s.endWord()
				i += 2
				continue
			}
			if base && strings.HasPrefix(l[i:], "<<") {
				rest := l[i+2:]
				tabs := strings.HasPrefix(rest, "-")
				rest = strings.TrimPrefix(rest, "-")
				rest = strings.TrimLeft(rest, " \t")
				end := 0
				for end < len(rest) && !strings.ContainsRune(" \t;&|()<>", rune(rest[end])) {
					end++
				}
				delim := strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(rest[:end])
				if delim != "" {
					s.heredocs = append(s.heredocs, heredoc{delim, tabs})
				}
				i = len(l) - len(rest) + end - 1
				s.endWord()
				continue
			}
			if base {
				s.endWord()
			}
		case ' ', '\t':
			if base {
				s.endWord()
			}
		case ';', '&', '|':
			if !base {
				continue
			}
			s.endWord()
			s.cmdPos = true
			if c != ';' && i+1 < len(l) && l[i+1] == c {
				i++ // && ||
				c = '&'
				if l[i] == '|' {
					c = '|'
				}
				lastOp = string(l[i]) + string(l[i])
			} else if c == ';' {
				lastOp = ""
			} else {
				lastOp = string(c)
			}
			if rest := strings.TrimSpace(l[i+1:]); rest != "" && !strings.HasPrefix(rest, "#") {
				lastOp = ""
			}
		default:
			if base {
				s.word = append(s.word, c)
			}
		}
	}
	if len(s.stack) == 0 {
		s.endWord()
		if s.fn == 2 {
			s.cont = true // function name, and its { on the next line
		}
		trimmed := strings.TrimSpace(l)
		if strings.HasSuffix(trimmed, "&&") || strings.HasSuffix(trimmed, "||") || (strings.HasSuffix(trimmed, "|") && lastOp != "") {
			s.cont = true
		}
	}
}

var (
	funcRE   = regexp.MustCompile(`^(?:function\s+)?[A-Za-z_][\w.:-]*\s*\(\s*\)|^function\s+[A-Za-z_][\w.:-]*\s*(?:\{|#|$)`)
	assignRE = regexp.MustCompile(`^[A-Za-z_]\w*(?:\[[^\]]*\])?\+?=`)
	// stateWords are the commands that set state for the ones after them.
	stateWords = []string{"set", "shopt", "umask", "export", "unset", "cd", "source", ".", "readonly", "alias", "ulimit", "declare", "typeset", "local", "pushd", "popd"}
	// pureCommands are commands that can run again in every step without
	// harm: they only read.
	// unstable are variables whose value differs between steps.
	unstableRE = regexp.MustCompile(`\$(?:\{?(?:RANDOM|SRANDOM|SECONDS|EPOCHSECONDS|EPOCHREALTIME|BASHPID)\b|\$|\{\$\})`)
)

// scriptDirRE finds the script's own folder being asked for: dirname of $0 or
// of BASH_SOURCE, the first line of many scripts.
var scriptDirRE = regexp.MustCompile(`dirname\s+["']?\$\{?(?:0|BASH_SOURCE(?:\[\d\])?)\}?["']?`)

// portMapRE is a port mapping such as -p8080:80, which is not a password.
var portMapRE = regexp.MustCompile(`^\s-p[\d.]*\d(?::\d+){1,2}(?:/\w+)?$`)

// hasSubstitution says text has a command substitution, $( ) or backticks,
// outside single quotes. $(( )) is arithmetic, not a command.
func hasSubstitution(text string) bool {
	t := blankSingles(text)
	if strings.Contains(t, "`") {
		return true
	}
	for i := 0; i+1 < len(t); i++ {
		if t[i] == '$' && t[i+1] == '(' && !strings.HasPrefix(t[i:], "$((") {
			return true
		}
	}
	return false
}

// classify says what a complete command is: state for the commands after it
// (prelude), or a step. It refuses what can't be carried.
func classify(text string, words []string, line int) (prelude bool, err error) {
	t := strings.TrimSpace(text)
	first := strings.Fields(t)
	if len(first) == 0 {
		return false, nil
	}
	w := first[0]
	switch w {
	case "trap":
		return false, fmt.Errorf("line %d: trap: a trap would fire at the end of every step, not the script. Do the cleanup in a step of its own, or leave the trap out", line)
	case "exec":
		return false, fmt.Errorf("line %d: exec replaces the shell the script runs in, which each step has to itself. Remove it, or make the command a step without exec", line)
	case "read":
		return false, fmt.Errorf("line %d: read waits for input from a person, and the steps run with nobody there. Use a parameter for the value", line)
	case "shift", "getopts":
		return false, fmt.Errorf("line %d: %s changes the script's arguments for the commands after it, and each step runs in a shell of its own with the arguments as given. Take the values as parameters instead", line, w)
	case "exit":
		if t == "exit" || t == "exit 0" {
			return false, nil // the end of the script: dropped if it is the last command
		}
		return false, fmt.Errorf("line %d: exit ends the script from the middle: use the commands' own exit statuses, or an if block around the rest", line)
	}
	if name, _, _, ok := selfDefault(t); ok && w == ":" && name != "" {
		return true, nil // : "${X:=default}", on its own, sets a default and does nothing else
	}
	if !funcRE.MatchString(t) && definesFunction(t) {
		// A definition kept as state is given to every step after it. One inside another command (after &&,
		// in an if or a loop) exists only while that command runs, so a later call of it would fail.
		return false, fmt.Errorf("line %d: a function defined inside another command (after && or ||, in an if, for or while) exists only while that command runs, and the steps after it can't call it. Put the definition on a line of its own, and the condition around the call", line)
	}
	isState := slices.Contains(stateWords, w) || funcRE.MatchString(t) || assignOnly(words)
	if !isState {
		return false, nil
	}
	if funcRE.MatchString(t) {
		return true, nil
	}
	if strings.Contains(t, "<(") || strings.Contains(t, ">(") {
		return false, fmt.Errorf("line %d: a process substitution runs again in every step, and what it makes is gone by the next. Put it and the commands that use it in one { ... } block", line)
	}
	if m := unstableRE.FindString(t); m != "" && w != "set" {
		return false, fmt.Errorf("line %d: %s has a different value in each step, so the steps would not agree. Put it and the commands that use it in one { ... } block, or make a step that writes the value to a file", line, m)
	}
	// A command in the value would run again in every step, with its own result,
	// and so can't be carried: no command is safe to repeat in all cases (even a
	// date differs between steps and across a resume).
	if scriptDirRE.MatchString(t) {
		return false, fmt.Errorf("line %d: this goes to the script's own folder, which the tool doesn't have: its steps run in the folder you start it from, and $0 is only the script's file name. Take the folder as a parameter instead (cd \"$WORKDIR\", or an absolute path), or start the tool from that folder and remove the line", line)
	}
	if hasSubstitution(t) {
		return false, fmt.Errorf("line %d: a value made by a command can't be shared between steps, since each step is its own shell and the command would run again in every one, with its own result. Put it and the commands that use it in one { ... } block, or make it a step that writes the value to a file", line)
	}
	if w == "cd" || w == "source" || w == "." || w == "pushd" || w == "popd" {
		// cd dir || exit 1 is state; cd dir && make deploy is a command.
		if strings.Contains(t, "&&") || strings.Contains(t, ";") || strings.Contains(t, "|") && !strings.Contains(t, "||") {
			return false, nil
		}
		if _, tail, ok := strings.Cut(t, "||"); ok {
			tail = strings.TrimSpace(tail)
			if !strings.HasPrefix(tail, "exit") && !strings.HasPrefix(tail, "return") && !strings.HasPrefix(tail, "{") {
				return false, nil
			}
		}
	}
	return true, nil
}

// nestedFuncRE finds a function definition after something else in a command: after a ; & | ( or {, or the
// word then, do or else. function name { and name() { are both definitions.
var nestedFuncRE = regexp.MustCompile(`(?:[;&|({]|\b(?:then|do|else)\b)\s*(?:function\s+[A-Za-z_][\w.:-]*\s*(?:\(\s*\))?|[A-Za-z_][\w.:-]*\s*\(\s*\))\s*\{`)

// definesFunction says a command that is not itself a definition has one inside it.
func definesFunction(text string) bool {
	return nestedFuncRE.MatchString(blankQuoted(text))
}

// assignOnly says every word of the command is an assignment, as in A=1 B=2.
func assignOnly(words []string) bool {
	if len(words) == 0 {
		return false
	}
	for _, w := range words {
		if !assignRE.MatchString(w) {
			return false
		}
	}
	return true
}

var (
	// credentialName is a variable name that looks like a credential: it is
	// never made a parameter, whose value goes into the audit log and the plan.
	credentialName = regexp.MustCompile(`(?i)(pass(word|wd|phrase)?|secret|token|credential|api_?key|access_?key|private_?key|priv_?key|(encryption|signing|master|license|ssh|gpg|hmac)_?key|auth|cert(ificate)?_?key|(^|_)(key|pwd|pw|psw|pswd|pat|dsn|jwt|otp|totp|mfa|hmac|creds?|signing)($|_)|bearer|webhook|cookie|session|conn(ection)?_?str|(database|db)_?url)`)
	varRE          = regexp.MustCompile(`\$(?:([A-Za-z_]\w*)|\{[#!]?([A-Za-z_]\w*)([^}]*)\}|(\d)|\{(\d+)([^}]*)\})`)
	// destructiveRE are commands that change or remove what a path names: a
	// variable used in one of them is required, never empty.
	destructiveRE = regexp.MustCompile(`(?:^|[\s;&|({])(?:rm|mv|cp|rsync|chmod|chown|chgrp|ln|dd|mkfs|truncate|shred|unlink|rmdir|tee|kill|pkill|systemctl|service|docker|kubectl|git|sudo)\b`)
	// argsRE is all of the script's arguments at once.
	argsRE = regexp.MustCompile(`\$(?:[@*#]|\{[@*#]\})`)
	// An element is set by name[i]=value, which sets the array name.
	assignedRE = regexp.MustCompile(`(?:^|[\s;&|({])(?:(?:export|local|declare|typeset|readonly)\s+(?:-\w+\s+)*)?([A-Za-z_]\w*)(?:\[[^\]]*\])?\+?=`)
	// arrayDeclRE declares arrays: typeset -A m, declare -a list other. What it names is set, as an array is, even
	// before it has an element.
	arrayDeclRE = regexp.MustCompile(`(?:^|[\s;&|({])(?:local|declare|typeset|readonly)\s+(?:-\w+\s+)*-\w*[aA]\w*((?:\s+[A-Za-z_]\w*)+)`)
	// arrayReadRE is a read of an element or of the whole array: ${m[a]}, ${#m[@]}, ${!m[@]}. zshElementRE is zsh's $m[a].
	arrayReadRE  = regexp.MustCompile(`\$\{[#!]?([A-Za-z_]\w*)\[`)
	zshElementRE = regexp.MustCompile(`\$([A-Za-z_]\w*)\[`)
	loopVarRE    = regexp.MustCompile(`\b(?:for|select)\s+([A-Za-z_]\w*)\b|\bread\s+(?:-\w+\s+)*([A-Za-z_]\w*)|\bgetopts\s+\S+\s+([A-Za-z_]\w*)`)
	// shellVars are variables the shell or the environment normally has.
	shellVars = map[string]bool{
		"HOME": true, "PATH": true, "USER": true, "LOGNAME": true, "PWD": true, "OLDPWD": true, "SHELL": true, "TERM": true,
		"LANG": true, "LC_ALL": true, "TMPDIR": true, "HOSTNAME": true, "RANDOM": true, "IFS": true, "UID": true, "EUID": true,
		"PPID": true, "SECONDS": true, "LINENO": true, "BASH_SOURCE": true, "BASH_VERSION": true, "FUNCNAME": true, "OPTIND": true,
		"OPTARG": true, "REPLY": true, "PIPESTATUS": true, "HOSTTYPE": true, "OSTYPE": true, "MACHTYPE": true, "EDITOR": true,
		"DISPLAY": true, "TZ": true, "PS1": true, "CI": true, "SSH_AUTH_SOCK": true, "BASH_REMATCH": true, "BASH": true,
		// Names that only one shell sets and that no runbook means for a variable of its own: bash's own prefix,
		// zsh's and ksh's version. The plain names each shell sets are in shellOwn, keyed by the shell the script names.
		"BASH_VERSINFO": true, "BASH_ARGV": true, "BASH_ARGC": true, "BASH_LINENO": true, "BASH_COMMAND": true, "BASH_ENV": true,
		"BASH_SUBSHELL": true, "BASHPID": true, "BASHOPTS": true, "KSH_VERSION": true,
		"ZSH_VERSION": true, "ZSH_NAME": true, "ZSH_ARGZERO": true, "ZSH_EVAL_CONTEXT": true, "ZSH_SUBSHELL": true, "ZSH_PATCHLEVEL": true,
		"ZSH_EXECUTION_STRING": true, "ZSH_SCRIPT": true,
		// What a machine, a login or a terminal commonly exports: a parameter takes the environment's variable of its
		// name when its flag is left out, so one of these would always be filled in silently.
		"NAME": true, "USERNAME": true, "COMPUTERNAME": true, "LANGUAGE": true, "LC_CTYPE": true, "LC_MESSAGES": true,
		"LC_COLLATE": true, "LC_TIME": true, "LC_NUMERIC": true, "LC_MONETARY": true, "SHLVL": true, "COLUMNS": true,
		"LINES": true, "TERM_PROGRAM": true, "COLORTERM": true, "MAIL": true, "PAGER": true, "VISUAL": true, "TEMP": true,
		"TMP": true, "SUDO_USER": true, "SUDO_UID": true, "SUDO_GID": true, "SSH_CLIENT": true, "SSH_CONNECTION": true, "SSH_AGENT_PID": true, "SSH_ORIGINAL_COMMAND": true, "SSH_ASKPASS": true,
		"SSH_TTY": true, "XDG_RUNTIME_DIR": true, "XDG_SESSION_ID": true, "XDG_SESSION_TYPE": true, "XDG_DATA_DIRS": true,
		"XDG_CONFIG_DIRS": true, "XDG_CURRENT_DESKTOP": true, "DBUS_SESSION_BUS_ADDRESS": true, "LS_COLORS": true,
		"LESS": true, "MANPATH": true, "HISTSIZE": true, "HISTFILE": true, "HISTFILESIZE": true, "WAYLAND_DISPLAY": true, "_": true,
	}
)

// shellOwn are the names a shell sets that another shell's script may use for a variable of its own
// (VENDOR, TTY, GID, HOST, path, GROUPS...): they are the shell's in a script that names that shell, by its
// manual, and a parameter in another's, or in one that names none (sh, dash).
var shellOwn = func() map[string]map[string]bool {
	set := func(lists ...[]string) map[string]bool {
		m := map[string]bool{}
		for _, l := range lists {
			for _, n := range l {
				m[n] = true
			}
		}
		return m
	}
	// bash, ksh and zsh all set these.
	common := []string{"CDPATH", "HISTCMD", "MAILCHECK", "MAILPATH", "PS2", "PS3", "PS4", "TMOUT"}
	// zsh and ksh set these.
	zshKsh := []string{"ERRNO", "FPATH"}
	bash := []string{"GROUPS", "DIRSTACK", "EPOCHSECONDS", "EPOCHREALTIME", "SRANDOM", "SHELLOPTS", "COMP_WORDS", "COMP_CWORD", "COMP_LINE", "COMP_POINT"}
	zsh := []string{
		"ARGC", "CPUTYPE", "EGID", "GID", "HOST", "TRY_BLOCK_ERROR", "TRY_BLOCK_INTERRUPT", "TTY", "TTYIDLE", "VENDOR", "WORDCHARS", "ZDOTDIR",
		"argv", "path", "fpath", "cdpath", "manpath", "mailpath", "module_path", "fignore", "psvar", "status", "pipestatus", "signals",
		"options", "parameters", "commands", "aliases", "galiases", "saliases", "functions", "builtins", "dirstack", "history",
		"historywords", "jobdirs", "jobstates", "jobtexts", "nameddirs", "reswords", "userdirs", "widgets", "funcstack", "funcfiletrace",
		"funcsourcetrace", "functrace", "zsh_eval_context",
	}
	return map[string]map[string]bool{
		"bash": set(common, bash),
		"ksh":  set(common, zshKsh),
		"zsh":  set(common, zshKsh, zsh),
	}
}()

// machineVarPrefixes start the names of what a machine, a login or a terminal exports
// (XDG_RUNTIME_DIR, LC_TIME, SUDO_USER...): a name with one is the machine's, not the script's
// setting, so it never becomes a parameter. SSH_ is not one: a runbook's own SSH_HOST and SSH_USER
// are settings, and only the names ssh and its agent set are in shellVars.
var machineVarPrefixes = []string{"XDG_", "LC_", "SUDO_"}

// isShellVar says the name is one the shell the script names, or the environment, normally has.
func isShellVar(name, interp string) bool {
	if shellVars[name] || shellOwn[shellFamily(interp)][name] {
		return true
	}
	for _, p := range machineVarPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

var (
	selfAssignRE  = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_]\w*)=(.*)$`)
	selfColonRE   = regexp.MustCompile(`^:\s+(.*)$`)
	selfDefaultRE = regexp.MustCompile(`^\$\{([A-Za-z_]\w*)(:?)([-=])(.*)\}$`)
	// selfPrefixRE starts a default from the variable itself; moreRE is what follows it
	// when the line does something else too (a second assignment, a command).
	selfPrefixRE = regexp.MustCompile(`^"?\$\{([A-Za-z_]\w*):?[-=]`)
	moreRE       = regexp.MustCompile(`\}\s*(?:;|&&|\|\|?)|\}"?\s+[A-Za-z_]\w*=`)
)

// selfDefault reads a line that gives a variable a default from itself: X=${X:-d},
// X="${X:-d}", export X=${X:-d}, : "${X:=d}", with the colon or without. name is the variable,
// "" when the line is not of that kind. def is the default, and ok says the line is one the
// importer makes a parameter of: the colon form (an empty value counts as no value, as it does
// for the parameter) with a plain default, which has no $, backtick, backslash, quote or }, and
// no space unless the whole value is quoted. When ok is false, why says what is left as it is.
func selfDefault(text string) (name, def, why string, ok bool) {
	t := strings.TrimSpace(stripComments(text))
	var value string
	colonCommand := false
	if m := selfAssignRE.FindStringSubmatch(t); m != nil {
		name, value = m[1], m[2]
	} else if m := selfColonRE.FindStringSubmatch(t); m != nil {
		value, colonCommand = m[1], true
	} else {
		return "", "", "", false
	}
	quoted := len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"'
	if quoted {
		value = value[1 : len(value)-1]
	}
	m := selfDefaultRE.FindStringSubmatch(value)
	if m == nil {
		// A line that starts like a default and does something else after it (X=${X:-d}; Y=1)
		// is left alone, and says why.
		if p := selfPrefixRE.FindStringSubmatch(value); p != nil && (colonCommand || p[1] == name) {
			return p[1], "", "the line does more than give the default", false
		}
		return "", "", "", false
	}
	if (!colonCommand && m[1] != name) || (colonCommand && m[3] != "=") {
		return "", "", "", false
	}
	name, def = m[1], m[4]
	switch {
	case m[2] == "":
		return name, def, "its form ${" + name + m[3] + "...} treats an empty value as set, which a parameter does not", false
	case moreRE.MatchString(def):
		return name, def, "the line does more than give the default", false
	case strings.ContainsAny(def, "$`\\'\"}") || (!quoted && strings.ContainsAny(def, " \t")):
		return name, def, "its default is computed or quoted, not a plain value", false
	}
	return name, def, "", true
}

// blankSingles replaces what is inside single quotes with spaces, so that a
// $ there is not read as a variable.
func blankSingles(text string) string {
	var b strings.Builder
	dq, sq := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case sq:
			if c == '\'' {
				sq = false
				b.WriteByte(c)
			} else if c == '\n' {
				b.WriteByte(c)
			} else {
				b.WriteByte(' ')
			}
		case c == '\\' && i+1 < len(text):
			b.WriteByte(c)
			i++
			b.WriteByte(text[i])
		case c == '"':
			dq = !dq
			b.WriteByte(c)
		case c == '\'' && !dq:
			sq = true
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// blankQuoted replaces what is inside quotes, single or double, with spaces, so that
// the words of a message are not read as commands or assignments.
func blankQuoted(text string) string {
	var b strings.Builder
	var q byte // the quote that is open, or 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case q == 0 && c == '\\' && i+1 < len(text):
			b.WriteByte(c)
			i++
			b.WriteByte(text[i])
		case q == 0 && (c == '"' || c == '\''):
			q = c
			b.WriteByte(c)
		case q != 0 && c == q:
			q = 0
			b.WriteByte(c)
		case q == '"' && c == '\\' && i+1 < len(text):
			b.WriteString("  ")
			i++
		case q != 0 && c != '\n':
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// stripComments removes the comments of shell text (a # that begins a word, to the end of the
// line) that are outside quotes, so that an apostrophe in one ("# don't touch it") does not open
// a quote that swallows the script after it.
func stripComments(text string) string {
	var b strings.Builder
	var q byte // the quote that is open, or 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\\' && q != '\'' && i+1 < len(text):
			b.WriteByte(c)
			i++
			b.WriteByte(text[i])
		case q == 0 && (c == '"' || c == '\''):
			q = c
			b.WriteByte(c)
		case q != 0 && c == q:
			q = 0
			b.WriteByte(c)
		case q == 0 && c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|(", text[i-1]) >= 0):
			for i < len(text) && text[i] != '\n' {
				i++
			}
			i-- // the newline stays
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// shellCode is the command as the shell would run it: without here-document bodies and comments.
func shellCode(text string, bodies []int) string {
	return stripComments(blankBodies(text, bodies))
}

// shellReads is what the command reads, to find its variables: its code with single-quoted text
// blanked, and the bodies of its here-documents, which expand variables as they are.
func shellReads(text string, bodies []int) string {
	var body []string
	if len(bodies) > 0 {
		lines := strings.Split(text, "\n")
		for _, n := range bodies {
			if n >= 0 && n < len(lines) {
				body = append(body, lines[n])
			}
		}
	}
	return blankSingles(shellCode(text, bodies)) + "\n" + strings.Join(body, "\n")
}

// blankBodies replaces the lines of the command that are here-document bodies (the
// scanner found them) with empty ones: what is in them is text for the command, not shell.
func blankBodies(text string, bodies []int) string {
	if len(bodies) == 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	for _, n := range bodies {
		if n >= 0 && n < len(lines) {
			lines[n] = ""
		}
	}
	return strings.Join(lines, "\n")
}

// findParams reads the variables the script reads and never sets: its
// arguments, and the names it expects the caller to provide. A name that looks
// like a credential is not one. A parameter is required when the script would
// stop without it (set -u and no default, or ${X:?}), and when it is used in a
// command that changes or removes something, where an empty value could do
// harm the script would not have done.
func (d *scriptDraft) findParams(reads, code []string) {
	all := strings.Join(reads, "\n")
	// A prelude line that gives a variable a default from itself (X=${X:-staging}) makes the
	// variable a parameter with that default, and is not an assignment: it is left out of
	// what sets variables, unless the variable is set some other way too.
	kept := func(name, why string) {
		for _, k := range d.Kept {
			if k.Var == name {
				return // one note for a variable: the first reason is the cause of the rest
			}
		}
		d.Kept = append(d.Kept, keptVar{name, why})
	}
	addSecret := func(name string) {
		if !slices.Contains(d.Secrets, name) {
			d.Secrets = append(d.Secrets, name)
		}
	}
	defaults, defaultLine := map[string]string{}, map[int]string{}
	for i, p := range d.Prelude {
		name, def, why, ok := selfDefault(p.Text)
		switch {
		case name == "":
			continue
		case ok && isShellVar(name, d.Interp):
			kept(name, "the shell has it, so it is left to the script")
		case ok && credentialName.MatchString(name):
			// stays in the environment, as any credential does, and the import says so
			addSecret(name)
		case !ok:
			kept(name, why)
		default:
			if _, twice := defaults[name]; twice {
				kept(name, "the script gives it a default more than once")
				continue
			}
			defaults[name], defaultLine[i] = def, name
		}
	}
	var settingLines, readLines []string
	for i := range code {
		if defaultLine[i] == "" {
			settingLines, readLines = append(settingLines, code[i]), append(readLines, reads[i])
		}
	}
	// Only what the shell would run counts as setting a variable: not the words of
	// a message (`echo "hint: set HOST=web1"`) or the text of a here-document.
	setting := strings.Join(settingLines, "\n")
	assigned := map[string]bool{}
	for _, m := range assignedRE.FindAllStringSubmatch(setting, -1) {
		assigned[m[1]] = true
	}
	for _, m := range arrayDeclRE.FindAllStringSubmatch(setting, -1) {
		for n := range strings.FieldsSeq(m[1]) {
			assigned[n] = true
		}
	}
	// An array is not a parameter, set or only read: the environment can't carry one, and a name
	// that is read by subscript is an array. In zsh $m[a] is an element too; in other shells it is $m and text.
	for _, m := range arrayReadRE.FindAllStringSubmatch(all, -1) {
		assigned[m[1]] = true
	}
	if d.Interp == "zsh" {
		for _, m := range zshElementRE.FindAllStringSubmatch(all, -1) {
			assigned[m[1]] = true
		}
	}
	for _, m := range loopVarRE.FindAllStringSubmatch(setting, -1) {
		for _, n := range m[1:] {
			if n != "" {
				assigned[n] = true
			}
		}
	}
	for _, m := range regexp.MustCompile(`\$\{([A-Za-z_]\w*):?=`).FindAllStringSubmatch(strings.Join(readLines, "\n"), -1) {
		assigned[m[1]] = true
	}
	for name := range defaults {
		if assigned[name] {
			kept(name, "the script sets it some other way too") // and it is no parameter: it is assigned
		}
	}
	setU := false
	for _, p := range d.Prelude {
		if regexp.MustCompile(`^set\s+(?:-\w*u|.*-o\s+nounset)`).MatchString(p.Text) {
			setU = true
		}
	}
	// The variables a command that changes something uses are required.
	destructive := map[string]bool{}
	for _, bt := range reads {
		for line := range strings.SplitSeq(bt, "\n") {
			if !destructiveRE.MatchString(line) {
				continue
			}
			for _, m := range varRE.FindAllStringSubmatch(line, -1) {
				destructive[cmpFirst(m[1], m[2], m[4], m[5])] = true
			}
		}
	}
	defaulted := func(rest string) bool {
		return strings.HasPrefix(rest, ":-") || strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, ":=") || strings.HasPrefix(rest, ":+")
	}
	type use struct{ required, hasDefault bool }
	uses := map[string]*use{}
	var order []string
	for _, m := range varRE.FindAllStringSubmatch(all, -1) {
		name, rest := m[1], ""
		switch {
		case name != "":
		case m[2] != "":
			name, rest = m[2], m[3]
		case m[4] != "":
			name = m[4]
		default:
			name, rest = m[5], m[6]
		}
		if name == "0" {
			continue
		}
		positional := name[0] >= '0' && name[0] <= '9'
		if !positional && (assigned[name] || isShellVar(name, d.Interp)) {
			continue
		}
		u := uses[name]
		if u == nil {
			u = &use{}
			uses[name] = u
			order = append(order, name)
		}
		if strings.HasPrefix(rest, ":?") || strings.HasPrefix(rest, "?") {
			u.required = true
		}
		if defaulted(rest) {
			u.hasDefault = true
		} else if setU {
			u.required = true // under set -u the script stops without it
		}
	}
	maxPos := 0
	var named []string
	for _, name := range order {
		if name[0] >= '0' && name[0] <= '9' {
			n, _ := strconv.Atoi(name)
			maxPos = max(maxPos, n)
		} else {
			named = append(named, name)
		}
	}
	for _, name := range named {
		if credentialName.MatchString(name) {
			addSecret(name)
			continue
		}
		u := uses[name]
		def, defaulted := defaults[name]
		// A setting with a default is never missing, whatever else the script does with it.
		p := scriptParam{Var: name, Flag: flagName(name), Required: !defaulted && (u.required || (destructive[name] && !u.hasDefault)), Default: def, Defaulted: defaulted}
		if slices.Contains(cli.ReservedFlagNames(), p.Flag) {
			p.Flag, p.Renamed = p.Flag+"-name", true // --target is a flag of every action: --target-name is the parameter
		}
		d.Params = append(d.Params, p)
	}
	for n := 1; n <= maxPos; n++ {
		name := strconv.Itoa(n)
		u := uses[name]
		req := u != nil && (u.required || (destructive[name] && !u.hasDefault))
		d.Params = append(d.Params, scriptParam{Var: name, Flag: "arg" + name, Positional: n, Required: req})
	}
}

// applySecrets makes each of names, a variable the script reads and the caller gives, a
// secret parameter: its flag takes a secret reference (default env:NAME), the step gets
// the variable from it at each run, and no record holds anything but the reference. A name that
// looks like a credential was not a parameter and now is one, since it was asked for.
func (d *scriptDraft) applySecrets(names []string) error {
	for _, name := range names {
		if !shellVarName.MatchString(name) {
			return fmt.Errorf("--secret %q: want a variable's name, such as DB_PASS", name)
		}
		i := slices.IndexFunc(d.Params, func(p scriptParam) bool { return p.Positional == 0 && p.Var == name })
		switch {
		case i >= 0 && d.Params[i].Secret:
			continue // asked for twice
		case i >= 0:
		case slices.Contains(d.Secrets, name):
			d.Secrets = slices.DeleteFunc(d.Secrets, func(n string) bool { return n == name })
			p := scriptParam{Var: name, Flag: flagName(name)}
			if slices.Contains(cli.ReservedFlagNames(), p.Flag) {
				p.Flag, p.Renamed = p.Flag+"-name", true
			}
			d.Params = append(d.Params, p)
			i = len(d.Params) - 1
		default:
			return fmt.Errorf("--secret %s: the script does not read $%s as something the caller gives (a variable it sets itself, or one that is not there, is not one)", name, name)
		}
		d.Params[i].Secret, d.Params[i].Required = true, false
		d.Params[i].Default, d.Params[i].Defaulted = "env:"+name, true
	}
	return nil
}

var shellVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// secretParams are the parameters that take a reference.
func (d *scriptDraft) secretParams() []scriptParam {
	var out []scriptParam
	for _, p := range d.Params {
		if p.Secret {
			out = append(out, p)
		}
	}
	return out
}

// cmpFirst is the first of the strings that isn't empty.
func cmpFirst(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// flagName is a parameter name from a variable: HOST_NAME is host-name.
func flagName(v string) string {
	return strings.ToLower(strings.ReplaceAll(v, "_", "-"))
}

// Literal secrets in a script: each is a kind and the pattern that finds it.
// Nothing here is a proof that a value is safe: it is a guard against copying
// one without saying. A pattern's group v is the value alone, where it has one
// (a recording replaces it), f the flag's name and n the variable's name.
var secretPatterns = []struct {
	kind string
	re   *regexp.Regexp
	// base is the name of the variable a recording gives the value, when the
	// kind has one name.
	base string
}{
	{"private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`), ""},
	{"cloud access key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), ""},
	{"token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|glpat-[A-Za-z0-9_-]{15,})`), ""},
	{"password in a URL", regexp.MustCompile(`://[^/\s:@'"]+:(?P<v>[^/\s@'"$]+)@`), ""},
	{"authorization header", regexp.MustCompile(`(?i)authorization:\s*(?:bearer|basic|token)\s+['"]?(?P<v>[^\s'"$]{8,})`), ""},
	{"password given with -p", regexp.MustCompile(`\s-p(?P<v>['"][^'"$]{3,}['"]|[^\s'"$-][^\s'"]{5,})`), ""},
	{"password or token as a flag", regexp.MustCompile(`(?i)\s--?(?P<f>password|passwd|token|secret|api-?key|access-?key)(?:\s+|=)['"]?(?P<v>[^\s'"$-][^\s'"]*)`), ""},
	{"password or token set to a literal", regexp.MustCompile(`(?i)\b(?P<n>[A-Za-z_]*(?:pass(?:word|wd)?|secret|token|api_?key|access_?key)\w*)=['"]?(?P<v>[^\s'"$)(][^\s'"]{2,})`), ""},
	{"password given as user:password", regexp.MustCompile(`(?i)\b(?:curl|wget|https?|xh)\b[^|;&\n]*?\s(?:-u|--user|--proxy-user)(?:\s+|=)['"]?[^\s:'"$]+:(?P<v>[^\s'"$]*[^\s'"$\d][^\s'"$]*)`), "PASSWORD"},
	{"password given to sshpass", regexp.MustCompile(`\bsshpass\s+(?:-\w+\s+)*?-p\s*['"]?(?P<v>[^\s'"$]+)`), "PASSWORD"},
	{"key or token in a header", regexp.MustCompile(`(?i)(?:-H|--header)[=\s]+['"]?[\w-]*(?:key|token|secret)[\w-]*:\s*(?P<v>[^\s'"$]{4,})`), "API_KEY"},
	{"password given to htpasswd", regexp.MustCompile(`\bhtpasswd\s+(?:-\w+\s+)*?-\w*b\w*\s+(?:-\w+\s+)*\S+\s+\S+\s+['"]?(?P<v>[^\s'"$]+)`), "PASSWORD"},
	{"password given with -a", regexp.MustCompile(`\bredis-cli\b[^|;&\n]*?\s-a\s+['"]?(?P<v>[^\s'"$]+)`), "PASSWORD"},
	{"password given to mongo", regexp.MustCompile(`\bmongo(?:sh|dump|restore|export|import)?\b[^|;&\n]*?\s(?:-p|--password)\s+['"]?(?P<v>[^\s'"$]+)`), "PASSWORD"},
	{"password or token in a quoted pair", regexp.MustCompile(`(?i)["']?(?:password|passwd|token|secret|api_?key|access_?key)["']?\s*:\s*["'](?P<v>[^"'$\s]{3,})["']`), ""},
	{"token given to vault login", regexp.MustCompile(`\bvault\s+login\s+(?:-\S+\s+)*(?P<v>[^\s'"$=-][^\s'"$=]*)(?:\s|$)`), "TOKEN"},
	{"password piped to sudo", regexp.MustCompile(`\becho\s+-?n?\s*['"]?(?P<v>[^\s'"$|]+)['"]?\s*\|\s*sudo\s+-S\b`), "PASSWORD"},
}

// findSecrets warns, by line and kind and never by the value, of what looks
// like a literal credential. It returns the lines it found.
func (d *scriptDraft) findSecrets(lines []string) map[int][]string {
	hits := map[int][]string{}
	for i, l := range lines {
		for _, p := range secretPatterns {
			if p.re.MatchString(l) && !onlyPortMaps(p.kind, p.re, l) {
				hits[i+1] = append(hits[i+1], p.kind)
				d.Warnings = append(d.Warnings, fmt.Sprintf("line %d may hold a %s: the script's text is copied as it is, so check it, and move the value to a secret (docs/guides/secrets.md) before committing", i+1, p.kind))
				break
			}
		}
	}
	return hits
}

// onlyPortMaps says the "-p" matches on a line are all port mappings, as in
// docker run -p8080:80.
func onlyPortMaps(kind string, re *regexp.Regexp, l string) bool {
	if kind != "password given with -p" {
		return false
	}
	for _, m := range re.FindAllString(l, -1) {
		if !portMapRE.MatchString(m) {
			return false
		}
	}
	return true
}

// parseScript turns a shell script into a draft. Nothing in it is run: it is
// only split into lines and cut into pieces.
func parseScript(source string, data []byte) (*scriptDraft, error) {
	if len(data) > maxScriptBytes {
		return nil, fmt.Errorf("the script is larger than %d KiB; split it into one per process", maxScriptBytes>>10)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("the script has a NUL byte, so it is not text")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("the script is not valid UTF-8")
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	lines := strings.Split(text, "\n")

	d := &scriptDraft{Source: source, Interp: "sh"}
	start := 0
	if shebang, ok := strings.CutPrefix(lines[0], "#!"); ok {
		interp := shebangShell(shebang)
		if interp == "" {
			return nil, fmt.Errorf("line 1: #!%s is not a shell", shebang)
		}
		d.Interp = interp
		start = 1
		// Flags on the #! line, such as -e, are state like a set line.
		if f := strings.Fields(shebang); len(f) > 1 {
			if flag := f[len(f)-1]; strings.HasPrefix(flag, "-") && strings.Trim(flag[1:], "euxo") == "" {
				d.Prelude = append(d.Prelude, preludeLine{"set " + flag, 1})
			}
		}
	} else if regexp.MustCompile(`\[\[ |\(\( |<\(|pipefail|\blocal\b|\bdeclare -[aA]|\bfunction\b`).MatchString(text) {
		d.Interp = "bash" // it uses what sh doesn't have
	}

	// A comment block at the top, before a blank line, is the script's title.
	i := start
	var pending []string // comment lines directly above the next command
	header := true
	for i < len(lines) {
		l := lines[i]
		trimmed := strings.TrimSpace(l)
		switch {
		case trimmed == "":
			if header && len(pending) > 0 && d.Title == "" {
				d.Title = pending[0]
				pending = nil
			}
			header = false
			pending = nil
			i++
			continue
		case strings.HasPrefix(trimmed, "#"):
			pending = append(pending, strings.TrimSpace(strings.TrimPrefix(trimmed, "#")))
			i++
			continue
		}
		inHeader := header
		header = false

		// A command, to its end.
		var sc scanner
		sc.cmdPos = true
		first := i
		var bodies []int // the lines of the command's here-document bodies, counting from its first line
		for ; i < len(lines); i++ {
			sc.line(lines[i])
			if len(sc.heredocs) > 0 {
				// The here-document's body goes with the command, unread.
				for len(sc.heredocs) > 0 {
					h := sc.heredocs[0]
					found := false
					for i++; i < len(lines); i++ {
						body := lines[i]
						if h.tabs {
							body = strings.TrimLeft(body, "\t")
						}
						if body == h.delim {
							found = true
							break
						}
						bodies = append(bodies, i-first)
					}
					if !found {
						return nil, fmt.Errorf("line %d: the here-document %q is never closed", first+1, h.delim)
					}
					sc.heredocs = sc.heredocs[1:]
				}
			}
			if sc.compound < 0 || sc.brace < 0 {
				return nil, fmt.Errorf("line %d: a closing fi, done, esac or } with nothing open", i+1)
			}
			if sc.complete() {
				i++
				break
			}
		}
		if !sc.complete() {
			what := "an open quote or bracket"
			switch {
			case sc.compound > 0:
				what = "an if, for, while or case that is never closed"
			case sc.brace > 0:
				what = "a { that is never closed (a group or function body on one line is written { command; }, with the ; before the })"
			case sc.cont:
				what = "a command that ends in a continuation"
			}
			return nil, fmt.Errorf("line %d: %s: this tool can't tell where the command ends. Check the script, or split the command", first+1, what)
		}
		cmd := strings.Join(lines[first:i], "\n")
		trimmed = strings.TrimRight(cmd, " \t\n")

		prelude, err := classify(trimmed, sc.list, first+1)
		if err != nil {
			return nil, err
		}
		if prelude {
			d.Prelude = append(d.Prelude, preludeLine{trimmed, first + 1})
			// A comment at the top that goes straight on to a line that sets state
			// (`set -euo pipefail`) is the script's header: no step is described by it.
			if inHeader && len(pending) > 0 && d.Title == "" {
				d.Title = pending[0]
			}
			pending = nil
			continue
		}
		step := scriptStep{Text: trimmed, Line: first + 1, Comment: pending, Prelude: len(d.Prelude), Bodies: bodies}
		step.Block = sc.compound == 0 && (openers[sc.firstWord] || sc.firstWord == "{" || strings.HasPrefix(trimmed, "("))
		if openers[sc.firstWord] || sc.firstWord == "{" || strings.HasPrefix(trimmed, "(") || sc.firstWord == "function" {
			step.Block = true
		}
		pending = nil
		d.Steps = append(d.Steps, step)
	}

	for n, st := range d.Steps[:max(len(d.Steps)-1, 0)] {
		if st.Text == "exit" || st.Text == "exit 0" {
			return nil, fmt.Errorf("line %d: exit ends the script from the middle: use the commands' own exit statuses, or an if block around the rest", d.Steps[n].Line)
		}
	}
	// A last bare exit is the end of the script, not a step.
	if n := len(d.Steps); n > 0 {
		if last := d.Steps[n-1]; last.Text == "exit" || last.Text == "exit 0" {
			d.Steps = d.Steps[:n-1]
		}
	}
	if len(d.Steps) == 0 {
		return nil, errors.New("no commands found: the script is empty, or only comments and settings")
	}
	if len(d.Steps) > maxScriptSteps {
		return nil, fmt.Errorf("the script has %d commands; at most %d are imported, so split it into one script per process", len(d.Steps), maxScriptSteps)
	}

	for _, st := range d.Steps {
		if m := argsRE.FindString(shellReads(st.Text, st.Bodies)); m != "" {
			return nil, fmt.Errorf("line %d: %s stands for all of the script's arguments, which this tool can't pass on one at a time. Use $1, $2... for the arguments the script takes", st.Line, m)
		}
	}
	if err := d.checkLostState(); err != nil {
		return nil, err
	}

	// Each line and step twice: what it reads, and what it does as the shell would run it (not
	// the words of a message, a comment or a here-document).
	var reads, code []string
	for _, p := range d.Prelude {
		reads = append(reads, shellReads(p.Text, nil))
		code = append(code, blankQuoted(shellCode(p.Text, nil)))
	}
	for _, s := range d.Steps {
		reads = append(reads, shellReads(s.Text, s.Bodies))
		code = append(code, blankQuoted(shellCode(s.Text, s.Bodies)))
	}
	d.findParams(reads, code)
	flags := map[string]string{} // parameter name -> the variable that has it
	for _, p := range d.Params {
		if first, ok := flags[p.Flag]; ok {
			return nil, fmt.Errorf("the variables %s and %s map to the same parameter name --%s; rename one in the script", first, p.Var, p.Flag)
		}
		flags[p.Flag] = p.Var
	}

	hits := d.findSecrets(lines)
	seen := map[string]bool{}
	for n := range d.Steps {
		s := &d.Steps[n]
		name := commentName(s.Comment)
		if name == "" {
			name = commandName(s.Text, n+1)
		}
		s.Name = uniqueName(name, seen)
		end := s.Line + strings.Count(s.Text, "\n")
		for line := s.Line; line <= end; line++ {
			for _, kind := range hits[line] {
				s.Notes = append(s.Notes, fmt.Sprintf("line %d may hold a %s: check it before committing", line, kind))
			}
		}
		if hasBackground(s.Text) {
			s.Notes = append(s.Notes, "a background job (&): the step ends when the command is started, not when the job is, and --resume can't tell it is still running")
			d.Warnings = append(d.Warnings, fmt.Sprintf("line %d starts a background job (&): its step ends when the job is started, not when it finishes", s.Line))
		}
	}
	return d, nil
}

var (
	cdRE     = regexp.MustCompile(`(?:^|[\s;&|{])(?:cd|pushd|popd)\s`)
	subRE    = regexp.MustCompile(`\$\([^()]*\)`)
	inlineRE = regexp.MustCompile(`(?:^|[\s;&|({])(?:(?:export|declare|typeset|readonly)\s+(?:-\w+\s+)*)?([A-Za-z_]\w*)\+?=`)
)

// checkLostState finds state a block or a chain of commands sets that the steps
// after it would not see, since each step is a shell of its own: a variable they
// read is refused, and a cd is warned about, naming the line.
func (d *scriptDraft) checkLostState() error {
	for n := range d.Steps {
		st := &d.Steps[n]
		if strings.HasPrefix(strings.TrimSpace(st.Text), "(") {
			continue // a subshell keeps its state to itself, as in the script
		}
		text := subRE.ReplaceAllString(blankQuoted(shellCode(st.Text, st.Bodies)), "") // what the shell runs, not the words of a message or a here-document
		for _, m := range inlineRE.FindAllStringSubmatchIndex(text, -1) {
			if m[0] == 0 || strings.TrimSpace(text[:m[0]]) == "" {
				continue // VAR=value command: the value is that command's own
			}
			name := text[m[2]:m[3]]
			for _, later := range d.Steps[n+1:] {
				if regexp.MustCompile(`\$\{?` + regexp.QuoteMeta(name) + `\b`).MatchString(shellReads(later.Text, later.Bodies)) {
					return fmt.Errorf("line %d: %s is set inside this command, and the step at line %d reads it: each step is a shell of its own, so it would be empty there. Set it on a line of its own above, outside any block or chain", st.Line, name, later.Line)
				}
			}
		}
		if raw := shellReads(st.Text, st.Bodies); scriptDirRE.MatchString(raw) || strings.Contains(raw, "BASH_SOURCE") {
			note := fmt.Sprintf("line %d uses the script's own path: here $0 is only the script's file name and the steps run in the folder the tool is started from, so a path made from it differs from the script's", st.Line)
			st.Notes = append(st.Notes, note)
			d.Warnings = append(d.Warnings, note)
		}
		if cdRE.MatchString(text) {
			note := fmt.Sprintf("line %d changes the directory inside a block or a chain: the steps after it don't run there, since each step is a shell of its own. Put the cd on a line of its own, or write paths in full", st.Line)
			st.Notes = append(st.Notes, note)
			d.Warnings = append(d.Warnings, note)
		}
	}
	return nil
}

// hasBackground says a command line ends a command with a lone &.
func hasBackground(text string) bool {
	for l := range strings.SplitSeq(text, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasSuffix(t, "&") && !strings.HasSuffix(t, "&&") && !strings.HasPrefix(t, "#") {
			return true
		}
	}
	return false
}

var commentSkip = map[string]bool{"a": true, "an": true, "the": true, "to": true, "of": true, "and": true}

// commentName is a short name for a step from the comment above it, which says what the
// step is for better than its first command (`if`, `cat`): its first words, without
// the small ones, at most 32 characters. It is "" when there is no comment, or when
// what is in it can't make a name (a word that may carry a credential, which a name
// must not).
func commentName(comment []string) string {
	if len(comment) == 0 {
		return ""
	}
	var words []string
	for _, w := range wordsRE.FindAllString(strings.ToLower(comment[0]), -1) {
		if commentSkip[w] {
			continue
		}
		if credentialName.MatchString(w) {
			return ""
		}
		words = append(words, w)
	}
	name := ""
	for _, w := range words[:min(len(words), 5)] {
		next := strings.TrimPrefix(name+"-"+w, "-")
		if len(next) > 32 {
			break // the name ends at the last word that fits, not one that comes after a gap
		}
		name = next
	}
	return name
}

var commandSkip = map[string]bool{"sudo": true, "time": true, "nohup": true, "exec": true, "command": true, "env": true, "nice": true}

// commandName is a short name for a step from its command: the first words,
// without flags, variables or paths. A block is named after what it starts.
func commandName(text string, n int) string {
	first, _, _ := strings.Cut(text, "\n")
	var words []string
	for _, f := range strings.Fields(first) {
		if len(words) == 0 && (assignRE.MatchString(f) || commandSkip[f]) {
			continue
		}
		if strings.ContainsAny(f, ":=@") || credentialName.MatchString(f) {
			continue // it may carry a credential, which a name must not
		}
		end := strings.HasSuffix(f, ";")
		f = strings.TrimSuffix(f, ";")
		if strings.ContainsAny(f, "|&;<>(){}") && len(words) > 0 {
			break
		}
		if strings.HasPrefix(f, "-") || f == "then" || f == "do" || f == "{" {
			continue
		}
		f = strings.Trim(f, "\"'`$(){};")
		if len(words) == 0 || strings.Contains(f, "/") {
			f = filepath.Base(f)
		}
		for _, w := range wordsRE.FindAllString(strings.ToLower(f), -1) {
			words = append(words, w)
		}
		if len(words) >= 4 || end {
			break
		}
	}
	name := strings.Join(words[:min(len(words), 4)], "-")
	if r := []rune(name); len(r) > 32 {
		name = string(r[:32])
	}
	name = strings.TrimRight(name, "-")
	if name == "" {
		return "step-" + strconv.Itoa(n)
	}
	return name
}

// bashArg is the shell text that gives a parameter's value to the script from
// the arguments it was started with: named variables first, then the script's
// own arguments. Nothing is pasted into the text. A value that is empty leaves
// the environment's own.
func (d *scriptDraft) paramPrelude() string {
	var named []scriptParam
	for _, p := range d.Params {
		if p.Positional == 0 && !p.Secret {
			named = append(named, p)
		}
	}
	if len(named) == 0 {
		return ""
	}
	var b strings.Builder
	for _, p := range named {
		// The value is the run's: set when it has one, and not there when it has none, so that
		// what the step sees is what the run records, never an outside variable's.
		fmt.Fprintf(&b, `if [ -n "$1" ]; then export %s="$1"; else unset %s; fi; shift`+"\n", p.Var, p.Var)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// valuesList is the Go list of the values passed to every step: the named
// variables, then the arguments up to the highest one the script uses.
func (d *scriptDraft) valuesList() string {
	var parts []string
	for _, p := range d.Params {
		if !p.Secret { // a secret reaches the step as a variable, never as an argument
			parts = append(parts, `v[`+strconv.Quote(p.Flag)+`]`)
		}
	}
	return strings.Join(parts, ", ")
}

func (d *scriptDraft) hasNamed() bool {
	for _, p := range d.Params {
		if p.Positional == 0 {
			return true
		}
	}
	return false
}

// scriptFile is the Go source of the action made from the script.
func (a action) scriptFile() string {
	d := a.Script
	fn := a.Func()
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	secrets := d.secretParams()
	w("package main\n\nimport (\n\t\"strings\"\n\n\t\"%s/cli\"\n\t\"%s/engine\"\n", modulePath, modulePath)
	if len(secrets) > 0 {
		w("\t\"%s/secret\"\n", modulePath)
	}
	w("\t\"%s/shell\"\n)\n\n", modulePath)
	w("%s%s %s %s\n\n", marker, a.System, a.Resource, a.Name)
	if d.Recorded {
		w("// %s is the %s %s %s action, recorded from a shell session: one step for each\n", fn, a.System, a.Resource, a.Name)
		w("// command that was typed, each running that command in %s (a step that is a\n// person's work, such as an editor, is a manual step). The steps have no checks yet,\n", d.Interp)
	} else {
		w("// %s is the %s %s %s action, imported from the script %s: one step for each\n", fn, a.System, a.Resource, a.Name, comment(d.Source))
		w("// command of it, each running that command in %s. The steps have no checks yet,\n", d.Interp)
	}
	w("// so a run does every step again that an earlier run didn't finish, and a dry run\n")
	w("// can't say what would change: lint lists them. Write a check for a step by filling\n")
	w("// in its Check: a command for the script's shell that exits 0 when the step's work is already done.\n")
	if len(d.Params) > 0 {
		w("//\n%s", commentLines(strings.ToUpper(parameterRecorded[:1])+parameterRecorded[1:]+".", 92))
	}
	w("func %s() cli.Action {\n\treturn cli.Action{\n\t\tName: %s,\n", fn, strconv.Quote(a.Name))
	if d.Title != "" {
		w("\t\tShort: %s,\n", strconv.Quote(d.Title))
	} else {
		w("\t\tShort: \"TODO: say what this action does\",\n")
	}
	stepArgs := "values"
	if len(secrets) > 0 {
		stepArgs = "values, secrets"
	}
	steps := func(indent, values string) {
		for n, s := range d.Steps {
			for _, c := range s.Comment {
				w("%s// %s\n", indent, comment(c))
			}
			// Where a step is from: a line of the script, or for a recording the step's place in
			// the action (the lines of the recording's own script are nobody's to find).
			from, note := fmt.Sprintf("%s line %d", comment(d.Source), s.Line), fmt.Sprintf("%s, line %d", comment(d.Source), s.Line)
			if d.Recorded {
				from = fmt.Sprintf("recorded step %d", n+1)
				note = from
			}
			w("%s// %s\n", indent, note)
			if s.Manual != "" {
				w("%s&engine.Manual{StepName: %s, Instruction: %s},\n", indent, strconv.Quote(s.Name), goString(s.Manual))
				continue
			}
			for _, n := range s.Notes {
				w("%s// check: %s\n", indent, comment(n))
			}
			w("%s%s{\n", indent, fn+"Step")
			w("%s\tName: %s,\n", indent, strconv.Quote(s.Name))
			if len(s.Comment) > 0 && s.Comment[0] != "" {
				w("%s\tDoes: %s,\n", indent, strconv.Quote(comment(s.Comment[0])))
			}
			w("%s\tRun:  %s,\n", indent, goString(s.Text))
			w("%s\tCheck: ``, // TODO: shell that exits 0 when this step's work is already done\n", indent)
			w("%s\tAbove: %d, From: %s,\n", indent, s.Prelude, strconv.Quote(from))
			w("%s}.Step(%s),\n", indent, strings.Replace(values, "values", stepArgs, 1))
		}
	}
	if len(d.Params) > 0 {
		w("\t\tParams: []cli.Param{\n")
		for _, p := range d.Params {
			usage := "the script's $" + p.Var
			if p.Positional > 0 {
				usage = "the script's argument $" + p.Var
			}
			if p.Secret {
				w("\t\t\t{Name: %s, Usage: %s, Default: %s, Validate: secret.RequireRef},\n", strconv.Quote(p.Flag),
					strconv.Quote("a secret reference to the script's $"+p.Var+", such as env:"+p.Var+", keychain:item or op://vault/item/field: the value is never recorded"), strconv.Quote(p.Default))
				continue
			}
			req := ""
			if p.Required {
				req = ", Required: true"
			}
			env := ""
			if p.Positional == 0 {
				// The environment's variable of the script's name, when the flag is left out.
				env = ", Env: " + strconv.Quote(p.Var)
				if p.Defaulted && p.Default != "" {
					env += ", Default: " + strconv.Quote(p.Default)
				}
			}
			w("\t\t\t{Name: %s, Usage: %s%s%s},\n", strconv.Quote(p.Flag), strconv.Quote(usage), env, req)
		}
		w("\t\t},\n\t\tBuild: func(v cli.Values) ([]engine.Step, error) {\n\t\t\tvalues := []string{%s}\n", d.valuesList())
		if len(secrets) > 0 {
			w("\t\t\t// A secret is a reference, given to the step as the variable the script reads: the run\n\t\t\t// holds the reference, and the step resolves it each time it runs.\n\t\t\tsecrets := map[string]string{\n")
			for _, p := range secrets {
				w("\t\t\t\t%s: v[%s],\n", strconv.Quote(p.Var), strconv.Quote(p.Flag))
			}
			w("\t\t\t}\n")
		}
		w("\t\t\treturn []engine.Step{\n")
		steps("\t\t\t\t", "values")
		w("\t\t\t}, nil\n\t\t},\n")
	} else {
		w("\t\tSteps: []engine.Step{\n")
		steps("\t\t\t", "nil")
		w("\t\t},\n")
	}
	w("\t}\n}\n\n")

	if len(d.Prelude) > 0 {
		w("// %sPrelude is the script's lines that set state for the commands after\n// them. A step gets only the lines above it in the script.\nvar %sPrelude = []string{\n", fn, fn)
		for _, p := range d.Prelude {
			if p.Line == 0 {
				w("\t// a secret the recording replaced by a variable: the run stops if it is not set\n\t%s,\n", goString(p.Text))
				continue
			}
			w("\t// line %d\n\t%s,\n", p.Line, goString(p.Text))
		}
		w("}\n\n")
	}
	if pp := d.paramPrelude(); pp != "" {
		w("// %sParams gives the shell the named parameters: the first arguments, each\n// set when it isn't empty, and not there when it is. What is left of the arguments is the script's own.\nconst %sParams = %s\n\n", fn, fn, goString(pp))
	}
	w("// %sStep is one command of the script. Run is its command. Check is a command that exits 0 when the step's\n", fn)
	w("// work is already done, so a run skips the step and a dry run can say what would change: leave it\n")
	w("// empty and the step has no check. Both run in %s with the script's own lines above the step\n", d.Interp)
	w("// and the parameters' values, so a check can use the script's variables (a directory it set, a\n")
	w("// host it was given), and with set -u an unset one makes the check fail, which reads as not done.\n")
	w("// A check runs in a dry run too. Above is how many of those lines come before the step, and From is\n")
	w("// where a failure says the step is from: leave both as they are.\n")
	w("type %sStep struct {\n\tName, Does, Run, Check, From string\n\tAbove int\n}\n\n", fn)
	w("// Step is the step to run: with the check when there is one, and the description when there is one.\n")
	if len(secrets) > 0 {
		w("func (s %sStep) Step(values []string, secrets map[string]string) engine.Step {\n", fn)
		w("\tst := &shell.Step{StepName: s.Name, ApplyArgv: %sSh(s.Above, s.Run, values...), From: s.From, Secrets: secrets, Resolver: &secret.Local{}}\n", fn)
	} else {
		w("func (s %sStep) Step(values []string) engine.Step {\n", fn)
		w("\tst := &shell.Step{StepName: s.Name, ApplyArgv: %sSh(s.Above, s.Run, values...), From: s.From}\n", fn)
	}
	w("\tif s.Check != \"\" {\n\t\tst.CheckArgv = %sSh(s.Above, s.Check, values...)\n\t}\n", fn)
	w("\tif s.Does != \"\" {\n\t\treturn engine.Purpose(st, s.Does)\n\t}\n\treturn st\n}\n\n")
	w("// %sSh is the command that runs cmd after the first n lines of the prelude, in\n// %s. The parameters' values are arguments to the shell, never part of its text.\n", fn, d.Interp)
	w("func %sSh(n int, cmd string, values ...string) []string {\n", fn)
	var parts []string
	if d.paramPrelude() != "" {
		parts = append(parts, fn+"Params")
	}
	switch {
	case len(parts) > 0 && len(d.Prelude) > 0:
		w("\tscript := strings.Join(append([]string{%sParams}, append(%sPrelude[:n:n], cmd)...), \"\\n\")\n", fn, fn)
	case len(parts) > 0:
		w("\tscript := strings.Join([]string{%sParams, cmd}, \"\\n\")\n\t_ = n\n", fn)
	case len(d.Prelude) > 0:
		w("\tscript := strings.Join(append(%sPrelude[:n:n], cmd), \"\\n\")\n", fn)
	default:
		w("\tscript := cmd\n\t_, _ = n, strings.TrimSpace\n")
	}
	w("\treturn append([]string{%s, \"-c\", script, %s}, values...)\n}\n", strconv.Quote(d.Interp), strconv.Quote(d.Source))
	return b.String()
}

// errexitIn reads the script's state lines for set -e and set +e, in any of their forms
// (set -euo pipefail, set -o errexit, set +e, set +o errexit...): whether it turns errexit on,
// and whether it turns it off. Nothing is run, so which commands run under which setting is
// not known: a script that has set +e anywhere may carry on where the action stops.
func errexitIn(d *scriptDraft) (on, off bool) {
	for _, p := range d.Prelude {
		f := strings.Fields(p.Text)
		if len(f) < 2 || f[0] != "set" {
			continue
		}
		for i, a := range f[1:] {
			switch {
			case a == "-o" || a == "+o":
				if i+2 < len(f) && f[i+2] == "errexit" {
					on, off = on || a == "-o", off || a == "+o"
				}
			case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "e"):
				on = true
			case strings.HasPrefix(a, "+") && strings.Contains(a, "e"):
				off = true
			}
		}
	}
	return on, off
}

// wrapLine is prefix and text as lines of at most width characters, the ones after the first
// indented by two spaces. A word longer than a line is a line of its own.
func wrapLine(prefix, text string, width int) string {
	var b strings.Builder
	line := prefix
	for _, w := range strings.Fields(text) {
		if len(line)+1+len(w) > width && strings.TrimSpace(line) != strings.TrimSpace(prefix) {
			b.WriteString(line + "\n")
			line = "  "
		}
		if strings.TrimSpace(line) == "" || line == prefix {
			line += w
		} else {
			line += " " + w
		}
	}
	return b.String() + line + "\n"
}

// parameterRecorded is the note about a parameter's value, which the action's file and
// zoidberg new --notes both carry.
const parameterRecorded = "a parameter's value is recorded in the audit log, runs and plans, whether it came from the flag or from the environment: if one of these holds a secret, it must not be a parameter: name the variable like a credential in the script (PASSWORD, TOKEN, SECRET, KEY...), which keeps it out of the record, or give the step Secrets from a target's secret reference (docs/guides/secrets.md); new --from --secret NAME makes a variable a parameter that takes a reference"

// commentLines is text as comment lines of at most width characters.
func commentLines(text string, width int) string {
	var b strings.Builder
	line := "//"
	for _, word := range strings.Fields(text) {
		if len(line)+1+len(word) > width && line != "//" {
			b.WriteString(line + "\n")
			line = "//"
		}
		line += " " + word
	}
	return b.String() + line + "\n"
}

// printScriptSummary is what zoidberg new --from a script (or record) prints after
// "created": a few short lines, the ones that need a look before a run. notes is the
// command that prints all of them (printScriptNotes).
func printScriptSummary(w io.Writer, d *scriptDraft, notes string) {
	manual := 0
	for _, s := range d.Steps {
		if s.Manual != "" {
			manual++
		}
	}
	if len(d.Params) > 0 {
		var ps []string
		for _, p := range d.Params {
			text := "--" + p.Flag
			var about []string
			if p.Renamed {
				about = append(about, "for $"+p.Var)
			}
			if p.Secret {
				about = append(about, "a secret reference, default "+p.Default)
			} else if p.Defaulted && p.Default != "" {
				about = append(about, "default "+p.Default)
			}
			if len(about) > 0 {
				text += " (" + strings.Join(about, ", ") + ")"
			}
			ps = append(ps, text)
		}
		fmt.Fprintf(w, "parameters: %s\n", strings.Join(ps, ", "))
		if len(d.secretParams()) < len(d.Params) {
			fmt.Fprintf(w, "values are recorded in runs and the audit log: keep secrets out of them (%s)\n", notes)
		}
	}
	for _, k := range d.Kept {
		fmt.Fprintf(w, "%s keeps its default: not a parameter (%s says why)\n", k.Var, notes)
	}
	if len(d.Secrets) > 0 {
		fmt.Fprintf(w, "%s: looks like a credential, so not a parameter: it stays in the environment\n", strings.Join(d.Secrets, ", "))
	}
	if manual == 1 {
		fmt.Fprintln(w, "1 manual step stops the run for a person")
	} else if manual > 1 {
		fmt.Fprintf(w, "%d manual steps stop the run for a person\n", manual)
	}
	for _, warn := range d.Warnings {
		fmt.Fprint(w, wrapLine("warning: ", warn, 90)) // --notes has the line whole
	}
	if on, off := errexitIn(d); !d.Recorded && len(d.Steps) > manual {
		switch {
		case off:
			fmt.Fprintln(w, "unlike the script, a failing command stops the action (the script has set +e)")
		case !on:
			fmt.Fprintln(w, "unlike the script, a failing command stops the action (the script has no set -e)")
		}
	}
	if len(d.Steps) > manual {
		fmt.Fprintln(w, "no checks yet: without a Check, a new run does every step again (zoidberg lint lists them)")
	}
	fmt.Fprintln(w, "next: check the draft for anything not to commit, then: go run . docs > DOCS.md")
}

// printScriptNotes says what the new action is and isn't, and what to check,
// after zoidberg new --from a script.
func printScriptNotes(w io.Writer, d *scriptDraft) {
	manual := 0
	for _, s := range d.Steps {
		if s.Manual != "" {
			manual++
		}
	}
	fmt.Fprintf(w, "each step runs its command in %s, with no check yet: lint lists the %s without one, and until they have one a run does every step again that an earlier run didn't finish, and a dry run can't say what would change\n", d.Interp, plural(len(d.Steps)-manual, "step"))
	if manual > 0 {
		if manual == 1 {
			fmt.Fprintln(w, "1 manual step stops the run for a person: it stands for an interactive session of the recording, where the work was done by hand")
		} else {
			fmt.Fprintf(w, "%d manual steps stop the run for a person: they stand for the interactive sessions of the recording, where the work was done by hand\n", manual)
		}
	}
	if d.Recorded {
		fmt.Fprintln(w, "a step that fails stops the run: the commands that failed while recording are not in it")
	} else {
		fmt.Fprintln(w, "a step that fails stops the run, as with set -e, whether or not the script had it: a command whose failure the script ignored now stops the action there")
	}
	if len(d.Prelude) > 0 {
		if len(d.Prelude) == 1 {
			fmt.Fprintln(w, "1 line that sets state (set, cd, export, an assignment, a function) is not a step: each step below it gets it")
		} else {
			fmt.Fprintf(w, "%d lines that set state (set, cd, export, assignments, functions) are not steps: each step gets the ones above it in the script\n", len(d.Prelude))
		}
	}
	if len(d.Params) > 0 {
		var flags []string
		for _, p := range d.Params {
			flags = append(flags, "--"+p.Flag)
		}
		var defaulted []string
		named := false
		for _, p := range d.Params {
			named = named || p.Positional == 0
			if p.Defaulted && p.Default != "" {
				defaulted = append(defaulted, "--"+p.Flag+" has the default "+p.Default)
			}
		}
		hasSetting := false
		for _, p := range d.Params {
			hasSetting = hasSetting || p.Defaulted
		}
		if hasSetting {
			fmt.Fprintf(w, "the settings the script gives a default and the variables it reads and never sets are parameters: %s\n", strings.Join(flags, ", "))
		} else {
			fmt.Fprintf(w, "the variables the script reads and never sets are parameters: %s\n", strings.Join(flags, ", "))
		}
		if len(defaulted) > 0 {
			fmt.Fprintf(w, "%s\n", strings.Join(defaulted, ", "))
		}
		if named {
			fmt.Fprintln(w, "when a flag is left out a parameter takes the environment variable of the script's name, then its default: the run records the value the steps get")
		}
		for _, p := range d.Params {
			if p.Renamed {
				fmt.Fprintf(w, "the variable %s is the parameter --%s, since --%s is a flag every action has: the script still sees $%s\n", p.Var, p.Flag, strings.TrimSuffix(p.Flag, "-name"), p.Var)
			}
		}
		fmt.Fprintln(w, parameterRecorded)
	}
	for _, k := range d.Kept {
		fmt.Fprintf(w, "%s gives itself a default and is not a parameter: %s\n", k.Var, k.Why)
	}
	if len(d.Secrets) > 0 {
		if len(d.Secrets) == 1 {
			fmt.Fprintf(w, "%s looks like a credential and is not a parameter: it stays in the environment of the run, or give a step Secrets from a target's secret reference (docs/guides/secrets.md)\n", d.Secrets[0])
		} else {
			fmt.Fprintf(w, "%s look like credentials and are not parameters: they stay in the environment of the run, or give a step Secrets from a target's secret reference (docs/guides/secrets.md)\n", strings.Join(d.Secrets, ", "))
		}
	}
	for _, warn := range d.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warn)
	}
	fmt.Fprintln(w, "next: check the draft for anything that must not be committed, then update the docs: go run . docs > DOCS.md")
}
