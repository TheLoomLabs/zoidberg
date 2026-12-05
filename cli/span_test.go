package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

// A flag that holds a length of time takes the forms a field of the targets file takes.
func TestASpanFlagTakesWhatTheTargetsFileTakes(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"30d": 30 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute,
		"20s": 20 * time.Second, "0": 0, "1.5h": 90 * time.Minute, "-5m": -5 * time.Minute,
	} {
		var d time.Duration
		f := pflag.NewFlagSet("x", pflag.ContinueOnError)
		spanVar(f, &d, "wait", 15*time.Minute, "usage")
		if d != 15*time.Minute {
			t.Errorf("the default is %v", d)
		}
		if err := f.Parse([]string{"--wait", in}); err != nil || d != want {
			t.Errorf("--wait %s: %v, %v; want %v", in, d, err, want)
		}
	}
	var d time.Duration
	f := pflag.NewFlagSet("x", pflag.ContinueOnError)
	spanVar(f, &d, "wait", time.Minute, "usage")
	for _, bad := range []string{"1d12h", "soon", "", "99999d"} {
		err := f.Parse([]string{"--wait=" + bad})
		if err == nil {
			t.Errorf("--wait=%q was read as %v", bad, d)
			continue
		}
		// It does not call d an unknown unit of a flag that takes 1d.
		if strings.Contains(err.Error(), "unknown unit") || !strings.Contains(err.Error(), `a length of time, such as "30d"`) {
			t.Errorf("--wait=%q: %v", bad, err)
		}
	}
	if got := f.Lookup("wait").DefValue; got != "1m0s" {
		t.Errorf("--help shows the default %q", got) // as DurationVar showed it
	}
}

// --confirm-wait, on an action and on apply, is such a flag.
func TestConfirmWaitTakesDays(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	_, errOut, err := w.exec("", "--target", "prod", "s", "r", "promote", "--dry-run", "--confirm-wait", "1d")
	if err != nil && strings.Contains(err.Error()+errOut, "confirm-wait") {
		t.Errorf("--confirm-wait 1d: %v\n%s", err, errOut)
	}
}

// Days and weeks stop where a Duration would overflow: 36500 days is read, one more is not.
func TestASpanOfDaysOrWeeksHasACap(t *testing.T) {
	for in, want := range map[string]bool{
		"36500d": true, "36501d": false, "5214w": true, "5215w": false, "99999999999999999999d": false, "0d": true,
	} {
		d, err := parseSpan(in)
		if (err == nil) != want {
			t.Errorf("%s: %v, %v; want ok=%v", in, d, err, want)
		}
	}
	if d, err := parseSpan("36500d"); err != nil || d != 36500*24*time.Hour {
		t.Errorf("36500d = %v, %v", d, err)
	}
}
