package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// envTool is an action with a parameter that has a default and an environment variable,
// and one that has only the variable, as an imported script's settings do. seen is the
// values Build was given.
func envTool(seen *Values) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "env", Env: "SV_ENV", Default: "staging"}, {Name: "lb", Env: "SV_LB"}},
		Build: func(v Values) ([]engine.Step, error) {
			*seen = v
			return []engine.Step{&fakeStep{name: "one"}}, nil
		},
	}}}}}}
}

// A parameter with an Env takes its value from the flag, then the variable, then the default,
// and the run's header says what it got and where from. A flag that is on the command line wins
// even when its value is the default's: the order is by the flag being given, not by its value.
func TestParamEnvOrder(t *testing.T) {
	for _, tc := range []struct {
		name         string
		env          map[string]string
		args         []string
		wantEnv, lb  string
		wantHeader   string
		wantNoHeader string
	}{
		{"nothing given: the default", nil, nil, "staging", "", `with env=staging lb=""`, "from $"},
		{"the variable", map[string]string{"SV_ENV": "prod", "SV_LB": "1"}, nil, "prod", "1", "(env from $SV_ENV, lb from $SV_LB)", ""},
		{"the flag beats the variable", map[string]string{"SV_ENV": "prod"}, []string{"--env", "stg"}, "stg", "", `with env=stg lb=""`, "from $"},
		{"a flag that says the default beats the variable", map[string]string{"SV_ENV": "prod"}, []string{"--env", "staging"}, "staging", "", `with env=staging lb=""`, "from $"},
		{"a variable that is set and empty is no value", map[string]string{"SV_ENV": "", "SV_LB": ""}, nil, "staging", "", `with env=staging lb=""`, "from $"},
		{"an empty flag with no default says there is no value, whatever the variable has", map[string]string{"SV_LB": "1"}, []string{"--lb="}, "staging", "", `with env=staging lb=""`, "from $"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"SV_ENV", "SV_LB"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var seen Values
			out, _, err := execute(t.Context(), t.TempDir(), envTool(&seen), strings.NewReader(""), append([]string{"s", "r", "deploy"}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			if seen["env"] != tc.wantEnv || seen["lb"] != tc.lb {
				t.Errorf("Build got %v, want env=%q lb=%q", seen, tc.wantEnv, tc.lb)
			}
			if !strings.Contains(out, tc.wantHeader) || tc.wantNoHeader != "" && strings.Contains(out, tc.wantNoHeader) {
				t.Errorf("the header is not as wanted (%q, without %q):\n%s", tc.wantHeader, tc.wantNoHeader, out)
			}
		})
	}
}

// An empty value on the command line for a parameter with a default is refused: the steps
// would not see it. The message says how to get the default.
func TestParamEnvRefusesAnEmptyFlagWhenThereIsADefault(t *testing.T) {
	t.Setenv("SV_ENV", "")
	var seen Values
	_, _, err := execute(t.Context(), t.TempDir(), envTool(&seen), strings.NewReader(""), "s", "r", "deploy", "--env=")
	want := "--env: an empty value is not allowed, since the default is staging: leave the flag out to get it"
	if err == nil || ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), want) {
		t.Errorf("exit %d: %v\nwant %q", ExitCode(err), err, want)
	}
}

// --help says where the value comes from when the flag is left out.
func TestParamEnvHelp(t *testing.T) {
	var seen Values
	out, _, err := execute(t.Context(), t.TempDir(), envTool(&seen), strings.NewReader(""), "s", "r", "deploy", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"(when the flag is left out: $SV_ENV if it is set, else staging)", "(when the flag is left out: $SV_LB if it is set)"} {
		if !strings.Contains(out, want) {
			t.Errorf("--help lacks %q:\n%s", want, out)
		}
	}
}

// A resume goes by the values the run recorded. When a value came from the environment, the hint
// says so, and the command that continues the old run gives its empty value as a flag, so that
// the environment of the shell that runs it can't change which run it is.
func TestParamEnvResumeHintNamesTheVariable(t *testing.T) {
	t.Setenv("SV_ENV", "")
	t.Setenv("SV_LB", "")
	fail := true
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "lb", Env: "SV_LB"}},
		Build: func(v Values) ([]engine.Step, error) {
			var err error
			if fail && v["lb"] == "" {
				err = errors.New("not ready")
			}
			return []engine.Step{&fakeStep{name: "one"}, &fakeStep{name: "drain", applyErr: err}}, nil
		},
	}}}}}}
	state := t.TempDir()
	run := func(args ...string) (string, error) {
		_, _, err := execute(t.Context(), state, systems, strings.NewReader(""), append([]string{"s", "r", "deploy"}, args...)...)
		if err == nil {
			return "", nil
		}
		return err.Error(), err
	}
	if _, err := run(); err == nil {
		t.Fatal("the first run should fail")
	}
	fail = false
	t.Setenv("SV_LB", "1")
	msg, err := run("--resume")
	if err == nil {
		t.Fatal("a resume with another value should find no run")
	}
	for _, want := range []string{`lb was "", now "1" (from $SV_LB)`, "to go on with that run as it was: tool", "--lb= --resume"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message lacks %q:\n%s", want, msg)
		}
	}
	// The command it gives continues the run, with the variable still set in this shell.
	if msg, err := run("--lb=", "--resume"); err != nil && !strings.Contains(msg, "not ready") {
		t.Errorf("resume with the run's own value: %v", msg)
	}
}

func TestParamEnvNameIsChecked(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), `Env "bad name" is not the name of an environment variable`) {
			t.Errorf("recover = %v", r)
		}
	}()
	New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "a",
		Params: []Param{{Name: "x", Env: "bad name"}},
		Build:  func(Values) ([]engine.Step, error) { return nil, nil },
	}}}}})
}

// The documentation says where a value comes from when the flag is left out.
func TestParamEnvDocs(t *testing.T) {
	var seen Values
	out, _, err := execute(t.Context(), t.TempDir(), envTool(&seen), strings.NewReader(""), "docs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| `--env` | string | no | `$SV_ENV`, else `staging` |", "| `--lb` | string | no | `$SV_LB` |"} {
		if !strings.Contains(out, want) {
			t.Errorf("docs lack %q:\n%s", want, out)
		}
	}
}
