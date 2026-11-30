package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/eventstore"
)

// Outcomes of the handling of one event. The metric uses them as attribute
// values.
const (
	EventOutcomeCreated   = "created"
	EventOutcomeGrouped   = "grouped"
	EventOutcomeResolved  = "resolved"
	EventOutcomeIgnored   = "ignored"
	EventOutcomeDuplicate = "duplicate"
	EventOutcomeStale     = "stale"
	EventOutcomeSkipped   = "skipped"
	EventOutcomeInvalid   = "invalid"
)

// ConsumeEvent is the command of one event of the events service.
type ConsumeEvent struct {
	// Source and ID are the CloudEvent source and ID. They find a duplicate.
	Source string
	ID     string
	Type   string
	// Time is the CloudEvent time. A zero time means the receive time.
	Time time.Time
	// EndpointID and Reason are the fields of the event data.
	EndpointID string
	Reason     string
}

// EventDeps are the dependencies of the event command.
type EventDeps struct {
	AlertDeps
	Events eventstore.Store
}

// EventHandler runs ConsumeEvent. Its audit writer has the actor system.
type EventHandler struct {
	d       AlertDeps
	events  eventstore.Store
	counter metric.Int64Counter
}

// NewEvent makes the handler. d.Audit must be the audit writer of the actor
// system (plan 002 D10).
func NewEvent(d EventDeps) (*EventHandler, error) {
	if d.Events == nil {
		return nil, errors.New("make the event command: the event store is required")
	}
	if err := d.check(); err != nil {
		return nil, err
	}
	counter, err := otel.Meter("pager").Int64Counter("constellation.pager.events.consumed",
		metric.WithUnit("{event}"),
		metric.WithDescription("Events of the events service that the pager handled, by type and outcome."))
	if err != nil {
		return nil, fmt.Errorf("make the consumed events counter: %w", err)
	}
	return &EventHandler{d: d.AlertDeps, events: d.Events, counter: counter}, nil
}

func (h *EventHandler) count(ctx context.Context, eventType, outcome string) {
	t := "other"
	if domain.ConsumedEvent(eventType) {
		t = eventType
	}
	h.counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("type", t), attribute.String("outcome", outcome)))
}

// Execute handles one event in one transaction (plan 002 D8, D9, D16). An event
// that was processed before changes nothing. An event that is older than the
// last event of its endpoint changes no alert. An event with a type that the
// pager does not use changes nothing and is not stored.
func (h *EventHandler) Execute(ctx context.Context, cmd ConsumeEvent) (string, error) {
	if !domain.ConsumedEvent(cmd.Type) {
		h.count(ctx, cmd.Type, EventOutcomeSkipped)
		return EventOutcomeSkipped, nil
	}
	if !domain.ValidEndpointID(cmd.EndpointID) {
		h.d.Log.WarnContext(ctx, "the pager dropped an event with an endpoint ID that is not valid", "type", cmd.Type)
		h.count(ctx, cmd.Type, EventOutcomeInvalid)
		return EventOutcomeInvalid, nil
	}
	mapped := domain.MapEvent(cmd.Type, cmd.EndpointID, cmd.Reason)
	if cmd.Time.IsZero() {
		// An event with no time or a bad time has no place in the order of the
		// endpoint, so it must not move the state of the endpoint.
		h.d.Log.WarnContext(ctx, "the pager dropped an event with no valid time", "type", cmd.Type)
		h.count(ctx, cmd.Type, EventOutcomeInvalid)
		return EventOutcomeInvalid, nil
	}
	now := timestamp(h.d.Now)
	at := cmd.Time
	origin := domain.Origin{Kind: domain.OriginPlatformEvent, App: "events"}
	extra := map[string]any{"eventSource": cmd.Source, "eventId": cmd.ID}
	outcome := EventOutcomeIgnored
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		outcome = EventOutcomeIgnored
		fresh, err := h.events.MarkProcessed(ctx, cmd.Source, cmd.ID, now)
		if err != nil {
			return err
		}
		if !fresh {
			outcome = EventOutcomeDuplicate
			return nil
		}
		advanced, err := h.events.AdvanceEndpoint(ctx, cmd.EndpointID, cmd.Type, at, now)
		if err != nil {
			return err
		}
		if !advanced {
			outcome = EventOutcomeStale
			return nil
		}
		switch mapped.Action {
		case domain.EventTrigger:
			r, err := h.d.triggerIn(ctx, origin, mapped.Intake, now, extra)
			if err != nil {
				return err
			}
			outcome = r.Outcome
		case domain.EventResolve:
			r, err := h.d.resolveIn(ctx, origin, mapped.Intake.DedupKey, now, extra)
			if err != nil {
				return err
			}
			outcome = r.Outcome
		}
		return nil
	}, transaction.Name("consume_event"))
	if err != nil {
		return "", h.d.failure(ctx, err)
	}
	h.count(ctx, cmd.Type, outcome)
	return outcome, nil
}
