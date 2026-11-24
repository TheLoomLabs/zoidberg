package processtest

import "testing"

// WithTest gives r another test to report to.
func WithTest(r *Result, t testing.TB) *Result {
	c := *r
	c.t = t
	return &c
}
