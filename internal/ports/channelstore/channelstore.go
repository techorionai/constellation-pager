// Package channelstore is the port of the notification channel store.
package channelstore

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the channel does not exist.
	ErrNotFound = errors.New("notification channel not found")
	// ErrNameTaken means that another channel has the name.
	ErrNameTaken = errors.New("the notification channel name is taken")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last channel of a page.
type Cursor struct {
	At time.Time
	ID string
}

// Store keeps the notification channels. A method that changes data joins the
// transaction in the context.
type Store interface {
	// Create adds a channel. It returns ErrNameTaken.
	Create(ctx context.Context, c domain.Channel) error
	// Get returns a channel, or ErrNotFound.
	Get(ctx context.Context, id string) (domain.Channel, error)
	// GetForUpdate returns a channel and locks its row, or returns ErrNotFound.
	GetForUpdate(ctx context.Context, id string) (domain.Channel, error)
	// List returns at most limit channels, newest first, after the cursor.
	List(ctx context.Context, after *Cursor, limit int) ([]domain.Channel, error)
	// ListEnabled returns all enabled channels.
	ListEnabled(ctx context.Context) ([]domain.Channel, error)
	// Update writes the mutable fields of the channel. It returns ErrNotFound or
	// ErrNameTaken.
	Update(ctx context.Context, c domain.Channel) error
	// Disable sets enabled to false and the reason, if the channel is enabled. It
	// returns true if the channel changed.
	Disable(ctx context.Context, id string, reason domain.DisabledReason, now time.Time) (bool, error)
	// Delete deletes a channel, or returns ErrNotFound.
	Delete(ctx context.Context, id string) error
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
