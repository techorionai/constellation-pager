// Package alertstore is the port of the alert store.
package alertstore

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the alert does not exist.
	ErrNotFound = errors.New("alert not found")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last item of a page. For alerts At is
// firstTriggeredAt. For activities At is the time of the activity.
type Cursor struct {
	At time.Time
	ID string
}

// Filter limits a list of alerts. An empty value means no limit.
type Filter struct {
	Statuses   []domain.Status
	Severities []domain.Severity
	OriginKind domain.OriginKind
	SourceID   string
	App        string
	// From is inclusive and To is exclusive. Both apply to firstTriggeredAt.
	From *time.Time
	To   *time.Time
}

// TriggerResult is the result of a trigger. Created is true for a new alert.
type TriggerResult struct {
	Alert   domain.Alert
	Created bool
}

// OpenCount is the number of open alerts with one status and one severity.
type OpenCount struct {
	Status   domain.Status
	Severity domain.Severity
	Count    int64
}

// Store keeps the alerts and their activities. A method that changes data joins
// the transaction in the context.
type Store interface {
	// Trigger adds the alert. If an open alert has the same origin key and
	// dedup key, it adds 1 to the occurrence count of that alert and sets the
	// last trigger time. Both cases are one statement, so two callers at the same
	// time never make two open alerts for one key.
	Trigger(ctx context.Context, a domain.Alert) (TriggerResult, error)
	// ResolveOpen resolves the open alert of the key. It returns false if the key
	// has no open alert.
	ResolveOpen(ctx context.Context, originKey, dedupKey string, now time.Time, by domain.Resolver) (domain.Alert, bool, error)
	// GetForUpdate returns the alert and locks its row until the transaction
	// ends. It returns ErrNotFound if the alert does not exist.
	GetForUpdate(ctx context.Context, id string) (domain.Alert, error)
	// Update writes the status fields of the alert.
	Update(ctx context.Context, a domain.Alert) error
	// AddActivity adds an activity.
	AddActivity(ctx context.Context, a domain.Activity) error
	// Get returns an alert, or ErrNotFound.
	Get(ctx context.Context, id string) (domain.Alert, error)
	// List returns at most limit alerts, newest first, after the cursor.
	List(ctx context.Context, f Filter, after *Cursor, limit int) ([]domain.Alert, error)
	// ListActivities returns at most limit activities of an alert, oldest first,
	// after the cursor.
	ListActivities(ctx context.Context, alertID string, after *Cursor, limit int) ([]domain.Activity, error)
	// CountOpen returns the number of open alerts for each status and severity.
	CountOpen(ctx context.Context) ([]OpenCount, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
