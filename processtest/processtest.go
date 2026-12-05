// Package processtest runs a process's actions in a Go test, with no real
// database, host or API.
//
// The action's steps run through the real cli and engine, in a temporary state
// directory, and the test says what the steps find and what the "person"
// answers. It is for the process's own tests; a step's executor has its own
// fakes for its unit tests (see sqlstep.Fake and the Fake in each executor
// package).
//
//	func TestPublish(t *testing.T) {
//		page := processtest.NewStep("write-page").FailApply(1, errors.New("disk full"))
//		tool := processtest.New(t, cli.Action{Name: "publish", Steps: []engine.Step{page}})
//
//		res := tool.Run(nil)
//		res.AssertFailed("write-page", "disk full")
//
//		res = tool.Resume(nil)
//		res.AssertSteps("write-page applied")
//	}
//
// A Tool is one action with one state directory, so a run, a failure and a
// Resume see each other's state as they do in real use. It runs the action as
// its command does, so the values are checked (Required, Type, Choices,
// Validate), a target's settings are applied, and the result has the exit
// code a script would see.
//
// The action runs as one action of a tool, so the messages that name it say
// "test process <action>", as in "test process ship needs --host". The tool
// reads no file of the developer's: runs use a temporary targets file.
package processtest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
)

// A Tool is one action, run in a temporary state directory.
type Tool struct {
	t      testing.TB
	action cli.Action
	dir    string // the state directory
	config string // the targets file, when there is a target
	target string
	// answers are the operator's answers, by step name.
	answers        map[string]bool
	nonInteractive bool
}

// New returns a Tool for action, with a state directory the test removes.
func New(t testing.TB, action cli.Action) *Tool {
	t.Helper()
	return &Tool{t: t, action: action, dir: t.TempDir()}
}

// Target runs the action against a target with these settings, as
// --target name does: a setting gives the parameter of the same name its
// value, and a value that is also given to Run is refused. Only settings: a
// target's confirm, windows and other rules aren't set here (add an
// engine.Gate step to test a gate).
func (x *Tool) Target(name string, settings map[string]string) *Tool {
	x.t.Helper()
	conf := map[string]any{"targets": map[string]any{name: map[string]any{"settings": settings}}}
	data, err := json.Marshal(conf)
	if err != nil {
		x.t.Fatal(err)
	}
	x.config = filepath.Join(x.t.TempDir(), "targets.json")
	if err := os.WriteFile(x.config, data, 0o600); err != nil {
		x.t.Fatal(err)
	}
	x.target = name
	return x
}

// Answer says what the operator answers when the manual step or gate called
// step asks: yes passes it, and no refuses it, which stops the run. A step
// that asks and has no answer fails the test, since a person would have been
// waiting; use NonInteractive to test that.
func (x *Tool) Answer(step string, yes bool) *Tool {
	if x.answers == nil {
		x.answers = map[string]bool{}
	}
	x.answers[step] = yes
	return x
}

// NonInteractive makes the runs ones nobody can answer: a manual step or gate
// stops the run, with exit code 3, as it does in a script or a scheduled job.
func (x *Tool) NonInteractive() *Tool {
	x.nonInteractive = true
	return x
}

// Run runs the action with values, as a run.
func (x *Tool) Run(values cli.Values) *Result { x.t.Helper(); return x.execute(values) }

// DryRun does a dry run: every step's Check, and nothing changes.
func (x *Tool) DryRun(values cli.Values) *Result {
	x.t.Helper()
	return x.execute(values, "--dry-run")
}

// Resume continues the last run of the action with these values.
func (x *Tool) Resume(values cli.Values) *Result {
	x.t.Helper()
	return x.execute(values, "--resume")
}

// Revert undoes what the run with this ID changed, as --revert does: in
// reverse order, with each step's undo (see engine.Undo). RunID of the result
// of that run gives the ID. Revert on a Tool with a Target runs against it.
func (x *Tool) Revert(values cli.Values, run string) *Result {
	x.t.Helper()
	return x.execute(values, "--revert="+run)
}

// ResumeRevert continues a revert that stopped part-way.
func (x *Tool) ResumeRevert(values cli.Values, run string) *Result {
	x.t.Helper()
	return x.execute(values, "--revert="+run, "--resume")
}

// Args runs the action with other flags of its command, such as "--reason" and
// a text, "--yes" or "--allow-changed", along with the values.
func (x *Tool) Args(values cli.Values, flags ...string) *Result {
	x.t.Helper()
	return x.execute(values, flags...)
}

// Audit returns what the audit log of the action holds, in order: a line for
// the start and end of each run and for each step.
func (x *Tool) Audit() []AuditLine {
	x.t.Helper()
	var lines []AuditLine
	err := filepath.WalkDir(x.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "audit.jsonl" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(data)) {
			var l AuditLine
			if err := json.Unmarshal([]byte(line), &l); err != nil {
				x.t.Errorf("an audit line isn't JSON: %v\n%s", err, line)
				continue
			}
			lines = append(lines, l)
		}
		return nil
	})
	if err != nil {
		x.t.Fatal(err)
	}
	slices.SortStableFunc(lines, func(a, b AuditLine) int { return a.Time.Compare(b.Time) })
	return lines
}

// AuditLine is one line of the audit log.
type AuditLine struct {
	Time   time.Time         `json:"time"`
	RunID  string            `json:"run_id"`
	Step   string            `json:"step"`
	Result string            `json:"result"`
	Error  string            `json:"error"`
	Params map[string]string `json:"params"`
	Target string            `json:"target"`
	// Run is "start" or "end" on the lines that open and close a run.
	Run    string `json:"run"`
	Resume bool   `json:"resume"`
	Reason string `json:"reason"`
	// Reverts is on the start line of a revert: the run it undoes.
	Reverts string `json:"reverts"`
	User    string `json:"user"`
}

func (x *Tool) execute(values cli.Values, flags ...string) *Result {
	x.t.Helper()
	act := x.action
	root := cli.New("tool", cli.System{Name: "test", Resources: []cli.Resource{{Name: "process", Actions: []cli.Action{act}}}})
	args := []string{"--state-dir", x.dir}
	if x.config != "" {
		args = append(args, "--config", x.config, "--target", x.target)
	} else {
		// No targets, and not the developer's own file either.
		empty := filepath.Join(x.t.TempDir(), "targets.json")
		if err := os.WriteFile(empty, []byte("{}"), 0o600); err != nil {
			x.t.Fatal(err)
		}
		args = append(args, "--config", empty)
	}
	args = append(args, "test", "process", act.Name, "--output", "json")
	for _, k := range slices.Sorted(maps.Keys(values)) {
		args = append(args, "--"+k+"="+values[k])
	}
	args = append(args, flags...)

	asker := &asker{tool: x}
	events := &eventWriter{asker: asker}
	var errOut bytes.Buffer
	root.SetOut(events)
	root.SetErr(&errOut)
	if x.nonInteractive {
		args = append(args, "--non-interactive")
	}
	root.SetIn(asker)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())

	r := &Result{t: x.t, Err: err, Code: cli.ExitCode(err), Stderr: errOut.String(), Stdout: events.buf.String()}
	for _, line := range events.lines {
		var e engine.Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Event != "end" {
			r.Events = append(r.Events, e)
		}
	}
	return r
}

// asker gives the operator's answers: it learns which step asks from the
// run's ask event, which comes before the question, and then answers the
// line the engine reads.
type asker struct {
	tool *Tool
	mu   sync.Mutex
	step string
	left string
}

func (a *asker) asked(step string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.step = step
	a.left = ""
}

func (a *asker) Read(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.left == "" {
		yes, ok := a.tool.answers[a.step]
		switch {
		case !ok:
			a.tool.t.Errorf("step %q asked and the test gave no answer: use Answer(%q, true or false), or NonInteractive to test a run nobody answers", a.step, a.step)
			a.left = "no\n"
		case yes:
			a.left = "yes\n"
		default:
			a.left = "no\n"
		}
	}
	n := copy(p, a.left)
	a.left = a.left[n:]
	if a.left == "" && n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// eventWriter is the command's stdout, which carries one JSON event a line.
type eventWriter struct {
	asker *asker
	buf   bytes.Buffer
	part  string
	lines []string
}

func (w *eventWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	w.part += string(p)
	for {
		line, rest, ok := strings.Cut(w.part, "\n")
		if !ok {
			break
		}
		w.part = rest
		w.lines = append(w.lines, line)
		var e engine.Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Event == "ask" {
			w.asker.asked(e.Step)
		}
	}
	return len(p), nil
}
