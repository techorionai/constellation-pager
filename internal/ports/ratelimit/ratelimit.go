// Package ratelimit is the port of the rate limit counter.
package ratelimit

import (
	"context"
	"time"
)

// Decision is the result of a count.
type Decision struct {
	// Allowed is true if the request is inside the limit.
	Allowed bool
	// RetryAfter is the time to the end of the window. It is set when Allowed
	// is false.
	RetryAfter time.Duration
}

// Limiter counts requests in a fixed window.
type Limiter interface {
	// Allow counts one request for the key. The window starts at the first
	// request of the key.
	Allow(ctx context.Context, key string, limit int, window time.Duration) (Decision, error)
}
