package cli

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// Type is the kind of value a Param takes. The cli checks a value's type
// before Build runs; Build still gets every value as a string.
type Type int

const (
	// String takes any text. It is the zero Type, so a Param without a
	// Type works as it always has.
	String Type = iota
	// Int takes a whole number, such as 3 or -1. Build gets it in its plain
	// form: 05 and +5 arrive as 5.
	Int
	// Bool is a switch: --name turns it on, --name=false off. It is never
	// Required, and Build gets "true" or "false".
	Bool
)

func (t Type) String() string {
	switch t {
	case Int:
		return "int"
	case Bool:
		return "bool"
	}
	return "string"
}

// Int returns the value of the Int parameter name, or 0 when it is empty
// or not a number, as when docs calls Build with placeholders.
func (v Values) Int(name string) int {
	n, _ := strconv.Atoi(v[name])
	return n
}

// Bool reports whether the Bool parameter name is on.
func (v Values) Bool(name string) bool {
	on, _ := strconv.ParseBool(v[name])
	return on
}

// paramValue is a parameter's flag. Set takes any text, so that a wrong
// value is reported by check, with exit code 2 and, with --output json, an
// end event, rather than by the flag parser.
type paramValue struct {
	p     Param
	value string
	given bool // the flag is on the command line, maybe with an empty value
}

func (f *paramValue) String() string { return f.value }

func (f *paramValue) Set(s string) error {
	f.value, f.given = s, true
	return nil
}

// Type is the word --help shows after the flag: its type, or its choices.
func (f *paramValue) Type() string {
	if len(f.p.Choices) > 0 {
		return printable.Line(strings.Join(f.p.Choices, "|")) // an invisible character in a choice shows as an escape
	}
	return f.p.Type.String()
}

// check returns the value the run gets, or an error naming the flag: a
// value of the wrong type or not among the choices, or one Validate
// refuses. An empty value isn't checked, since the caller handles Required,
// except one given on the command line for a typed parameter or one with
// choices: --count= is not a number, --force= not true or false, and --env=
// not a choice unless "" is one.
func (f *paramValue) check() (string, error) {
	p, value := f.p, f.value
	if p.Type == Bool {
		if value == "" && !f.given {
			value = "false"
		}
		on, err := strconv.ParseBool(value)
		if err != nil {
			return "", fmt.Errorf("--%s: %q is not true or false", p.Name, value)
		}
		value = strconv.FormatBool(on)
	}
	if value == "" && (!f.given || p.Type == String && len(p.Choices) == 0) {
		return value, nil
	}
	if p.Type == Int {
		// One number has one spelling, so that 05, +5 and 5 share state
		// and a lock.
		n, err := strconv.Atoi(value)
		if err != nil {
			return "", fmt.Errorf("--%s: %q is not a whole number", p.Name, value)
		}
		value = strconv.Itoa(n)
	}
	if len(p.Choices) > 0 && !slices.Contains(p.Choices, value) {
		return "", fmt.Errorf("--%s: %q is not one of %s", p.Name, value, strings.Join(p.Choices, ", "))
	}
	if p.Validate != nil && value != "" {
		if err := p.Validate(value); err != nil {
			return "", fmt.Errorf("--%s: %w", p.Name, err)
		}
	}
	return value, nil
}

// checkParam panics on a parameter that can't work. The default is
// checked for its type and choices, but not with Validate: that runs when
// the action does, on the value it gets.
func checkParam(action string, p Param) {
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("cli: %s: --%s: %s", action, p.Name, fmt.Sprintf(format, args...)))
	}
	switch {
	case p.Type < String || p.Type > Bool:
		fail("unknown Type %d", p.Type)
	case p.Type == Bool && p.Required:
		fail("a Bool parameter can't be Required")
	case len(p.Choices) > 0 && p.Type != String:
		fail("Choices need Type String")
	case p.Env != "" && !envName.MatchString(p.Env):
		fail("Env %q is not the name of an environment variable", p.Env)
	case p.Env != "" && p.Type != String:
		fail("Env needs Type String")
	}
	if p.Default == "" {
		return
	}
	if p.Type == Bool && p.Default != "true" && p.Default != "false" {
		fail("Default %q: want true or false", p.Default)
	}
	if p.Type == Int {
		if _, err := strconv.Atoi(p.Default); err != nil {
			fail("Default %q is not a whole number", p.Default)
		}
	}
	if len(p.Choices) > 0 && !slices.Contains(p.Choices, p.Default) {
		fail("Default %q is not one of the Choices", p.Default)
	}
}

// envName is what the name of an environment variable looks like.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envSources says, for the parameters that take their value from an environment variable,
// which got it from there: the flag isn't on the command line, no target sets the
// parameter, and the variable has a value. It maps the parameter's name to the variable's.
func envSources(params []Param, tgt *target, flags map[string]*paramValue) map[string]string {
	from := map[string]string{}
	for _, p := range params {
		if _, fromTarget := tgt.value(p.Name); p.Env == "" || fromTarget || flags[p.Name].given || os.Getenv(p.Env) == "" {
			continue
		}
		from[p.Name] = p.Env
	}
	return from
}

// fromEnvironment is the note after a run's values that says which came from the
// environment, or "".
func fromEnvironment(params []Param, tgt *target, flags map[string]*paramValue) string {
	from := envSources(params, tgt, flags)
	if len(from) == 0 {
		return ""
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(from)) {
		parts = append(parts, k+" from $"+from[k])
	}
	return " (" + strings.Join(parts, ", ") + ")"
}
