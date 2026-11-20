// Package shellquote writes a command's arguments as one line a person can
// read and paste into a POSIX shell.
package shellquote

import "strings"

// Join returns args as a shell command line: an argument of only letters,
// digits and the characters in safe is shown as it is, any other in single
// quotes.
func Join(args ...string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = arg(a)
	}
	return strings.Join(quoted, " ")
}

const safe = "_-./:=@%+,"

func arg(a string) string {
	if a != "" && strings.Trim(a, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"+safe) == "" {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}
