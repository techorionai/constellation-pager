package commands_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/ratelimit"
)

type failingLimiter struct{}

func (failingLimiter) Allow(context.Context, string, int, time.Duration) (ratelimit.Decision, error) {
	return ratelimit.Decision{}, errors.New("the counter store is down")
}

// U14: when the limiter fails, the intake uses a counter in memory for each app.
// The intake still accepts requests inside the limit, and it refuses requests
// over the limit with 429 rate_limited. Another app has its own count.
func TestU14_IntakeLimitWhenLimiterFails(t *testing.T) {
	f := newFixture(t)
	intake, err := commands.NewIntake(f.deps, failingLimiter{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	send := func(app, key string) error {
		in := domain.Intake{Action: domain.ActionTrigger, DedupKey: key, Severity: domain.SeverityCritical, Summary: "Disk is full"}
		_, err := intake.Execute(context.Background(), commands.Intake{Principal: service(app), Input: in})
		return err
	}
	for _, key := range []string{"a", "b"} {
		if err := send("billing", key); err != nil {
			t.Fatalf("request %s inside the limit: %v", key, err)
		}
	}
	if err := send("billing", "c"); err == nil {
		t.Fatal("request over the limit: no error, want 429")
	}
	if err := send("search", "a"); err != nil {
		t.Fatalf("request of another app: %v", err)
	}
}
