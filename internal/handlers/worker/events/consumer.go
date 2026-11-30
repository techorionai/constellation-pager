// Package events is the consumer of the event stream of the events service. It is
// a primary adapter. It reads a CloudEvent and calls the application layer.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/techorionai/constellation-platform-go/executor"
	"github.com/techorionai/constellation-platform-go/streams"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/domain"
)

// cloudEvent is the part of the CloudEvent that the pager reads.
type cloudEvent struct {
	ID     string          `json:"id"`
	Source string          `json:"source"`
	Type   string          `json:"type"`
	Time   string          `json:"time"`
	Data   json.RawMessage `json:"data"`
}

// endpointData is the data of the 3 event types that the pager uses.
type endpointData struct {
	EndpointID string `json:"endpointId"`
	Reason     string `json:"reason"`
}

// Handler returns the handler of the stream consumer. It acknowledges an event
// that is not valid, after a log record with the stream ID and no event data. An
// error of the command leaves the message pending, so a later claim delivers it
// again (the consumer uses NeverDrop).
func Handler(cmd executor.ExecutorWithReturn[commands.ConsumeEvent, string], log *slog.Logger) streams.Handler {
	if log == nil {
		log = slog.Default()
	}
	return func(ctx context.Context, m streams.Message) error {
		var ev cloudEvent
		if err := json.Unmarshal(m.Event, &ev); err != nil || ev.ID == "" || ev.Source == "" || ev.Type == "" {
			log.ErrorContext(ctx, "the pager dropped an event that is not valid", "stream_id", m.ID)
			return nil
		}
		in := commands.ConsumeEvent{Source: ev.Source, ID: ev.ID, Type: ev.Type}
		if t, err := time.Parse(time.RFC3339Nano, ev.Time); err == nil {
			in.Time = t.UTC()
		}
		if domain.ConsumedEvent(ev.Type) && len(ev.Data) > 0 {
			var d endpointData
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				log.ErrorContext(ctx, "the pager dropped an event with data that is not valid", "stream_id", m.ID, "type", ev.Type)
				return nil
			}
			in.EndpointID, in.Reason = d.EndpointID, d.Reason
		}
		if _, err := cmd.Execute(ctx, in); err != nil {
			return fmt.Errorf("handle the event: %w", err)
		}
		return nil
	}
}
