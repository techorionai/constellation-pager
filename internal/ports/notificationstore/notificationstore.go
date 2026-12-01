// Package notificationstore is the port of the notification queue and log.
package notificationstore

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the notification does not exist.
	ErrNotFound = errors.New("notification not found")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last notification of a page.
type Cursor struct {
	At time.Time
	ID string
}

// FailedRow is a notification that a bulk change set to failed.
type FailedRow struct {
	NotificationID string
	// AlertID is empty for a test notification.
	AlertID   string
	ChannelID string
}

// Store keeps the notifications. A method that changes data joins the
// transaction in the context.
type Store interface {
	// Insert adds the notifications.
	Insert(ctx context.Context, n []domain.Notification) error
	// ListByAlert returns at most limit notifications of an alert, newest first,
	// after the cursor.
	ListByAlert(ctx context.Context, alertID string, after *Cursor, limit int) ([]domain.Notification, error)
	// ListByChannel returns at most limit notifications of a channel, newest first,
	// after the cursor.
	ListByChannel(ctx context.Context, channelID string, after *Cursor, limit int) ([]domain.Notification, error)
	// Claim takes at most limit due notifications and gives each one a lease. A
	// notification is due if it is pending and its time has come, or it is sending
	// and its lease has ended. Each claim adds 1 to the attempts. Two callers at
	// the same time never claim the same notification.
	Claim(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]domain.ClaimedNotification, error)
	// WriteSent sets the result sent, if the claim still holds the notification.
	WriteSent(ctx context.Context, c domain.ClaimedNotification, now time.Time) (bool, error)
	// WriteRetry sets the notification to pending with the next attempt time, if
	// the claim still holds it.
	WriteRetry(ctx context.Context, c domain.ClaimedNotification, next time.Time, errorKind string, now time.Time) (bool, error)
	// WriteFailed sets the result failed, if the claim still holds the notification.
	WriteFailed(ctx context.Context, c domain.ClaimedNotification, code domain.FailureCode, errorKind string, now time.Time) (bool, error)
	// ReleaseLease gives the notification back, as if the claim did not happen.
	ReleaseLease(ctx context.Context, c domain.ClaimedNotification, now time.Time) (bool, error)
	// FailPending sets each pending notification of a channel to failed with the
	// code, and returns them.
	FailPending(ctx context.Context, channelID string, code domain.FailureCode, now time.Time) ([]FailedRow, error)
	// CountDue returns the number of notifications that are due at the time.
	CountDue(ctx context.Context, now time.Time) (int64, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
