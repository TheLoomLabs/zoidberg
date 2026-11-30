package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TheLoomLabs/zoidberg/engine"
)

var entity = regexp.MustCompile(`#[0-9]+;`)

type namedStep string

func (s namedStep) Name() string                                   { return string(s) }
func (namedStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (namedStep) Apply(context.Context, *engine.Env) error         { return nil }

func TestDiagramEachKindOfStep(t *testing.T) {
	steps := []engine.Step{
		namedStep("plain"),
		&engine.Manual{StepName: "tell", Instruction: "Tell them."},
		&engine.Gate{StepName: "go"},
		engine.Limit(namedStep("slow"), engine.Limits{Timeout: 5 * time.Minute, Attempts: 3, Wait: 10 * time.Second}),
		engine.Undo(namedStep("write"), namedStep("unwrite")),
		&engine.Manual{StepName: "page", Instruction: "Page them.", Undo: &engine.Manual{StepName: "unpage", Instruction: "Undo it."}},
	}
	want := "```mermaid\n" +
		"flowchart TD\n" +
		"    p([\"parameters: --host, --port\"])\n" +
		"    s1[\"1. plain\"]\n    p --> s1\n" +
		"    s2[/\"2. tell<br/>by hand\"/]\n    s1 --> s2\n" +
		"    s3{\"3. go<br/>asks a person\"}\n    s2 --> s3\n" +
		"    s4[\"4. slow<br/>times out after 5m<br/>tried up to 3 times, 10s apart, doubling\"]\n    s3 --> s4\n" +
		"    s5[\"5. write<br/>undo: unwrite\"]\n    s4 --> s5\n" +
		"    s6[/\"6. page<br/>by hand<br/>undo: by hand\"/]\n    s5 --> s6\n" +
		"```\n\n"
	got := diagram(steps, []Param{{Name: "host"}, {Name: "port"}})
	if got != want {
		t.Errorf("diagram:\n%s\nwant:\n%s", got, want)
	}
}

func TestDiagramParameterNodeIsShortened(t *testing.T) {
	var ps []Param
	for i := range 11 {
		ps = append(ps, Param{Name: fmt.Sprintf("p%d", i)})
	}
	got := diagram([]engine.Step{namedStep("a")}, ps)
	if !strings.Contains(got, `parameters: --p0, --p1, --p2, --p3, --p4, --p5, --p6, --p7, +3 more`) {
		t.Errorf("parameter node:\n%s", got)
	}
	if got := diagram([]engine.Step{namedStep("a")}, nil); strings.Contains(got, "parameters") {
		t.Errorf("an action with no parameters has a parameter node:\n%s", got)
	}
}

// A name is text, never syntax: whatever it holds, the picture has one node
// line per step, quoted, with no raw quote, bracket, angle bracket, backtick
// or line break from the name, and the code fence stays closed.
func TestDiagramNastyNames(t *testing.T) {
	names := []string{
		`say "hi"`, `a]b`, `a[b`, `a|b`, `a{b}`, `a(b)`, `<script>alert(1)</script>`, `%% comment`, "`code`", "```", "a\nb", "a\r\nb",
		"end", "graph TD", `s1 --> s2`, "/leading", "trailing/", "/both/", "   ", "", "tab\there", "semi;colon", `back\slash`,
		"zero\u200bwidth", "bidi\u202eflip", "日本語の名前", "emoji 🚀", "<br/>", "&amp;", "#35;", `"]; end; click s1 "x`,
		strings.Repeat(`"`, 200), strings.Repeat("日", 200), strings.Repeat("a\"é", 100),
	}
	var steps []engine.Step
	for _, n := range names {
		steps = append(steps, namedStep(n))
	}
	got := diagram(steps, nil)
	lines := strings.Split(strings.TrimSuffix(got, "\n\n"), "\n")
	if lines[0] != "```mermaid" || lines[1] != "flowchart TD" || lines[len(lines)-1] != "```" {
		t.Fatalf("not a closed mermaid block:\n%s", got)
	}
	nodes := 0
	for _, l := range lines[2 : len(lines)-1] {
		if strings.Contains(l, " --> ") {
			continue
		}
		nodes++
		// ids are ours, the label is one quoted string in a bracket pair.
		var label string
		switch {
		case strings.HasPrefix(l, `    s`) && strings.Contains(l, `["`) && strings.HasSuffix(l, `"]`):
			label = l[strings.Index(l, `["`)+2 : len(l)-2]
		default:
			t.Errorf("a node line is not in the form s<N>[\"...\"]: %q", l)
			continue
		}
		// What is left once the entities are taken out holds none of the
		// characters that mean something to Mermaid or Markdown.
		bare := entity.ReplaceAllString(label, "")
		for _, bad := range []string{`"`, "<script", "`", "\n", "\r", "[", "]", "{", "}", "(", ")", "|", ";", "%", "#", "&"} {
			if strings.Contains(bare, bad) {
				t.Errorf("label holds raw %q: %q", bad, l)
			}
		}
		if rest := strings.ReplaceAll(label, "<br/>", ""); strings.ContainsAny(rest, "<>") {
			t.Errorf("label holds markup that is not the generator's <br/>: %q", l)
		}
	}
	if nodes != len(names) {
		t.Errorf("%d node lines for %d steps:\n%s", nodes, len(names), got)
	}
	// Every <br/> in the picture is the generator's: a name makes none.
	if n := strings.Count(got, "<br/>"); n != 0 {
		t.Errorf("a name made %d <br/> line breaks:\n%s", n, got)
	}
}

// A long name is cut by characters before it is escaped, so a cut can't split
// an entity or a multibyte character.
func TestDiagramCutsBeforeEscaping(t *testing.T) {
	for _, name := range []string{strings.Repeat(`"`, 200), strings.Repeat("日", 200), strings.Repeat("a\"é", 100)} {
		got := diagram([]engine.Step{namedStep(name)}, nil)
		for _, l := range strings.Split(got, "\n") {
			if !strings.HasPrefix(l, "    s1[") {
				continue
			}
			label := l[len(`    s1["`) : len(l)-len(`"]`)]
			if !strings.HasSuffix(label, "…") {
				t.Errorf("a 200 character name isn't cut: %q", label)
			}
			if strings.ContainsRune(label, '\uFFFD') {
				t.Errorf("the cut split a character: %q", label)
			}
			// What is left is whole entities and whole characters.
			for rest := strings.TrimSuffix(label, "…"); rest != ""; {
				if strings.HasPrefix(rest, "#") {
					end := strings.IndexByte(rest, ';')
					if end < 0 {
						t.Errorf("a cut entity in %q", label)
						break
					}
					rest = rest[end+1:]
					continue
				}
				_, size := utf8.DecodeRuneInString(rest)
				rest = rest[size:]
			}
			if n := len([]rune(label)); n > 80*5 {
				t.Errorf("a cut label is %d characters", n)
			}
		}
	}
}

func TestDiagramNoStepsAndTooMany(t *testing.T) {
	if got := diagram(nil, []Param{{Name: "x"}}); got != "" {
		t.Errorf("no steps drew %q", got)
	}
	var steps []engine.Step
	for i := range maxDiagramSteps {
		steps = append(steps, namedStep(fmt.Sprint("s", i)))
	}
	if got := diagram(steps, nil); !strings.HasPrefix(got, "```mermaid") || strings.Count(got, "[\"") != maxDiagramSteps {
		t.Errorf("%d steps are not drawn:\n%.200s", maxDiagramSteps, got)
	}
	got := diagram(append(steps, namedStep("one more")), nil)
	if strings.Contains(got, "mermaid") || !strings.Contains(got, "Too many steps to draw") {
		t.Errorf("%d steps: %q", maxDiagramSteps+1, got)
	}
}

// The legend is once per page and only when a diagram is drawn; an action with
// no steps, or a Build that fails, has no empty diagram.
func TestDocsDiagramRules(t *testing.T) {
	sys := func(actions ...Action) []System {
		return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: actions}}}}
	}
	docs := func(systems []System) string {
		t.Helper()
		out, err := run(t, t.TempDir(), systems, "docs")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	none := docs(sys(
		Action{Name: "empty"},
		Action{Name: "fails", Params: []Param{{Name: "x", Required: true}}, Build: func(Values) ([]engine.Step, error) { return nil, errors.New("no") }},
	))
	for _, bad := range []string{"mermaid", "flowchart", "Each action starts with a diagram"} {
		if strings.Contains(none, bad) {
			t.Errorf("docs with nothing to draw has %q:\n%s", bad, none)
		}
	}
	if !strings.Contains(none, "No steps.") || !strings.Contains(none, "Steps depend on the parameter values.") {
		t.Errorf("the sentences for no steps and a failing Build are gone:\n%s", none)
	}
	two := docs(sys(
		Action{Name: "a", Steps: []engine.Step{namedStep("one")}},
		Action{Name: "b", Steps: []engine.Step{namedStep("two")}},
	))
	if n := strings.Count(two, "Each action starts with a diagram"); n != 1 {
		t.Errorf("the legend is written %d times", n)
	}
	if n := strings.Count(two, "```mermaid"); n != 2 {
		t.Errorf("%d diagrams for two actions", n)
	}
	if strings.Index(two, "Each action starts with a diagram") > strings.Index(two, "## s") {
		t.Error("the legend comes after the actions")
	}
}

// docs --check says where a committed file differs: on the first diagram line
// for a file made before diagrams, so a person sees why the check fails.
func TestDocsCheckPointsAtTheDiagram(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Steps: []engine.Step{namedStep("one")}}}}}}}
	out, err := run(t, t.TempDir(), systems, "docs")
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(out, "Each action starts with a diagram", "Each action starts with", 1)
	old = strings.Replace(old, "```mermaid\nflowchart TD\n    s1[\"1. one\"]\n```\n\n", "", 1)
	file := t.TempDir() + "/DOCS.md"
	if err := os.WriteFile(file, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = run(t, t.TempDir(), systems, "docs", "--check", file)
	if err == nil || !strings.Contains(err.Error(), "is out of date") || !strings.Contains(err.Error(), "Each action starts with a diagram") {
		t.Errorf("--check on an old file: %v", err)
	}
}
