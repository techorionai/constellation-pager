package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/outbox"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
	"github.com/techorionai/constellation-pager/internal/ports/channelsecrets"
	"github.com/techorionai/constellation-pager/internal/ports/channelstore"
	"github.com/techorionai/constellation-pager/internal/ports/notificationstore"
)

// Event types of the notifications (plan 003 D8).
const (
	EventNotificationFailed          = "pager.notification.failed"
	EventNotificationChannelDisabled = "pager.notification_channel.disabled"
)

// Actions of the audit entries of the channel routes and of the automatic
// disable.
const (
	ActionChannelCreate       = "pager:notification_channel:create"
	ActionChannelUpdate       = "pager:notification_channel:update"
	ActionChannelDelete       = "pager:notification_channel:delete"
	ActionChannelTest         = "pager:notification_channel:test"
	ActionChannelRotateSecret = "pager:notification_channel:rotate_secret" //nolint:gosec // An audit action, not a credential.
	ActionChannelDisable      = "pager:notification_channel:disable"
)

// TargetChannel is the target type of the audit entries of a channel.
const TargetChannel = "notification_channel"

// Codes of the Problem of a channel.
const (
	CodeChannelNotFound = "notification_channel_not_found"
	CodeChannelNameUsed = "notification_channel_name_taken"
	CodeChannelDisabled = "notification_channel_disabled"
	CodeNoSigningSecret = "no_signing_secret" //nolint:gosec // An error code, not a credential.
)

// Results of a notification. The metric uses them as attribute values.
const (
	ResultSent     = "sent"
	ResultRetry    = "retry"
	ResultFailed   = "failed"
	ResultReleased = "released"
)

// NotifyMetrics are the instruments of the notification worker.
type NotifyMetrics struct {
	count    metric.Int64Counter
	duration metric.Float64Histogram
}

// NewNotifyMetrics makes the instruments.
func NewNotifyMetrics() (*NotifyMetrics, error) {
	m := otel.Meter("pager")
	count, err := m.Int64Counter("constellation.pager.notifications",
		metric.WithUnit("{notification}"),
		metric.WithDescription("Results of the sends of notifications, by channel kind, format, and result."))
	if err != nil {
		return nil, fmt.Errorf("make the notification counter: %w", err)
	}
	dur, err := m.Float64Histogram("constellation.pager.notification.duration",
		metric.WithUnit("s"), metric.WithDescription("Duration of one send of a notification."))
	if err != nil {
		return nil, fmt.Errorf("make the notification duration histogram: %w", err)
	}
	return &NotifyMetrics{count: count, duration: dur}, nil
}

func channelAttrs(kind domain.ChannelKind, format domain.WebhookFormat, result string) metric.MeasurementOption {
	f := string(format)
	if f == "" {
		f = "none"
	}
	return metric.WithAttributes(attribute.String("kind", string(kind)), attribute.String("format", f), attribute.String("result", result))
}

func (m *NotifyMetrics) record(ctx context.Context, kind domain.ChannelKind, format domain.WebhookFormat, result string) {
	if m == nil {
		return
	}
	m.count.Add(context.WithoutCancel(ctx), 1, channelAttrs(kind, format, result))
}

func (m *NotifyMetrics) observe(ctx context.Context, kind domain.ChannelKind, format domain.WebhookFormat, result string, d time.Duration) {
	if m == nil {
		return
	}
	m.duration.Record(context.WithoutCancel(ctx), d.Seconds(), channelAttrs(kind, format, result))
}

// NotifyDeps are the dependencies of the channel commands and of the notification
// worker.
type NotifyDeps struct {
	Base
	Alerts        alertstore.Store
	Channels      channelstore.Store
	Notifications notificationstore.Store
	Secrets       channelsecrets.Store
	// Events writes the events in the transaction of the change.
	Events outbox.Writer
	// NotifyEvents tells the event relay that a new event exists. It runs after
	// the commit. It can be nil.
	NotifyEvents func()
	Metrics      *NotifyMetrics
}

func (d *NotifyDeps) check() error {
	if d.Alerts == nil || d.Channels == nil || d.Notifications == nil || d.Secrets == nil || d.Events == nil {
		return errors.New("make the notification command: the stores and the event writer are required")
	}
	if d.NotifyEvents == nil {
		d.NotifyEvents = func() {}
	}
	return d.Base.check()
}

func (d NotifyDeps) failure(ctx context.Context, err error) error {
	unavailable := errors.Is(err, channelstore.ErrUnavailable) || errors.Is(err, notificationstore.ErrUnavailable) ||
		errors.Is(err, alertstore.ErrUnavailable) || d.Channels.Unavailable(err)
	return d.Base.failure(ctx, "notification channel", err, unavailable)
}

func (d NotifyDeps) actorOf(ctx context.Context) outbox.Actor {
	return AlertDeps{Base: d.Base}.actorOf(ctx)
}

// writeEvent writes one event in the transaction of the context, and tells the
// relay after the commit.
func (d NotifyDeps) writeEvent(ctx context.Context, typ, subject string, data map[string]any) error {
	err := d.Events.Write(ctx, outbox.Event{Type: typ, Subject: subject, Data: data, Actor: d.actorOf(ctx)})
	if err != nil {
		return &writeError{what: "event", err: err}
	}
	d.Tx.AfterCommit(ctx, func(context.Context) { d.NotifyEvents() })
	return nil
}

// recordSent writes the activity of a sent notification in the transaction of the
// context. A test notification has no alert, so it has no activity.
func (d NotifyDeps) recordSent(ctx context.Context, n domain.Notification, occurrences int, now time.Time) error {
	return d.recordActivity(ctx, domain.ActivityNotificationSent, n.ID, n.AlertID, n.ChannelID, occurrences, now)
}

func (d NotifyDeps) recordActivity(ctx context.Context, kind domain.ActivityKind, notificationID, alertID, channelID string, occurrences int, now time.Time) error {
	if alertID == "" {
		return nil
	}
	id, err := d.NewID()
	if err != nil {
		return fmt.Errorf("make the activity ID: %w", err)
	}
	return d.Alerts.AddActivity(ctx, domain.Activity{
		ID: id, AlertID: alertID, Kind: kind, At: now, OccurrenceCount: occurrences,
		NotificationID: notificationID, ChannelID: channelID,
	})
}

// recordFailed writes the activity and the event of a notification that failed
// for good, in the transaction of the context. occurrences is the occurrence
// count of the alert. If it is 0, the function reads the alert.
func (d NotifyDeps) recordFailed(ctx context.Context, notificationID, alertID, channelID string, occurrences int, code domain.FailureCode, now time.Time) error {
	if alertID != "" && occurrences == 0 {
		a, err := d.Alerts.Get(ctx, alertID)
		switch {
		case errors.Is(err, alertstore.ErrNotFound):
			alertID = ""
		case err != nil:
			return err
		default:
			occurrences = a.OccurrenceCount
		}
	}
	if err := d.recordActivity(ctx, domain.ActivityNotificationFailed, notificationID, alertID, channelID, occurrences, now); err != nil {
		return err
	}
	data := map[string]any{"notificationId": notificationID, "channelId": channelID, "failureCode": string(code)}
	if alertID != "" {
		data["alertId"] = alertID
	}
	return d.writeEvent(ctx, EventNotificationFailed, "notifications/"+notificationID, data)
}

// enqueue adds one pending notification for each enabled channel that matches the
// alert and the trigger, in the transaction of the context (plan 003 D3).
func (d AlertDeps) enqueue(ctx context.Context, a domain.Alert, trig domain.Trigger, now time.Time) error {
	if d.Channels == nil || d.Notifications == nil {
		return nil
	}
	channels, err := d.Channels.ListEnabled(ctx)
	if err != nil {
		return err
	}
	var rows []domain.Notification
	for _, c := range channels {
		if !c.Matches(a.Severity, trig) {
			continue
		}
		id, err := d.NewID()
		if err != nil {
			return fmt.Errorf("make the notification ID: %w", err)
		}
		rows = append(rows, domain.Notification{
			ID: id, AlertID: a.ID, ChannelID: c.ID, Trigger: trig, Status: domain.NotificationPending,
			NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		})
	}
	if len(rows) == 0 {
		return nil
	}
	return d.Notifications.Insert(ctx, rows)
}
