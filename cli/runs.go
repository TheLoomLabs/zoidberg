package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// auditLine is one line of an action's audit log (see engine): a step's
// result, or the start or end of one invocation of a run.
type auditLine struct {
	Time   time.Time         `json:"time"`
	RunID  string            `json:"run_id"`
	Step   string            `json:"step,omitempty"`
	Result string            `json:"result,omitempty"`
	Error  string            `json:"error,omitempty"`
	Params map[string]string `json:"params,omitempty"`
	Target string            `json:"target,omitempty"`
	Run    string            `json:"run,omitempty"`
	Resume bool              `json:"resume,omitzero"`
	User   string            `json:"user,omitempty"`
	Yes    bool              `json:"yes,omitzero"`
	// Attempt numbers the attempts of a step that can be tried more than
	// once.
	Attempt int `json:"attempt,omitzero"`
}

// runInfo is one run, from its lines in the audit log: a first run and
// the resumes that continued it, which keep its ID.
type runInfo struct {
	ID         string            `json:"run_id"`
	Action     string            `json:"action"`
	Target     string            `json:"target,omitempty"`
	Params     map[string]string `json:"params,omitempty"`
	Started    time.Time         `json:"started"`
	Ended      time.Time         `json:"ended"`
	User       string            `json:"user,omitempty"`
	Result     string            `json:"result,omitempty"`
	FailedStep string            `json:"failed_step,omitempty"`
	Error      string            `json:"error,omitempty"`
	// Resumable is set when the run is the one its state file holds and it
	// didn't finish, so --resume continues it.
	Resumable bool        `json:"resumable,omitzero"`
	Lines     []auditLine `json:"lines,omitempty"`
	path      []string
	hasStart  bool
}

// readRuns reads every audit log under base. A line that isn't an audit
// record is skipped with a warning on warn.
func readRuns(base string, warn io.Writer) ([]*runInfo, error) {
	byID := map[string]*runInfo{}
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == base {
				return fs.SkipAll // no runs yet
			}
			if path == base {
				return err
			}
			// One unreadable directory hides only its own runs.
			warnUnreadable(warn, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || d.Name() != "audit.jsonl" {
			return nil
		}
		dir := filepath.Dir(path)
		rel, err := filepath.Rel(base, dir)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 3 {
			return nil // not an action's directory
		}
		if err := readAudit(path, parts[:3], stateRunID(dir), byID, warn); err != nil {
			// One unreadable file hides only its own runs.
			warnUnreadable(warn, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	runs := slices.Collect(maps.Values(byID))
	for _, r := range runs {
		r.finish()
	}
	slices.SortFunc(runs, func(a, b *runInfo) int { return b.Started.Compare(a.Started) })
	return runs, nil
}

// warnUnreadable warns that the runs in a file or directory err couldn't
// read aren't listed, writing its path under ~ as ~/... .
func warnUnreadable(warn io.Writer, err error) {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		pe.Path = homeRelative(pe.Path)
	}
	fmt.Fprintf(warn, "warning: %v; its runs aren't listed\n", err)
}

// stateRunID is the ID of the run the state file in dir holds, if any.
func stateRunID(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return ""
	}
	var st struct {
		RunID string `json:"run_id"`
	}
	if json.Unmarshal(data, &st) != nil {
		return ""
	}
	return st.RunID
}

func readAudit(path string, action []string, current string, byID map[string]*runInfo, warn io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		data, err := r.ReadBytes('\n') // no limit on a line's length
		if len(bytes.TrimSpace(data)) > 0 {
			var line auditLine
			if jerr := json.Unmarshal(data, &line); jerr != nil || line.RunID == "" || line.Time.IsZero() {
				fmt.Fprintf(warn, "warning: %s:%d: skipped a line that isn't an audit record\n", homeRelative(path), n)
			} else {
				run := byID[line.RunID]
				if run == nil {
					run = &runInfo{ID: line.RunID, Action: strings.Join(action, " "), path: action}
					byID[line.RunID] = run
				}
				run.Resumable = line.RunID == current
				run.Lines = append(run.Lines, line)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// finish works out the run's summary from its lines.
func (r *runInfo) finish() {
	slices.SortStableFunc(r.Lines, func(a, b auditLine) int { return a.Time.Compare(b.Time) })
	r.Started, r.Ended = r.Lines[0].Time, r.Lines[len(r.Lines)-1].Time
	ended := false // the last invocation has an end line
	failed := false
	for _, l := range r.Lines {
		r.Target = cmp.Or(l.Target, r.Target)
		if l.Params != nil {
			r.Params = l.Params
		}
		switch {
		case l.Run == "start":
			if !r.hasStart {
				r.User = l.User
			}
			r.hasStart, ended = true, false
		case l.Run == "end":
			ended, r.Result = true, l.Result
		case l.Result == "failed" || l.Result == "refused":
			failed, r.FailedStep, r.Error = true, l.Step, l.Error
		}
	}
	switch {
	case ended:
	case r.hasStart:
		// Still running, or stopped without a chance to write its end.
		r.Result = "unfinished"
	case failed:
		r.Result = "failed" // a run from before the end lines
	}
	if r.Result == "ok" {
		r.FailedStep, r.Error = "", ""
	}
	r.Resumable = r.Resumable && r.Result != "ok" && r.Result != ""
}

func runsCmd(g *globals) *cobra.Command {
	var action, target, result, output string
	var limit int
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "List recent runs, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			runs, err := loadRuns(g, output, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			var shown []*runInfo
			for _, r := range runs {
				if (action == "" || r.Action == action || strings.HasPrefix(r.Action, action+" ")) &&
					(target == "" || r.Target == target) && (result == "" || r.Result == result) {
					shown = append(shown, r)
				}
				if limit > 0 && len(shown) == limit {
					break
				}
			}
			out := cmd.OutOrStdout()
			if output == "json" {
				for _, r := range shown {
					s := *r
					s.Lines = nil
					writeJSON(out, &s)
				}
				return nil
			}
			if len(shown) == 0 {
				fmt.Fprintln(out, "no runs")
				return nil
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "STARTED\tACTION\tTARGET\tRESULT\tUSER\tRUN\tVALUES")
			for _, r := range shown {
				res := r.Result
				if r.FailedStep != "" {
					res += " at " + r.FailedStep
				}
				// Everything here comes from the audit log, whose values
				// and errors can hold escape sequences.
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Started.Local().Format(time.DateTime), printable.Line(r.Action),
					printable.Line(dash(r.Target)), printable.Line(dash(res)), printable.Line(dash(r.User)),
					printable.Line(r.ID[:min(8, len(r.ID))]), printable.Line(Values(r.Params).String()))
			}
			return w.Flush()
		},
	}
	f := cmd.Flags()
	f.StringVar(&action, "action", "", `only runs of this action, such as "site release deploy", or of all actions under "site release"`)
	f.StringVar(&target, "target", "", "only runs against this target")
	f.StringVar(&result, "result", "", "only runs with this result: ok, failed or unfinished")
	f.IntVar(&limit, "limit", 20, "show at most this many runs; 0 shows all")
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per run")
	cmd.AddCommand(runShowCmd(g))
	return cmd
}

func runShowCmd(g *globals) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "show <run>",
		Short: "Show one run's steps; <run> is its ID or the start of it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			runs, err := loadRuns(g, output, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			var match []*runInfo
			for _, r := range runs {
				if strings.HasPrefix(r.ID, args[0]) {
					match = append(match, r)
				}
			}
			switch {
			case len(match) == 0:
				return withCode(ExitUsage, fmt.Errorf("no run %q", args[0]))
			case len(match) > 1:
				return withCode(ExitUsage, fmt.Errorf("%q is the start of %d runs' IDs; give more of it", args[0], len(match)))
			}
			r := match[0]
			out := cmd.OutOrStdout()
			if output == "json" {
				writeJSON(out, r)
				return nil
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			// Everything shown comes from the audit log, whose values and
			// errors can hold escape sequences.
			fmt.Fprintf(w, "run\t%s\n", printable.Line(r.ID))
			fmt.Fprintf(w, "action\t%s\n", printable.Line(r.Action))
			if r.Target != "" {
				fmt.Fprintf(w, "target\t%s\n", printable.Line(r.Target))
			}
			if len(r.Params) > 0 {
				fmt.Fprintf(w, "values\t%s\n", printable.Line(Values(r.Params).String()))
			}
			started := r.Started.Local().Format(time.DateTime)
			if r.User != "" {
				started += " by " + r.User
			}
			fmt.Fprintf(w, "started\t%s\n", printable.Line(started))
			res := dash(r.Result)
			if r.FailedStep != "" {
				res += " at " + r.FailedStep
			}
			fmt.Fprintf(w, "result\t%s\n", printable.Line(res))
			w.Flush()
			fmt.Fprintln(out, "steps:")
			for _, l := range r.Lines {
				at := l.Time.Local().Format(time.TimeOnly)
				switch {
				case l.Run == "start" && l.Resume:
					fmt.Fprintf(out, "  %s  %-11s by %s\n", at, "resumed", printable.Line(dash(l.User)))
				case l.Run == "start":
					fmt.Fprintf(out, "  %s  %-11s by %s\n", at, "started", printable.Line(dash(l.User)))
				case l.Run == "end":
					fmt.Fprintf(out, "  %s  %-11s %s\n", at, "ended", printable.Line(l.Result))
				default:
					line := fmt.Sprintf("  %s  %-11s %s", at, l.Result, l.Step)
					if l.Attempt > 0 {
						line += fmt.Sprintf(" (attempt %d)", l.Attempt)
					}
					switch {
					case l.Yes:
						line += " (--yes, " + l.User + ")"
					case l.User != "":
						line += " (" + l.User + ")"
					}
					if l.Error != "" {
						line += ": " + l.Error
					}
					fmt.Fprintln(out, printable.Line(line))
				}
			}
			if r.Resumable {
				fmt.Fprintf(out, "continue it with: %s\n", resumeCommand(g, r))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&output, "output", "text", "text, or json for the run as one JSON object")
	return cmd
}

// loadRuns reads the runs in the state directory.
func loadRuns(g *globals, output string, warn io.Writer) ([]*runInfo, error) {
	if output != "text" && output != "json" {
		return nil, withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
	}
	base, err := defaultStateDir(g.tool, *g.stateDir)
	if err != nil {
		return nil, withCode(ExitUsage, err)
	}
	return readRuns(base, warn)
}

// resumeCommand is the command line that continues r: its target, and a
// --name=value flag for each value the target doesn't set, which it
// refuses as a flag. The = keeps a Bool's value and a value starting with
// '-' with their flag. An empty value is left out when leaving the flag
// out gives it too, since a typed parameter or one with choices refuses
// an empty flag.
func resumeCommand(g *globals, r *runInfo) string {
	args := []string{g.tool}
	if *g.stateDir != "" {
		args = append(args, "--state-dir", *g.stateDir)
	}
	if *g.config != "" {
		// The audit doesn't record the targets file: this is the one runs
		// was given.
		args = append(args, "--config", *g.config)
	}
	var tgt *target
	if r.Target != "" {
		args = append(args, "--target", r.Target)
		if c, err := loadConfig(g); err == nil {
			tgt = c.Targets[r.Target]
		}
	}
	args = append(args, r.path...)
	defaults := map[string]string{}
	for _, p := range g.actions[r.Action] {
		defaults[p.Name] = p.Default
	}
	for _, k := range slices.Sorted(maps.Keys(r.Params)) {
		v := r.Params[k]
		if _, ok := tgt.value(k); ok || v == "" && defaults[k] == "" {
			continue
		}
		args = append(args, "--"+k+"="+v)
	}
	args = append(args, "--resume")
	for i, a := range args {
		args[i] = shellQuote(a)
	}
	return strings.Join(args, " ")
}

var (
	plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)
	c1Escape  = regexp.MustCompile(`\\u00([89][0-9a-f])`)
)

// shellQuote quotes s for a POSIX shell when it needs it. A value with a
// control character is written as $'...' with the character escaped, as
// bash and zsh read it, so the hint never prints the character itself.
func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	if q := strconv.Quote(s); printable.Line(s) != s {
		// Quote's escapes for control characters (\x1b, \n, \a) are ones
		// $'...' reads, even in macOS's bash 3.2; other text stays as it
		// is. Only a quote needs escaping there, and a double quote doesn't.
		body := strings.ReplaceAll(q[1:len(q)-1], `\"`, `"`)
		// bash 3.2 doesn't read \u: write a C1 control as its UTF-8 bytes.
		body = c1Escape.ReplaceAllString(body, `\xc2\x$1`)
		return "$'" + strings.ReplaceAll(body, "'", `\'`) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
