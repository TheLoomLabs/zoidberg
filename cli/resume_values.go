package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// otherValuesHint says, for a --resume that found no run with these values, that the
// action has an unfinished run on the target with other values, which values differ, and
// the two ways on: a new run with these values, which skips the steps that have a check
// saying they are done and does the others again, or the old run as it was, with its own
// values. A run is kept by its values, so a person who fixes the cause by changing a value
// and then resumes would otherwise only hear that there is nothing to resume. fromEnv names
// the parameters whose value now came from an environment variable, so that a shell that
// differs from the one that started the run is seen as the reason. It is "" when there is
// no such run, or the history can't be read.
func otherValuesHint(ctx context.Context, g *globals, path []string, tgt *target, values Values, fromEnv map[string]string) string {
	name := strings.Join(path, " ")
	targetName := ""
	if tgt != nil {
		targetName = tgt.name
	}
	defaultOf := map[string]string{}
	for _, p := range g.actions[name] {
		defaultOf[p.Name] = p.Default
	}
	runs, err := loadRuns(ctx, g, "text", runQuery{action: name, target: targetName, keep: func(r *runInfo) bool {
		return r.Action == name && r.Target == targetName && r.Resumable && r.Result != "ok"
	}}, io.Discard)
	if err != nil || len(runs) == 0 {
		return ""
	}
	var b strings.Builder
	for i, r := range runs {
		if i == 3 {
			fmt.Fprintf(&b, "\n(and %d more: `%s runs --action %q` lists them)", len(runs)-i, g.tool, name)
			break
		}
		var diff []string
		// The command that goes on with the old run gives the values it needs and no more: the
		// ones that differ from today's, and the ones today's command gave as a flag. A value
		// that leaving its flag out gives again (its default, its target's value, or the
		// environment variable of this command) is left out, and the hint names the ones the
		// environment gives. (The run's values are still printed elsewhere, on the "with" line
		// and in the first line of the error: a value under a plain name is not a secret here.)
		given := map[string]bool{}
		var viaEnv []string
		for _, k := range slices.Sorted(maps.Keys(values)) {
			if had := r.Params[k]; had != values[k] {
				given[k] = true
				d := fmt.Sprintf("%s was %q, now %q", k, printable.Line(had), printable.Line(values[k]))
				if v := fromEnv[k]; v != "" {
					d += " (from $" + v + ")"
				}
				diff = append(diff, d)
			} else if fromEnv[k] != "" {
				viaEnv = append(viaEnv, "--"+k+" from $"+fromEnv[k])
			} else if _, fromTarget := tgt.value(k); !fromTarget && values[k] != defaultOf[k] {
				given[k] = true // typed as a flag today, so the printed command must have it too
			}
		}
		if len(diff) == 0 {
			continue
		}
		withEnv := ""
		if len(viaEnv) > 0 {
			withEnv = " (with the environment as it is now: " + strings.Join(viaEnv, ", ") + ")"
		}
		fmt.Fprintf(&b, "\nthe last run of %s, %s, has other values (%s). A run is kept by its values, so --resume continues only a run that has the same ones:\n"+
			"  to start a new run with these values: the same command without --resume. A step with a check that says its work is done is skipped; a step with no check runs again (%s)\n"+
			"  to go on with that run as it was: %s (it has its own values, so what the old value caused happens again)%s",
			name, printable.Line(r.resultText()), strings.Join(diff, "; "), noCheckLink, resumeCommandFor(g, r, func(k string) bool { return given[k] }), withEnv)
	}
	return b.String()
}

// noCheckLink is where a person reads what a step's check is for.
const noCheckLink = "https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/linting.md#no-check"
