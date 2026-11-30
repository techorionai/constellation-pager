// Package eventstore is the port of the store of the consumed events.
package eventstore

import (
	"context"
	"errors"
	"time"
)

// ErrUnavailable means that the store did not answer.
var ErrUnavailable = errors.New("the store is not available")

// Store keeps the data that makes the event consumer safe for a repeat and for
// a change of order. A method joins the transaction in the context.
type Store interface {
	// MarkProcessed saves the source and the ID of an event. It returns false if
	// the event was processed before.
	MarkProcessed(ctx context.Context, eventSource, eventID string, now time.Time) (bool, error)
	// AdvanceEndpoint saves the time of the last event of an endpoint. It returns
	// false if the saved time is the same or later, so the event is older than
	// an event that came first.
	AdvanceEndpoint(ctx context.Context, endpointID, eventType string, eventTime, now time.Time) (bool, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
