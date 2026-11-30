package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/ports/ratelimit"
)

// IntakeLimits are the 2 rate limits of the Grafana intake (plan 002 D3): one for
// each client IP address, and one for each alert source. Both use the counter of
// the rate limit port. If the counter fails, a counter in memory for each key
// gives the same limit, so a failed counter does not stop the alerts and does
// not remove the limit (pager#1 D10).
type IntakeLimits struct {
	limiter  ratelimit.Limiter
	ipLimit  int
	srcLimit int
	ipMem    *RefusedLimiter
	srcMem   *RefusedLimiter
	failed   metric.Int64Counter
	log      *slog.Logger
}

// NewIntakeLimits makes the limits. ipLimit and sourceLimit are the largest
// number of requests in one minute.
func NewIntakeLimits(limiter ratelimit.Limiter, ipLimit, sourceLimit int, now func() time.Time, log *slog.Logger) (*IntakeLimits, error) {
	if limiter == nil || ipLimit < 1 || sourceLimit < 1 {
		return nil, errors.New("make the intake limits: the limiter and limits of 1 or more are required")
	}
	if log == nil {
		log = slog.Default()
	}
	failed, err := otel.Meter("pager").Int64Counter("constellation.pager.ratelimit.check_failed",
		metric.WithUnit("{check}"),
		metric.WithDescription("Intake rate limit checks that failed. The intake used the limit in memory."))
	if err != nil {
		return nil, fmt.Errorf("make the rate limit failure counter: %w", err)
	}
	return &IntakeLimits{
		limiter: limiter, ipLimit: ipLimit, srcLimit: sourceLimit, failed: failed, log: log,
		ipMem: NewRefusedLimiter(ipLimit, now), srcMem: NewRefusedLimiter(sourceLimit, now),
	}, nil
}

// CheckIP counts one request of a client IP address. It returns a 429 error when
// the address is over its limit.
func (l *IntakeLimits) CheckIP(ctx context.Context, ip string) error {
	return l.check(ctx, "intake-ip:"+ip, ip, l.ipLimit, l.ipMem)
}

// CheckSource counts one request of an alert source. It returns a 429 error when
// the source is over its limit.
func (l *IntakeLimits) CheckSource(ctx context.Context, sourceID string) error {
	return l.check(ctx, "intake-source:"+sourceID, sourceID, l.srcLimit, l.srcMem)
}

func (l *IntakeLimits) check(ctx context.Context, key, memKey string, limit int, mem *RefusedLimiter) error {
	dec, err := l.limiter.Allow(ctx, key, limit, intakeWindow)
	if err != nil {
		l.failed.Add(context.WithoutCancel(ctx), 1)
		l.log.WarnContext(ctx, "the intake rate limit cannot be checked", "error_type", fmt.Sprintf("%T", err))
		if mem.Allow(memKey) {
			return nil
		}
		return rateLimited(intakeWindow)
	}
	if dec.Allowed {
		return nil
	}
	return rateLimited(dec.RetryAfter)
}

// rateLimited makes the 429 error. The body has no limit key and no limit value.
func rateLimited(retry time.Duration) error {
	pe := apperrors.NewProblem(429, CodeRateLimited, "The client sent too many requests. Try again later.")
	pe.RetryAfter = max(retry, time.Second)
	return pe
}
