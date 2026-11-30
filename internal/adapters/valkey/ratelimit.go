// Package valkey is the Valkey adapter of the rate limit port.
package valkey

import (
	"context"
	"errors"
	"fmt"
	"time"

	valkeygo "github.com/valkey-io/valkey-go"

	"github.com/techorionai/constellation-pager/internal/ports/ratelimit"
)

const callTimeout = 2 * time.Second

// Limiter counts requests in a fixed window with INCR and EXPIRE NX in one
// MULTI/EXEC transaction. The user of the service has no scripting right, so the
// adapter uses no script.
type Limiter struct {
	client valkeygo.Client
	key    func(parts ...string) string
}

var _ ratelimit.Limiter = (*Limiter)(nil)

// New makes the limiter. key makes a key with the key prefix of the service.
func New(client valkeygo.Client, key func(parts ...string) string) (*Limiter, error) {
	if client == nil || key == nil {
		return nil, errors.New("valkey rate limiter: the client and the key function are required")
	}
	return &Limiter{client: client, key: key}, nil
}

// Allow counts one request for the key. The key part must not have a colon that
// a caller chose: the service passes an app key.
func (l *Limiter) Allow(ctx context.Context, name string, limit int, window time.Duration) (ratelimit.Decision, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	k := l.key("rl", name)
	seconds := max(int64(window/time.Second), 1)
	res := l.client.DoMulti(ctx,
		l.client.B().Multi().Build(),
		l.client.B().Incr().Key(k).Build(),
		l.client.B().Expire().Key(k).Seconds(seconds).Nx().Build(),
		l.client.B().Pttl().Key(k).Build(),
		l.client.B().Exec().Build())
	for _, r := range res {
		if err := r.Error(); err != nil {
			return ratelimit.Decision{}, fmt.Errorf("count request: %w", err)
		}
	}
	replies, err := res[len(res)-1].ToArray()
	if err != nil {
		return ratelimit.Decision{}, fmt.Errorf("count request: %w", err)
	}
	if len(replies) != 3 {
		return ratelimit.Decision{}, fmt.Errorf("count request: %d replies, want 3", len(replies))
	}
	n, err := replies[0].AsInt64()
	if err != nil {
		return ratelimit.Decision{}, fmt.Errorf("count request: %w", err)
	}
	if n <= int64(limit) {
		return ratelimit.Decision{Allowed: true}, nil
	}
	ttl, err := replies[2].AsInt64()
	if err != nil || ttl < 0 {
		ttl = window.Milliseconds()
	}
	return ratelimit.Decision{Allowed: false, RetryAfter: time.Duration(ttl) * time.Millisecond}, nil
}
