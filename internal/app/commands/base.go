// Package commands holds the use cases that change the pager data. Each change
// writes one audit entry and its events in the transaction of the change.
package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/transaction"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
)

// Base has the dependencies that all commands share.
type Base struct {
	// Tx runs a change in a transaction.
	Tx transaction.Transactor
	// Audit writes the audit entries in the transaction of the context.
	Audit audit.Writer
	// Refusals writes the audit entries of refused requests. It is required.
	Refusals *Refusals
	// NotifyAudit tells the audit relay that a new entry exists. It runs after
	// the commit. It can be nil.
	NotifyAudit func()
	// Log is the logger. A nil value means slog.Default.
	Log *slog.Logger
	// Now is the clock. A nil value means time.Now.
	Now func() time.Time
	// NewID makes the ID of a resource. A nil value makes a UUIDv7.
	NewID func() (string, error)
	// ClientID is the client ID of the service. It is the actor of a change that
	// has no principal, for example a provider notification.
	ClientID string
}

func (b *Base) check() error {
	if b.Tx == nil || b.Audit == nil || b.Refusals == nil {
		return errors.New("make the command: the transactor, the audit writer, and the refusals writer are required")
	}
	if b.Log == nil {
		b.Log = slog.Default()
	}
	if b.Now == nil {
		b.Now = time.Now
	}
	if b.NotifyAudit == nil {
		b.NotifyAudit = func() {}
	}
	if b.NewID == nil {
		b.NewID = newID
	}
	return nil
}

func newID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// timestamp returns the time that the database keeps: UTC with a precision of
// microseconds.
func timestamp(now func() time.Time) time.Time { return now().UTC().Truncate(time.Microsecond) }

// violation makes the 422 error of a failed check.
func violation(v *domain.Violation) *apperrors.ValidationError {
	fields := make([]apperrors.FieldError, 0, len(v.Fields))
	for _, e := range v.Fields {
		fields = append(fields, apperrors.FieldError{Field: e.Field, Code: e.Code, Message: e.Message})
	}
	return &apperrors.ValidationError{Code: v.Code, Fields: fields}
}

// writeAudit writes the audit entry of a successful change in the transaction
// of the context, and tells the audit relay after the commit.
func (b *Base) writeAudit(ctx context.Context, e audit.Entry) error {
	e.Result = audit.Success
	if err := b.Audit.Write(ctx, e); err != nil {
		return &writeError{what: "audit entry", err: err}
	}
	b.Tx.AfterCommit(ctx, func(context.Context) { b.NotifyAudit() })
	return nil
}

// failure maps the error of the transaction of a change. A database error gives
// 503. A rule error of the audit writer gives a plain error that the server maps
// to 500 internal_error.
func (b *Base) failure(ctx context.Context, what string, err error, unavailable bool) error {
	if mapped := writeFailure(ctx, b.Log, err); mapped != nil {
		return mapped
	}
	if unavailable {
		return apperrors.NewUnavailable()
	}
	return fmt.Errorf("%s change: %w", what, err)
}

// refuse writes the audit entry of a refused request with the result invalid.
func (b *Base) refuse(ctx context.Context, p auth.Principal, action, targetType, targetID, code, summary string) {
	b.Refusals.Write(ctx, p, Refused{
		Action: action, Result: audit.Invalid, TargetType: targetType, TargetID: targetID, Code: code, Summary: summary,
	})
}
