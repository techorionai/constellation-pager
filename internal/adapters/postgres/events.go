package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-pager/internal/ports/eventstore"
)

// Events is the PostgreSQL store of the consumed events.
type Events struct {
	pool *pgxpool.Pool
}

var _ eventstore.Store = (*Events)(nil)

// NewEvents makes the store.
func NewEvents(pool *pgxpool.Pool) *Events { return &Events{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (s *Events) Unavailable(err error) bool { return unavailable(err) }

// MarkProcessed saves the source and the ID of an event.
func (s *Events) MarkProcessed(ctx context.Context, eventSource, eventID string, now time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		INSERT INTO processed_events (event_source, event_id, processed_at) VALUES ($1, $2, $3)
		ON CONFLICT (event_source, event_id) DO NOTHING`, eventSource, eventID, micro(now))
	if err != nil {
		return false, wrap("mark the event as processed", eventstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// AdvanceEndpoint saves the time of the last event of an endpoint. The row
// changes only when the event time is not earlier than the saved time. For an
// equal time, the event that the consumer handles last wins, because the stream
// keeps the order of the events.
func (s *Events) AdvanceEndpoint(ctx context.Context, endpointID, eventType string, eventTime, now time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		INSERT INTO webhook_endpoint_states (endpoint_id, last_event_type, last_event_time, updated_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (endpoint_id) DO UPDATE SET last_event_type = EXCLUDED.last_event_type,
			last_event_time = EXCLUDED.last_event_time, updated_at = EXCLUDED.updated_at
		WHERE EXCLUDED.last_event_time >= webhook_endpoint_states.last_event_time`,
		endpointID, eventType, micro(eventTime), micro(now))
	if err != nil {
		return false, wrap("save the endpoint state", eventstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}
