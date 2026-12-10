package cli

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// writeRecord writes r as a Markdown change record, to paste into a ticket,
// a wiki or a postmortem. resume is the command that continues the run, if
// it can be continued.
//
// Everything in it comes from the audit log, which holds text from the
// tool's steps, from the systems they check and from the people who ran it.
// So each piece is shown as a code span, or escaped as text, and never as
// Markdown: a name, an error or a reason can't make a heading, a link, a
// tag or a table cell of its own. Control and invisible characters are
// shown as escapes, as in the text output.
func writeRecord(w io.Writer, r *runInfo, resume string) {
	p := func(format string, args ...any) { fmt.Fprintf(w, format, args...) }

	title := "Change record: " + mdText(r.Action)
	if r.Target != "" {
		title += " on " + mdText(r.Target)
	}
	p("# %s\n\n", title)

	p("| | |\n|---|---|\n")
	row := func(name, value string) { p("| %s | %s |\n", name, value) }
	row("Action", mdCode(r.Action))
	if r.Target != "" {
		row("Target", mdCode(r.Target))
	}
	started := utc(r.Started)
	if r.User != "" {
		started += " by " + mdCode(r.User)
	}
	row("Started", started)
	if r.Reason != "" {
		row("Reason", mdText(r.Reason))
	}
	if r.RecoveryTime != "" {
		row("Recovery", mdText(r.recoveryRow()))
	}
	if len(r.changeIDs) > 0 {
		var ids []string
		for _, id := range r.changeIDs {
			ids = append(ids, mdCode(id))
		}
		row("Change", strings.Join(ids, ", "))
	}
	if r.Standard {
		row("Standard", "standard change, no plan")
	}
	if pl := r.Plan; pl != nil {
		row("Plan", mdCode(pl.ID)+", planned by "+mdCode(pl.PlannedBy)+" at "+utc(pl.PlannedAt)+", approved by "+mdCode(pl.ApprovedBy)+" at "+utc(pl.ApprovedAt))
	}
	if r.Reverts != "" {
		row("Undoes", "run "+mdCode(r.Reverts))
	}
	if r.Fleet != "" {
		row("Fleet", mdCode(r.Fleet))
	}
	if len(r.RevertedBy) > 0 {
		var ids []string
		for _, id := range r.RevertedBy {
			ids = append(ids, "run "+mdCode(id))
		}
		row("Undone by", strings.Join(ids, ", "))
	}
	if r.OutsideWindow {
		row("Window", "started outside the maintenance window, with `--outside-window`")
	}
	if !r.Ended.Equal(r.Started) {
		row("Ended", utc(r.Ended))
	}
	row("Result", recordResult(r))
	row("Run", mdCode(r.ID))
	if proc := r.process(); proc != "" {
		row("Process", mdCode(proc))
	}
	p("\n")

	if len(r.Params) > 0 {
		p("## Values\n\n| Name | Value |\n|---|---|\n")
		for _, k := range slices.Sorted(maps.Keys(r.Params)) {
			p("| %s | %s |\n", mdCode(k), mdCode(r.Params[k]))
		}
		p("\n")
	}

	// Each invocation of the run, the first and each resume, is a section
	// of its own, in the order they happened.
	var parts [][]auditLine
	for _, l := range r.Lines {
		if l.Run == "start" || len(parts) == 0 {
			parts = append(parts, nil)
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], l)
	}
	var errs, credentials []auditLine
	for i, part := range parts {
		switch {
		case len(parts) == 1:
			p("## Steps\n\n")
		case part[0].Resume:
			p("## Attempt %d, resumed\n\n", i+1)
		default:
			p("## Attempt %d\n\n", i+1)
		}
		if first := part[0]; first.Run == "start" && len(parts) > 1 {
			line := utc(first.Time)
			if first.User != "" {
				line += " by " + mdCode(first.User)
			}
			if first.OutsideWindow {
				line += ", outside the maintenance window"
			}
			if first.Change != "" {
				line += ", change " + mdCode(first.Change)
			}
			if first.Reason != "" {
				line += ": " + mdText(first.Reason)
			}
			p("%s\n\n", line)
		}
		p("| Time | Step | Result | Took | By |\n|---|---|---|---|---|\n")
		prev := time.Time{}
		for _, l := range part {
			switch l.Run {
			case "start":
				prev = l.Time
				continue
			case "end":
				p("| %s | | %s | | |\n", clock(l.Time), "ended: "+mdText(l.Result))
				continue
			}
			step := mdCode(l.Step)
			switch l.Kind {
			case "manual":
				step += " (manual step)"
			case "gate":
				step += " (gate)"
			}
			if l.Lease != "" {
				// A credential made for the run, or ended: its own table, below.
				credentials = append(credentials, l)
				continue
			}
			result := stepResult(l)
			took := ""
			if !prev.IsZero() {
				took = tookText(l.Time.Sub(prev))
			}
			prev = l.Time
			by := ""
			if l.User != "" {
				by = mdCode(l.User)
			}
			if l.Yes {
				by += " (--yes)"
			}
			if l.ConfirmedBy != "" {
				by += ", confirmed by " + mdCode(l.ConfirmedBy)
			}
			p("| %s | %s | %s | %s | %s |\n", clock(l.Time), step, result, took, strings.TrimSpace(by))
			if l.Error != "" {
				errs = append(errs, l)
			}
		}
		p("\n")
	}

	if len(credentials) > 0 {
		p("## Credentials\n\nCredentials made for the run, and revoked when it ended. The credentials' values are not recorded; the lease lets whoever may revoke it do that.\n\n| Time | Credential | Result | Lease | Ends |\n|---|---|---|---|---|\n")
		for _, l := range credentials {
			ends := ""
			if !l.Expires.IsZero() {
				ends = clock(l.Expires)
			}
			p("| %s | %s | %s | %s | %s |\n", clock(l.Time), mdCode(l.Path), mdText(strings.TrimPrefix(l.Result, "credential-")), mdCode(l.Lease), ends)
			if l.Error != "" {
				errs = append(errs, l)
			}
		}
		p("\n")
	}
	if len(errs) > 0 {
		p("## Errors\n\n")
		for _, l := range errs {
			what := l.Step
			if what == "" {
				what = l.Path // a credential that was not revoked
			}
			p("- %s, %s%s: %s\n", clock(l.Time), mdCode(what), attemptText(l), codeFree(l.Error))
		}
		p("\n")
	}
	if resume != "" {
		p("The run didn't finish. Continue it with %s\n", codeFree(resume))
	}
}

// process is the fingerprint of the steps that ran, from the audit lines
// that say it: logs from before it was recorded have none.
func (r *runInfo) process() string {
	for _, l := range r.Lines {
		if l.Process != "" {
			return l.Process
		}
	}
	return ""
}

func recordResult(r *runInfo) string {
	res := mdCode(dash(r.Result))
	if r.FailedStep != "" {
		res += " at " + mdCode(r.FailedStep)
	}
	return res
}

// stepResult says what a step's audit result means in words a reader of the
// record needs, as a column of the table.
func stepResult(l auditLine) string {
	var s string
	switch l.Result {
	case "applied":
		s = "done"
	case "skipped", "would-skip":
		s = "already done"
	case "resumed":
		s = "done in an earlier attempt"
	case "waited":
		s = "done, after waiting"
	case "confirmed":
		s = "confirmed"
		if l.ConfirmedBy != "" {
			s = "confirmed by " + mdCode(l.ConfirmedBy)
		} else if l.Via != "" {
			s = "confirmed, from their own terminal"
		}
	case "awaiting":
		s = "waiting for another person"
		if l.Who != "" {
			s += ": " + mdText(l.Who)
		}
	case "not-undone":
		s = "not undone: it has no undo"
	case "would-apply":
		s = "would change"
	case "would-ask":
		s = "would ask"
	case "would-wait":
		s = "would wait"
	default:
		// failed, refused, retrying, and a result a later version adds.
		s = mdText(l.Result)
	}
	switch {
	case l.Waited != "":
		s += fmt.Sprintf(" (%s, %d checks)", mdText(l.Waited), l.Checks)
	case l.Checks > 0:
		s += fmt.Sprintf(" (%d checks)", l.Checks)
	}
	return s + attemptText(l)
}

func attemptText(l auditLine) string {
	if l.Attempt > 0 {
		return fmt.Sprintf(" (attempt %d)", l.Attempt)
	}
	return ""
}

// utc is a time as a ticket reader anywhere reads it.
func utc(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") + " UTC" }

func clock(t time.Time) string { return t.UTC().Format(time.TimeOnly) }

// tookText is how long a step took, to the second: under one second it says so.
func tookText(d time.Duration) string {
	if d < time.Second {
		return "under 1s"
	}
	return timeText(d.Seconds())
}

// mdText is s as plain text in Markdown: no character that Markdown treats
// specially stays one, so s can't make markup, a link, a tag or a table
// cell. It is for prose in a table cell or after a label, never at the start
// of a line.
func mdText(s string) string {
	s = printable.Line(s)
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '`', '*', '_', '[', ']', '<', '>', '&', '|', '~', '#', '!', '$':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// mdCode is s as a code span in a table cell: a pipe is escaped so it
// doesn't end the cell. codeFree is one outside a table.
func mdCode(s string) string { return codeSpan(s, true) }

func codeFree(s string) string { return codeSpan(s, false) }

// codeSpan is s as a code span, which Markdown shows as it is. The span is
// fenced with more backticks than s has in a row.
func codeSpan(s string, inTable bool) string {
	s = printable.Line(s)
	if inTable {
		s = strings.ReplaceAll(s, "|", `\|`)
	}
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") {
		s = " " + s + " "
	}
	if s == "" {
		return "-"
	}
	return fence + s + fence
}
