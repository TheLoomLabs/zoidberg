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
// the two ways on: resume that run with its own values, or start a new one. A run is
// kept by its values, so a person who fixes the cause by changing a value and then
// resumes would otherwise only hear that there is nothing to resume. It is "" when there
// is no such run, or the history can't be read.
func otherValuesHint(ctx context.Context, g *globals, path []string, tgt *target, values Values) string {
	name := strings.Join(path, " ")
	targetName := ""
	if tgt != nil {
		targetName = tgt.name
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
		for _, k := range slices.Sorted(maps.Keys(values)) {
			if had := r.Params[k]; had != values[k] {
				diff = append(diff, fmt.Sprintf("%s was %q, now %q", k, printable.Line(had), printable.Line(values[k])))
			}
		}
		if len(diff) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\nthe last run of %s, %s, has other values (%s), and a resume takes the values of the run it continues:\n  to go on with that run: %s\n  to start a new run with these values: the same command without --resume",
			name, printable.Line(r.resultText()), strings.Join(diff, "; "), resumeCommand(g, r))
	}
	return b.String()
}
