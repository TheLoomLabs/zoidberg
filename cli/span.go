package cli

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/spf13/pflag"
)

// maxSpanDays keeps a length of days or weeks within what a Duration holds
// (about 292 years); no field takes anywhere near this.
const maxSpanDays = 36500

var daysRE = regexp.MustCompile(`^(\d+)([dw])$`)

// spanDays reads a whole number of days or weeks, such as 30d or 2w, as days.
func spanDays(s string) (days int, ok bool) {
	m := daysRE.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n > maxSpanDays {
		return 0, false
	}
	if m[2] == "w" {
		n *= 7
	}
	return n, n <= maxSpanDays
}

// parseSpan reads a length of time that a person writes, in a flag or in the
// targets file: a whole number of days or weeks (30d, 2w; a day is 24 hours),
// or a Go duration (36h, 90m, 30s). Every length of time the tool reads from
// people goes through it, so that they are written one way everywhere. The
// caller checks the range.
func parseSpan(s string) (time.Duration, error) {
	if days, ok := spanDays(s); ok {
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

// spanValue is a flag that holds a length of time, read by parseSpan, so that a flag takes what
// a field of the targets file takes: 30d and 2w as well as 36h.
type spanValue struct{ d *time.Duration }

func (v spanValue) String() string {
	if v.d == nil {
		return "0s"
	}
	return v.d.String()
}

func (v spanValue) Set(s string) error {
	d, err := parseSpan(s)
	if err != nil {
		// In the words every other length of time is refused in, not time.ParseDuration's, which
		// says d is an unknown unit of a flag that takes 1d.
		return fmt.Errorf("want a length of time, such as \"30d\", \"2w\" or \"12h\", not %q", s)
	}
	*v.d = d
	return nil
}

func (spanValue) Type() string { return "duration" }

// spanVar defines a flag that holds a length of time, as DurationVar does, but read by parseSpan.
func spanVar(f *pflag.FlagSet, p *time.Duration, name string, def time.Duration, usage string) {
	*p = def
	f.Var(spanValue{p}, name, usage)
}
