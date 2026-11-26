package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// stepKey names a step of an action.
type stepKey struct{ action, step string }

// stepStats is what the audit log says about one step that asked a person.
type stepStats struct {
	runs      map[string]bool
	durations []time.Duration
	users     map[string]int
	first     time.Time
	last      time.Time
	// gate counts the lines that say the step is a gate or, by --yes, show
	// it was one; legacy the lines that don't say which.
	gate, legacy int
}

// ReportRow is one manual step in `runs report`.
type ReportRow struct {
	Action string `json:"action"`
	Step   string `json:"step"`
	// Runs is how many runs confirmed the step, and Confirmed how many
	// times it was confirmed in all: a resumed run confirms a step once.
	Runs      int `json:"runs"`
	Confirmed int `json:"confirmed"`
	// TotalSeconds is the time from the audit line before each
	// confirmation to the confirmation, added up; TypicalSeconds is the
	// median of those times.
	TotalSeconds   float64      `json:"total_seconds"`
	TypicalSeconds float64      `json:"typical_seconds"`
	LongestSeconds float64      `json:"longest_seconds"`
	Users          []ReportUser `json:"users"`
	First          time.Time    `json:"first"`
	Last           time.Time    `json:"last"`
	// AssumedManual is set when the audit lines don't say whether the step
	// is a manual step or a gate, as in logs from before they did.
	AssumedManual bool `json:"assumed_manual,omitzero"`
}

// ReportUser is who confirmed a step, and how often.
type ReportUser struct {
	User  string `json:"user"`
	Count int    `json:"count"`
}

// manualReport ranks the manual steps confirmed in the runs q finds, in the
// window [since, until), by the time people took on them. The time of a
// confirmation is how long after the line before it in the run it was
// written: the previous step's result, or the run's start line. A resumed
// run starts with its own line, so the time between an interruption and the
// resume isn't counted.
func manualReport(ctx context.Context, st store.Store, q runQuery, until time.Time, warn io.Writer) ([]ReportRow, error) {
	stats := map[stepKey]*stepStats{}
	q.lines = true
	q.keep = func(r *runInfo) bool {
		for i, l := range r.Lines {
			if l.Step == "" || l.Result != "confirmed" || l.Time.Before(q.since) || !l.Time.Before(until) {
				continue
			}
			k := stepKey{r.Action, l.Step}
			st := stats[k]
			if st == nil {
				st = &stepStats{runs: map[string]bool{}, users: map[string]int{}}
				stats[k] = st
			}
			switch {
			case l.Kind == "gate" || l.Yes:
				st.gate++
				continue
			case l.Kind == "":
				st.legacy++
			}
			var took time.Duration
			if i > 0 {
				took = max(l.Time.Sub(r.Lines[i-1].Time), 0)
			}
			st.runs[r.ID] = true
			st.durations = append(st.durations, took)
			st.users[l.User]++
			if st.first.IsZero() || l.Time.Before(st.first) {
				st.first = l.Time
			}
			if l.Time.After(st.last) {
				st.last = l.Time
			}
		}
		return false // nothing more is needed of the run
	}
	if _, err := readRuns(ctx, st, q, warn); err != nil {
		return nil, err
	}

	var rows []ReportRow
	for k, st := range stats {
		if st.gate > 0 || len(st.durations) == 0 {
			continue // a gate, which nobody would automate
		}
		d := slices.Sorted(slices.Values(st.durations))
		var total time.Duration
		for _, x := range d {
			total += x
		}
		row := ReportRow{
			Action: k.action, Step: k.step, Runs: len(st.runs), Confirmed: len(d),
			TotalSeconds: total.Seconds(), TypicalSeconds: d[len(d)/2].Seconds(), LongestSeconds: d[len(d)-1].Seconds(),
			First: st.first, Last: st.last, AssumedManual: st.legacy > 0,
		}
		if len(d)%2 == 0 {
			row.TypicalSeconds = (d[len(d)/2-1] + d[len(d)/2]).Seconds() / 2
		}
		for _, u := range slices.Sorted(maps.Keys(st.users)) {
			row.Users = append(row.Users, ReportUser{User: u, Count: st.users[u]})
		}
		slices.SortStableFunc(row.Users, func(a, b ReportUser) int { return b.Count - a.Count })
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b ReportRow) int {
		switch {
		case a.TotalSeconds != b.TotalSeconds:
			if a.TotalSeconds > b.TotalSeconds {
				return -1
			}
			return 1
		case a.Confirmed != b.Confirmed:
			return b.Confirmed - a.Confirmed
		}
		if c := strings.Compare(a.Action, b.Action); c != 0 {
			return c
		}
		return strings.Compare(a.Step, b.Step)
	})
	return rows, nil
}

var agoRE = regexp.MustCompile(`^(\d+)([dw])$`)

// parseWhen is a point in time: a date such as 2026-10-01 (midnight, local),
// a full RFC 3339 time, or how long ago, such as 30d, 2w or 36h. "now" and
// "all" (no start) are words for now and for zero.
func parseWhen(s string, now time.Time) (time.Time, error) {
	switch s {
	case "now":
		return now, nil
	case "all":
		return time.Time{}, nil
	}
	if m := agoRE.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return time.Time{}, err
		}
		days := 1
		if m[2] == "w" {
			days = 7
		}
		return now.AddDate(0, 0, -n*days), nil
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	if t, err := time.ParseInLocation(time.DateOnly, s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a time: use a date such as 2026-10-01, an RFC 3339 time, or how long ago, such as 30d, 2w or 36h", s)
}

// timeText is a duration to the second, such as 2h14m or 45s.
func timeText(seconds float64) string {
	d := time.Duration(seconds * float64(time.Second)).Round(time.Second)
	if d >= 24*time.Hour {
		d = d.Round(time.Minute)
	}
	return d.String()
}

func runsReportCmd(g *globals) *cobra.Command {
	var action, target, since, until, output string
	var limit int
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Rank the manual steps by the time people spent on them",
		Long: `Rank the manual steps of all actions by the time people spent on them, to show
which one is worth automating next. It reads the audit logs, as runs does.

A manual step's time is how long after the line before it in the audit log,
the previous step's result or the run's start, the operator confirmed it. A
resumed run starts with its own line, so the pause between an interruption and
the resume isn't counted; a person who leaves the prompt open is. The typical
time is the median, which one such wait doesn't move. A step is ranked by its
total time, over the runs that confirmed it. Gates are left out. Audit logs
from before they said whether a step is a gate are read as manual steps unless
a --yes passed the step, and the report says so.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			now := time.Now()
			to, err := parseWhen(until, now)
			if err != nil {
				return withCode(ExitUsage, fmt.Errorf("--until: %w", err))
			}
			// A start given as how long ago counts back from --until, so
			// --until 2026-10-01 alone reports the month before it.
			from, err := parseWhen(since, to)
			if err != nil {
				return withCode(ExitUsage, fmt.Errorf("--since: %w", err))
			}
			if !from.IsZero() && !from.Before(to) {
				return withCode(ExitUsage, fmt.Errorf("--since %s is not before --until %s", since, until))
			}
			st, err := g.openStore(cmd.Context())
			if err != nil {
				return withCode(ExitUsage, err)
			}
			rows, err := manualReport(cmd.Context(), st, runQuery{action: action, target: target, since: from}, to, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			total := len(rows)
			if limit > 0 && len(rows) > limit {
				rows = rows[:limit]
			}
			out := cmd.OutOrStdout()
			assumed := 0
			for _, r := range rows {
				if r.AssumedManual {
					assumed++
				}
			}
			if assumed > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: %d of these steps are in audit lines that don't say whether they are manual steps or gates, so a gate may be among them\n", assumed)
			}
			if output == "json" {
				for _, r := range rows {
					writeJSON(out, r)
				}
				return nil
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, "no manual steps confirmed in this time")
				return nil
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ACTION\tSTEP\tRUNS\tTOTAL\tTYPICAL\tLONGEST\tCONFIRMED BY")
			for _, r := range rows {
				var who []string
				for _, u := range r.Users[:min(len(r.Users), 3)] {
					who = append(who, fmt.Sprintf("%s (%d)", dash(u.User), u.Count))
				}
				if len(r.Users) > 3 {
					who = append(who, fmt.Sprintf("and %d more", len(r.Users)-3))
				}
				// Everything here comes from the audit log, whose values
				// can hold escape sequences.
				fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", printable.Line(r.Action), printable.Line(r.Step), r.Runs,
					timeText(r.TotalSeconds), timeText(r.TypicalSeconds), timeText(r.LongestSeconds), printable.Line(strings.Join(who, ", ")))
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if total > len(rows) {
				fmt.Fprintf(out, "%d more manual steps; --limit 0 shows all\n", total-len(rows))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&action, "action", "", `only steps of this action, such as "site release deploy", or of all actions under "site release"`)
	f.StringVar(&target, "target", "", "only runs against this target")
	f.StringVar(&since, "since", "30d", "from this time: a date, an RFC 3339 time, how long before --until (30d, 2w, 36h), or all")
	f.StringVar(&until, "until", "now", "up to this time: a date, an RFC 3339 time, how long ago, or now")
	f.IntVar(&limit, "limit", 20, "show at most this many steps; 0 shows all")
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per step")
	return cmd
}
