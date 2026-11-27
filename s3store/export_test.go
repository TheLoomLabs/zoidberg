package s3store

import (
	"net/http"
	"time"
)

// SetTimings shortens the lease of the stores opened from settings, for tests
// of a whole tool, until the test ends.
func SetTimings(cleanup func(func()), ttl, renew, grace time.Duration) {
	old := timings
	timings.ttl, timings.renew, timings.grace = ttl, renew, grace
	cleanup(func() { timings = old })
}

// SetFailureTimeouts sets how long a history line may take, and how long once
// the store has stopped answering, until the test ends.
func SetFailureTimeouts(cleanup func(func()), normal, failed time.Duration) {
	oldN, oldF := appendTimeout, failedTimeout
	appendTimeout, failedTimeout = normal, failed
	cleanup(func() { appendTimeout, failedTimeout = oldN, oldF })
}

// SetHTTPClient makes the stores opened from settings use c until the test ends.
func SetHTTPClient(cleanup func(func()), c *http.Client) {
	old := httpClient
	httpClient = c
	cleanup(func() { httpClient = old })
}

// SetContactTimeout sets how long a store's first request may take, until the
// test ends.
func SetContactTimeout(cleanup func(func()), d time.Duration) {
	old := contactTimeout
	contactTimeout = d
	cleanup(func() { contactTimeout = old })
}
