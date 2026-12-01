package commands

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/transaction"
	"github.com/techorionai/constellation-platform-go/webhook"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/channelsecrets"
	"github.com/techorionai/constellation-pager/internal/ports/notifier"
)

// Values of the retry policy (plan 003 D5).
const (
	// RetryInitial and RetryMax are the bounds of the backoff.
	RetryInitial = 5 * time.Second
	RetryMax     = 5 * time.Minute
	// DefaultMaxAge is the default age after which a notification stops its
	// retries.
	DefaultMaxAge = 2 * time.Hour
	// LeaseMargin is added to the longest time limit of a send to make the lease.
	LeaseMargin = 30 * time.Second

	finishTimeout  = 15 * time.Second
	secretsTimeout = 10 * time.Second
	// SpanSend is the name of the span of one send.
	SpanSend = "notification.send"
)

// NotifyWorkerDeps are the dependencies of the notification worker.
type NotifyWorkerDeps struct {
	NotifyDeps
	// Email and Webhook send the notifications of their channel kind.
	Email   notifier.Sender
	Webhook notifier.Sender
	// MaxAge is the age after which a notification stops its retries.
	MaxAge time.Duration
	// Lease is the time of the lease of a claim.
	Lease time.Duration
	// Backoff is the retry schedule. A zero field gives RetryInitial or RetryMax.
	Backoff webhook.Backoff
	// Rand is the random source of the backoff. A nil value means math/rand.
	Rand   func() float64
	Tracer trace.Tracer
}

// NotifyWorker claims due notifications and sends them.
type NotifyWorker struct{ d NotifyWorkerDeps }

// NewNotifyWorker makes the worker. d.Audit must be the audit writer of the actor
// system (plan 003 D8).
func NewNotifyWorker(d NotifyWorkerDeps) (*NotifyWorker, error) {
	if d.Email == nil || d.Webhook == nil {
		return nil, errors.New("make the notification worker: the email sender and the webhook sender are required")
	}
	if d.MaxAge <= 0 || d.Lease <= 0 {
		return nil, errors.New("make the notification worker: the maximum age and the lease are required")
	}
	if err := d.check(); err != nil {
		return nil, err
	}
	if d.Backoff.Initial <= 0 {
		d.Backoff.Initial = RetryInitial
	}
	if d.Backoff.Max <= 0 {
		d.Backoff.Max = RetryMax
	}
	if d.Rand == nil {
		d.Rand = rand.Float64
	}
	if d.Tracer == nil {
		d.Tracer = otel.Tracer("pager")
	}
	return &NotifyWorker{d: d}, nil
}

// Claim takes at most limit due notifications with a lease.
func (w *NotifyWorker) Claim(ctx context.Context, limit int) ([]domain.ClaimedNotification, error) {
	var out []domain.ClaimedNotification
	err := w.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		var err error
		out, err = w.d.Notifications.Claim(ctx, timestamp(w.d.Now), limit, w.d.Lease)
		return err
	}, transaction.Name("claim_notifications"))
	if err != nil {
		return nil, fmt.Errorf("claim notifications: %w", err)
	}
	return out, nil
}

func (w *NotifyWorker) backoff(attempt int) time.Duration {
	return w.d.Backoff.Next(attempt, w.d.Rand)
}

// Process sends one claimed notification and writes the result. A stop of ctx
// during the send gives the notification back with no attempt counted.
func (w *NotifyWorker) Process(ctx context.Context, c domain.ClaimedNotification) {
	n := c.Notification
	ctx, span := w.d.Tracer.Start(ctx, SpanSend, trace.WithAttributes(
		attribute.String("constellation.pager.notification_id", n.ID),
		attribute.String("constellation.pager.channel_id", n.ChannelID)))
	defer span.End()

	started := w.d.Now().UTC()
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	if c.Channel == nil {
		w.fail(fctx, c, domain.FailChannelDeleted, "", domain.ChannelKind("unknown"), "")
		return
	}
	ch := *c.Channel
	if started.Sub(n.CreatedAt) > w.d.MaxAge {
		w.fail(fctx, c, domain.FailAttemptsExhausted, n.LastErrorKind, ch.Kind, ch.Format)
		return
	}
	if n.Trigger != domain.TriggerTest && c.Alert == nil {
		w.fail(fctx, c, domain.FailPermanentRejection, domain.KindMessageUnavailable, ch.Kind, ch.Format)
		return
	}

	req := notifier.Request{
		Channel: ch,
		Message: domain.Message{NotificationID: n.ID, Trigger: n.Trigger, Alert: c.Alert, ChannelName: ch.Name, SentAt: started},
	}
	var res domain.SendResult
	sctx, scancel := context.WithTimeout(ctx, secretsTimeout)
	err := w.load(sctx, &req, started)
	scancel()
	switch {
	case err != nil && ctx.Err() == nil:
		// The secret cannot be read. The log has no secret and no error text.
		w.d.Log.ErrorContext(ctx, "a secret of a notification channel cannot be read",
			"channel_id", ch.ID, "notification_id", n.ID, "error_type", fmt.Sprintf("%T", err))
		res = domain.SendResult{Outcome: domain.OutcomeRetry, ErrorKind: domain.KindSecretUnreadable}
	case err != nil:
		res = domain.SendResult{Outcome: domain.OutcomeCanceled}
	case ch.Kind == domain.ChannelEmail:
		res = w.d.Email.Send(ctx, req)
	default:
		res = w.d.Webhook.Send(ctx, req)
	}
	elapsed := w.d.Now().Sub(started)
	span.SetAttributes(attribute.String("constellation.pager.outcome", string(res.Outcome)),
		attribute.String("constellation.pager.error_kind", res.ErrorKind))

	switch res.Outcome {
	case domain.OutcomeCanceled:
		w.release(fctx, c)
		w.d.Metrics.record(ctx, ch.Kind, ch.Format, ResultReleased)
		return
	case domain.OutcomeSent:
		if err := w.sent(fctx, c); err != nil {
			w.logStoreError(fctx, span, c, err)
			return
		}
		w.d.Metrics.record(ctx, ch.Kind, ch.Format, ResultSent)
	case domain.OutcomeRetry:
		w.retry(fctx, span, c, res, ch)
	case domain.OutcomePermanent:
		w.fail(fctx, c, domain.FailPermanentRejection, res.ErrorKind, ch.Kind, ch.Format)
	case domain.OutcomeGone:
		w.gone(fctx, span, c, res, ch)
	}
	w.d.Metrics.observe(ctx, ch.Kind, ch.Format, string(res.Outcome), elapsed)
}

// load reads the URL and the signing secrets of a webhook channel.
func (w *NotifyWorker) load(ctx context.Context, req *notifier.Request, now time.Time) error {
	ch := req.Channel
	if ch.Kind != domain.ChannelWebhook {
		return nil
	}
	u, err := w.d.Secrets.Get(ctx, ch.ID, channelsecrets.SlotURL)
	if err != nil {
		return err
	}
	req.URL = u
	if ch.Format != domain.FormatGeneric {
		return nil
	}
	cur, err := w.d.Secrets.Get(ctx, ch.ID, channelsecrets.SlotSigningCurrent)
	if err != nil {
		return err
	}
	req.Secrets = []string{cur}
	if exp := ch.PreviousSecretExpiresAt; exp != nil && !exp.After(now) {
		w.dropPreviousSecret(ctx, ch.ID, now)
	}
	if exp := ch.PreviousSecretExpiresAt; exp != nil && exp.After(now) {
		prev, err := w.d.Secrets.Get(ctx, ch.ID, channelsecrets.SlotSigningPrevious)
		switch {
		case err == nil:
			req.Secrets = append(req.Secrets, prev)
		case errors.Is(err, channelsecrets.ErrNotFound) || errors.Is(err, channelsecrets.ErrUnreadable):
			// The grace secret is gone. The current secret signs alone.
		default:
			return err
		}
	}
	return nil
}

// dropPreviousSecret deletes the previous signing secret after the grace period
// and clears the expiry time. A failure only gives a log entry, because the next
// send tries again.
func (w *NotifyWorker) dropPreviousSecret(ctx context.Context, channelID string, now time.Time) {
	err := w.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		c, err := w.d.Channels.GetForUpdate(ctx, channelID)
		if err != nil {
			return err
		}
		if c.PreviousSecretExpiresAt == nil || c.PreviousSecretExpiresAt.After(now) {
			return nil
		}
		if err := w.d.Secrets.Delete(ctx, c.ID, channelsecrets.SlotSigningPrevious); err != nil {
			return err
		}
		c.PreviousSecretExpiresAt = nil
		return w.d.Channels.Update(ctx, c)
	}, transaction.Name("drop_previous_channel_secret"))
	if err != nil && ctx.Err() == nil {
		w.d.Log.ErrorContext(ctx, "the previous secret of a notification channel is not deleted",
			"channel_id", channelID, "error_type", fmt.Sprintf("%T", err))
	}
}

func (w *NotifyWorker) logStoreError(ctx context.Context, span trace.Span, c domain.ClaimedNotification, err error) {
	span.SetStatus(codes.Error, "the result is not stored")
	w.d.Log.ErrorContext(ctx, "the result of a notification is not stored",
		"channel_id", c.Notification.ChannelID, "notification_id", c.Notification.ID, "error_type", fmt.Sprintf("%T", err))
}

func (w *NotifyWorker) release(ctx context.Context, c domain.ClaimedNotification) {
	if _, err := w.d.Notifications.ReleaseLease(ctx, c, w.d.Now()); err != nil {
		w.d.Log.ErrorContext(ctx, "the lease of a notification is not released",
			"channel_id", c.Notification.ChannelID, "notification_id", c.Notification.ID, "error_type", fmt.Sprintf("%T", err))
	}
}

func occurrencesOf(c domain.ClaimedNotification) int {
	if c.Alert == nil {
		return 0
	}
	return c.Alert.OccurrenceCount
}

// sent writes the result sent and the activity in one transaction.
func (w *NotifyWorker) sent(ctx context.Context, c domain.ClaimedNotification) error {
	now := timestamp(w.d.Now)
	return w.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		applied, err := w.d.Notifications.WriteSent(ctx, c, now)
		if err != nil || !applied {
			return err
		}
		return w.d.recordSent(ctx, c.Notification, occurrencesOf(c), now)
	}, transaction.Name("write_sent_notification"))
}

// retry sets the next attempt. A retry that would end after the maximum age is a
// failure with the code attempts_exhausted.
func (w *NotifyWorker) retry(ctx context.Context, span trace.Span, c domain.ClaimedNotification, res domain.SendResult, ch domain.Channel) {
	n := c.Notification
	now := timestamp(w.d.Now)
	wait := w.backoff(n.Attempts)
	if res.RetryAfter > 0 {
		wait = min(res.RetryAfter, w.d.Backoff.Max)
	}
	next := now.Add(wait)
	if next.Sub(n.CreatedAt) > w.d.MaxAge {
		w.fail(ctx, c, domain.FailAttemptsExhausted, res.ErrorKind, ch.Kind, ch.Format)
		return
	}
	if _, err := w.d.Notifications.WriteRetry(ctx, c, next, res.ErrorKind, now); err != nil {
		w.logStoreError(ctx, span, c, err)
		return
	}
	w.d.Metrics.record(ctx, ch.Kind, ch.Format, ResultRetry)
	w.d.Log.InfoContext(ctx, "a notification send failed and will be tried again",
		"channel_id", n.ChannelID, "notification_id", n.ID, "attempts", n.Attempts, "kind", res.ErrorKind)
}

// fail writes the result failed, with the activity and the event, in one
// transaction.
func (w *NotifyWorker) fail(ctx context.Context, c domain.ClaimedNotification, code domain.FailureCode, kind string, ck domain.ChannelKind, cf domain.WebhookFormat) {
	n := c.Notification
	now := timestamp(w.d.Now)
	var applied bool
	err := w.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		var err error
		applied, err = w.d.Notifications.WriteFailed(ctx, c, code, kind, now)
		if err != nil || !applied {
			return err
		}
		return w.d.recordFailed(ctx, n.ID, n.AlertID, n.ChannelID, occurrencesOf(c), code, now)
	}, transaction.Name("write_failed_notification"))
	if err != nil {
		w.d.Log.ErrorContext(ctx, "the failure of a notification is not stored",
			"channel_id", n.ChannelID, "notification_id", n.ID, "error_type", fmt.Sprintf("%T", err))
		return
	}
	if applied {
		w.d.Metrics.record(ctx, ck, cf, ResultFailed)
		w.d.Log.WarnContext(ctx, "a notification failed", "channel_id", n.ChannelID, "notification_id", n.ID,
			"failure_code", string(code), "kind", kind)
	}
}

// gone handles a receiver that answered 410. The channel is disabled with the
// reason gone, the other pending notifications of the channel fail, and the
// service writes the event and the audit entry of the system actor.
func (w *NotifyWorker) gone(ctx context.Context, span trace.Span, c domain.ClaimedNotification, res domain.SendResult, ch domain.Channel) {
	n := c.Notification
	now := timestamp(w.d.Now)
	var applied bool
	var others int
	err := w.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		var err error
		applied, err = w.d.Notifications.WriteFailed(ctx, c, domain.FailChannelGone, res.ErrorKind, now)
		if err != nil || !applied {
			return err
		}
		if err := w.d.recordFailed(ctx, n.ID, n.AlertID, n.ChannelID, occurrencesOf(c), domain.FailChannelGone, now); err != nil {
			return err
		}
		changed, err := w.d.Channels.Disable(ctx, ch.ID, domain.DisabledReasonGone, now)
		if err != nil {
			return err
		}
		rows, err := w.d.Notifications.FailPending(ctx, ch.ID, domain.FailChannelGone, now)
		if err != nil {
			return err
		}
		others = len(rows)
		for _, r := range rows {
			if err := w.d.recordFailed(ctx, r.NotificationID, r.AlertID, r.ChannelID, 0, domain.FailChannelGone, now); err != nil {
				return err
			}
		}
		if !changed {
			return nil
		}
		if err := w.d.writeEvent(ctx, EventNotificationChannelDisabled, "notification-channels/"+ch.ID,
			map[string]any{"channelId": ch.ID, "reason": string(domain.DisabledReasonGone)}); err != nil {
			return err
		}
		return w.d.writeAudit(ctx, audit.Entry{
			Action: ActionChannelDisable, Summary: "Notification channel disabled by the service", Time: now,
			Target:  &audit.Target{Type: TargetChannel, ID: ch.ID},
			Details: map[string]any{"channelId": ch.ID, "name": ch.Name, "kind": string(ch.Kind), "reason": string(domain.DisabledReasonGone)},
		})
	}, transaction.Name("write_gone_notification"))
	if err != nil {
		w.logStoreError(ctx, span, c, err)
		return
	}
	if applied {
		for range 1 + others {
			w.d.Metrics.record(ctx, ch.Kind, ch.Format, ResultFailed)
		}
		w.d.Log.WarnContext(ctx, "a notification channel is disabled because the receiver is gone", "channel_id", ch.ID, "failed_notifications", 1+others)
	}
}
