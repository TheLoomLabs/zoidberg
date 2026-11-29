package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	// A tool is often run from a container with no time zone database, and
	// a window names its zone: the database is part of the program.
	_ "time/tzdata"
)

// A window is when runs that change things are allowed against a target:
//
//	{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}
//
// days are the days the window starts on, such as "mon-fri" or "sat,sun",
// every day when left out. from and to are 24-hour times in the zone, to
// is the end of the window, and "24:00" is midnight at the end of the day.
// When to is before from the window runs past midnight, into the next day:
// "fri" with 22:00 to 05:00 is open until Saturday 05:00.
//
// Windows go by the clock on the wall in the zone, so a zone's changes
// between summer and winter time move them with it: a night that has an
// hour more or less has a window that is an hour longer or shorter.
type window struct {
	Days string `json:"days"`
	From string `json:"from"`
	To   string `json:"to"`
	Zone string `json:"zone"`

	// Set when the file is checked.
	days     [7]bool // by time.Weekday
	from, to int     // minutes after midnight
	loc      *time.Location
}

// now and userZone are the clock and the user's time zone, which tests set.
var (
	now      = time.Now
	userZone = func() *time.Location { return time.Local }
)

var dayNames = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// check parses the window, with an error that says what to write instead.
func (w *window) check() error {
	// A week starts on Monday, so mon-sun and sat-mon read as they sound.
	order := [7]time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday}
	index := func(name string) (int, error) {
		for i, d := range order {
			if dayNames[d] == strings.ToLower(strings.TrimSpace(name)) {
				return i, nil
			}
		}
		return 0, fmt.Errorf("days: %q is not a day: use mon, tue, wed, thu, fri, sat or sun, in a list such as sat,sun or a range such as mon-fri", strings.TrimSpace(name))
	}
	if strings.TrimSpace(w.Days) == "" {
		for i := range w.days {
			w.days[i] = true
		}
	} else {
		for part := range strings.SplitSeq(w.Days, ",") {
			from, to, isRange := strings.Cut(part, "-")
			a, err := index(from)
			if err != nil {
				return err
			}
			b := a
			if isRange {
				if b, err = index(to); err != nil {
					return err
				}
			}
			for i := a; ; i = (i + 1) % 7 {
				w.days[order[i]] = true
				if i == b {
					break
				}
			}
		}
	}
	var err error
	if w.from, err = minutes("from", w.From, false); err != nil {
		return err
	}
	if w.to, err = minutes("to", w.To, true); err != nil {
		return err
	}
	if w.from == w.to {
		return errors.New(`from and to are the same time: for the whole day, write from "00:00" and to "24:00"`)
	}
	if w.Zone == "" {
		return errors.New(`zone is missing: name the window's time zone, such as "Europe/Berlin" or "UTC"`)
	}
	if w.Zone == "Local" {
		return errors.New(`zone "Local" is whatever zone the machine is in: name one, such as "Europe/Berlin"`)
	}
	return w.checkZone()
}

// zoneDirs are the places the system keeps its time zone files, as Go's
// time package looks for them.
var zoneDirs = []string{"/usr/share/zoneinfo", "/usr/share/lib/zoneinfo", "/usr/lib/locale/TZ", "/etc/zoneinfo"}

// checkZone loads the window's zone. The name must be exactly an IANA name,
// such as Europe/Berlin: a file system that ignores case, as a Mac's does,
// loads europe/berlin, and a targets file that does would stop working on
// Linux. So does a name with no region, such as CET or EST, which means a
// fixed offset, with no summer time, that people don't expect.
func (w *window) checkZone() error {
	bad := func(hint string) error {
		return fmt.Errorf("zone %q is not a time zone name such as Europe/Berlin or America/New_York%s", w.Zone, hint)
	}
	suggest := func() string {
		if s := zoneSuggestion(w.Zone); s != "" && s != w.Zone {
			return fmt.Sprintf(" (did you mean %s?)", s)
		}
		return ""
	}
	switch {
	case w.Zone == "UTC":
	case !strings.Contains(w.Zone, "/"):
		hint := ` (a name with no region, such as CET or EST, is a fixed offset: use the region's name; "UTC" is the one exception)`
		if zoneSuggestion(w.Zone) == "UTC" {
			hint = suggest() // utc
		}
		return bad(hint)
	}
	// The file system resolves Europe//Berlin and ./Europe/Berlin to the file,
	// but they aren't the name, and a name is written one way.
	for part := range strings.SplitSeq(w.Zone, "/") {
		if part == "" || part == "." || part == ".." {
			return bad("")
		}
	}
	loc, err := time.LoadLocation(w.Zone)
	if err != nil {
		return bad(suggest())
	}
	if s := zoneSuggestion(w.Zone); s != "" && s != w.Zone {
		return bad(suggest())
	}
	w.loc = loc
	return nil
}

// zoneSuggestion is the name as the system's time zone files spell it, found
// one part at a time by ignoring case, or "" when there is no such file or
// no zone directory to look in.
func zoneSuggestion(name string) string {
	for _, dir := range zoneDirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		var parts []string
		for part := range strings.SplitSeq(name, "/") {
			entries, err := os.ReadDir(filepath.Join(append([]string{dir}, parts...)...))
			if err != nil {
				return ""
			}
			found := ""
			for _, e := range entries {
				if e.Name() == part {
					found = part
					break
				}
				if found == "" && strings.EqualFold(e.Name(), part) {
					found = e.Name()
				}
			}
			if found == "" {
				return ""
			}
			parts = append(parts, found)
		}
		return strings.Join(parts, "/")
	}
	return ""
}

// digits reports whether s is only the digits 0 to 9: Atoi alone also takes
// a sign.
func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// minutes reads a time such as 22:00. end allows 24:00.
func minutes(field, s string, end bool) (int, error) {
	h, m, ok := strings.Cut(s, ":")
	hours, herr := strconv.Atoi(h)
	mins, merr := strconv.Atoi(m)
	if !ok || herr != nil || merr != nil || !digits(h) || !digits(m) || len(h) != 2 || len(m) != 2 || mins > 59 || hours > 24 || hours == 24 && (!end || mins != 0) {
		extra := ""
		if end {
			extra = `, or "24:00" for the end of the day`
		}
		return 0, fmt.Errorf(`%s: %q is not a time: use 24-hour hours and minutes such as "22:00"%s`, field, s, extra)
	}
	return hours*60 + mins, nil
}

// String is the window as it is written.
func (w window) String() string {
	days := w.Days
	if strings.TrimSpace(days) == "" {
		days = "every day"
	}
	return days + " " + w.From + "-" + w.To + " " + w.Zone
}

// contains reports whether t is in the window.
func (w window) contains(t time.Time) bool {
	l := t.In(w.loc)
	m := l.Hour()*60 + l.Minute()
	today := w.days[l.Weekday()]
	if w.from < w.to {
		return today && m >= w.from && m < w.to
	}
	// Past midnight: today's part is the evening, and yesterday's window
	// still runs into this morning.
	return today && m >= w.from || w.days[(l.Weekday()+6)%7] && m < w.to
}

// opensAfter is when the window next opens after t.
func (w window) opensAfter(t time.Time) (time.Time, bool) {
	l := t.In(w.loc)
	for d := range 9 { // every weekday comes round within a week
		day := l.AddDate(0, 0, d)
		if !w.days[day.Weekday()] {
			continue
		}
		open := time.Date(day.Year(), day.Month(), day.Day(), w.from/60, w.from%60, 0, 0, w.loc)
		// A start that falls in the hour the clocks skip is read as a time on
		// either side of it: the window opens at the first minute it holds.
		held := false
		for range 180 {
			if held = w.contains(open); held {
				break
			}
			open = open.Add(time.Minute)
		}
		if !held {
			continue // the whole window falls in the skipped hour: not this day
		}
		if open.After(t) {
			return open, true
		}
	}
	return time.Time{}, false
}

// windowOpen reports whether runs may start against the target at t. It is
// true with no windows. When it is false, next is when a window next opens.
func (t *target) windowOpen(at time.Time) (open bool, next time.Time, win window) {
	if len(t.Windows) == 0 {
		return true, time.Time{}, window{}
	}
	for _, w := range t.Windows {
		if w.contains(at) {
			return true, time.Time{}, w
		}
	}
	for _, w := range t.Windows {
		if n, ok := w.opensAfter(at); ok && (next.IsZero() || n.Before(next)) {
			next, win = n, w
		}
	}
	return false, next, win
}

// windowList is the target's windows as a sentence part.
func (t *target) windowList() string {
	var s []string
	for _, w := range t.Windows {
		s = append(s, w.String())
	}
	return strings.Join(s, "; ")
}

// closedMessage says that the target's window is closed, which windows it
// has and when the next one opens, in the window's zone and in the user's.
func (t *target) closedMessage(at time.Time, user *time.Location) string {
	_, next, win := t.windowOpen(at)
	msg := fmt.Sprintf("target %s is outside its maintenance window (%s)", t.name, t.windowList())
	if next.IsZero() {
		return msg
	}
	const layout = "Mon 2006-01-02 15:04 MST"
	there := next.In(win.loc).Format(layout)
	msg += "; the next one opens " + there
	if here := next.In(user).Format(layout); here != there {
		msg += " (" + here + " for you)"
	}
	return msg
}
