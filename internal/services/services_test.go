package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/techorionai/constellation-platform-go/retention"

	"github.com/techorionai/constellation-pager/internal/app/queries"
)

// R1 (review 005): a refused intake token is a caller error, so it has the info
// level. Another error has the error level.
func TestErrorLevelIntakeToken(t *testing.T) {
	err := fmt.Errorf("verify: %w", &queries.IntakeTokenError{Reason: queries.ReasonUnknown})
	if got := errorLevel(err); got != slog.LevelInfo {
		t.Errorf("refused token: level = %v, want info", got)
	}
	if got := errorLevel(errors.New("database down")); got != slog.LevelError {
		t.Errorf("other error: level = %v, want error", got)
	}
}

type fakePurger struct {
	n   int
	err error
	ran bool
}

func (f *fakePurger) Purge(context.Context, retention.PurgeParams) (int, error) {
	f.ran = true
	return f.n, f.err
}

// R9 (review 005): an error of one purger does not stop the next purger.
func TestPurgerSetRunsAll(t *testing.T) {
	first := &fakePurger{n: 2, err: errors.New("first failed")}
	second := &fakePurger{n: 3}
	n, err := purgerSet{first, second}.Purge(context.Background(), retention.PurgeParams{})
	if !second.ran {
		t.Fatal("the second purger did not run")
	}
	if n != 5 {
		t.Errorf("count = %d, want 5", n)
	}
	if err == nil || !errors.Is(err, first.err) {
		t.Errorf("error = %v, want the error of the first purger", err)
	}
}
