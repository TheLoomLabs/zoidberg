// Package who is a seam for tests in other packages of this module that need
// the program to be more than one person, as a team is: they can't set the
// operating system user, so they set As.
package who

// As, when set, is who the program says is running it. Only tests set it.
var As func() string
