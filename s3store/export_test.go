package s3store

import "time"

// SetTimings shortens the lease of the stores opened from settings, for tests
// of a whole tool, until the test ends.
func SetTimings(cleanup func(func()), ttl, renew, grace time.Duration) {
	old := timings
	timings.ttl, timings.renew, timings.grace = ttl, renew, grace
	cleanup(func() { timings = old })
}
