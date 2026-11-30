// Package sourcestore is the port of the alert source store.
package sourcestore

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the alert source does not exist.
	ErrNotFound = errors.New("alert source not found")
	// ErrNameTaken means that another alert source has the name.
	ErrNameTaken = errors.New("the alert source name is taken")
	// ErrTokenInUse means that another alert source has the token hash.
	ErrTokenInUse = errors.New("the token is in use")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last source of a page.
type Cursor struct {
	At time.Time
	ID string
}

// Record is an alert source with the hash of its current token.
type Record struct {
	Source    domain.AlertSource
	TokenHash []byte
}

// Which tells which token of a source the intake request had.
type Which string

// The tokens of a source.
const (
	TokenCurrent  Which = "current"
	TokenPrevious Which = "previous"
)

// TokenMatch is the result of the lookup of a token hash.
type TokenMatch struct {
	SourceID        string
	Kind            domain.SourceKind
	DefaultSeverity domain.Severity
	Which           Which
	// PreviousExpiresAt is the end of the grace period. It is set for the
	// previous token. The caller compares it with its clock.
	PreviousExpiresAt *time.Time
}

// Store keeps the alert sources. A method that changes data joins the
// transaction in the context.
type Store interface {
	// Create adds a source with the hash of its token. It returns ErrNameTaken or
	// ErrTokenInUse.
	Create(ctx context.Context, s domain.AlertSource, tokenHash []byte) error
	// Get returns a source, or ErrNotFound.
	Get(ctx context.Context, id string) (domain.AlertSource, error)
	// GetForUpdate returns a source and locks its row, or returns ErrNotFound.
	GetForUpdate(ctx context.Context, id string) (domain.AlertSource, error)
	// GetByNameForUpdate returns the record of the source with the name and locks
	// its row. It returns ErrNotFound if the name has no source.
	GetByNameForUpdate(ctx context.Context, name string) (Record, error)
	// List returns at most limit sources, newest first, after the cursor.
	List(ctx context.Context, after *Cursor, limit int) ([]domain.AlertSource, error)
	// Update writes the name, the description, the default severity, and the
	// update time. It returns ErrNotFound or ErrNameTaken.
	Update(ctx context.Context, s domain.AlertSource) error
	// Delete deletes a source, or returns ErrNotFound.
	Delete(ctx context.Context, id string) error
	// SetToken sets the new token of a source. If previousUntil is not nil, the
	// old token becomes the previous token until that time. If it is nil, the
	// service clears the previous token. It returns the changed source, ErrNotFound,
	// or ErrTokenInUse.
	SetToken(ctx context.Context, id string, tokenHash []byte, hint string, previousUntil *time.Time, now time.Time) (domain.AlertSource, error)
	// FindByToken finds the source with the token hash as its current or its
	// previous token. It returns ErrNotFound if no source has the hash, and also
	// if more than 1 source has it.
	FindByToken(ctx context.Context, tokenHash []byte) (TokenMatch, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
