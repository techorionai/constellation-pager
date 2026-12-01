package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/outbox"
	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
	"github.com/techorionai/constellation-pager/internal/ports/channelstore"
	"github.com/techorionai/constellation-pager/internal/ports/notificationstore"
	"github.com/techorionai/constellation-pager/internal/ports/ratelimit"
)

// Event types of the pager (contracts#37 D10).
const (
	EventTriggered    = "pager.alert.triggered"
	EventAcknowledged = "pager.alert.acknowledged"
	EventResolved     = "pager.alert.resolved"
)

// Outcomes of an intake request. The metric uses them as attribute values.
const (
	OutcomeCreated     = "created"
	OutcomeGrouped     = "grouped"
	OutcomeResolved    = "resolved"
	OutcomeIgnored     = "ignored"
	OutcomeRateLimited = "rate_limited"
	OutcomeInvalid     = "invalid"
)

// intakeWindow is the window of the rate limit of the intake.
const intakeWindow = time.Minute

// AlertDeps are the dependencies of the alert commands.
type AlertDeps struct {
	Base
	Store alertstore.Store
	// Events writes the events in the transaction of the change.
	Events outbox.Writer
	// NotifyEvents tells the event relay that a new event exists. It runs after
	// the commit. It can be nil.
	NotifyEvents func()
	// Channels and Notifications add the notifications of a change (plan 003 D3).
	// The service sets both. If one is nil, the commands add no notification.
	Channels      channelstore.Store
	Notifications notificationstore.Store
}

func (d *AlertDeps) check() error {
	if d.Store == nil || d.Events == nil {
		return errors.New("make the alert command: the store and the event writer are required")
	}
	if d.NotifyEvents == nil {
		d.NotifyEvents = func() {}
	}
	return d.Base.check()
}

func (d AlertDeps) failure(ctx context.Context, err error) error {
	return d.Base.failure(ctx, "alert", err, errors.Is(err, alertstore.ErrUnavailable) || d.Store.Unavailable(err))
}

// actorOf returns the actor of an event. A change with no principal has the
// actor of the service, as the audit writer does.
func (d AlertDeps) actorOf(ctx context.Context) outbox.Actor {
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		return outbox.ActorFromPrincipal(p)
	}
	return outbox.ServiceActor(d.ClientID)
}

// writeEvent writes one event in the transaction of the context, and tells the
// relay after the commit.
func (d AlertDeps) writeEvent(ctx context.Context, typ, alertID string, data map[string]any) error {
	err := d.Events.Write(ctx, outbox.Event{Type: typ, Subject: "alerts/" + alertID, Data: data, Actor: d.actorOf(ctx)})
	if err != nil {
		return &writeError{what: "event", err: err}
	}
	d.Tx.AfterCommit(ctx, func(context.Context) { d.NotifyEvents() })
	return nil
}

// AuditEntry makes the audit entry of a change of an alert. The entry has the
// alert ID, the origin kind, the dedup key, and the severity. It has no summary,
// no details, and no label value, because they can have personal data or host
// names.
func AuditEntry(action, summary string, a domain.Alert, now time.Time) audit.Entry {
	return AuditEntryWith(action, summary, a, now, nil)
}

// AuditEntryWith is AuditEntry with more detail fields, for example the ID of the
// alert source.
func AuditEntryWith(action, summary string, a domain.Alert, now time.Time, extra map[string]any) audit.Entry {
	details := map[string]any{
		"originKind": string(a.Origin.Kind),
		"dedupKey":   a.DedupKey,
		"severity":   string(a.Severity),
	}
	for k, v := range extra {
		details[k] = v
	}
	return audit.Entry{
		Action:  action,
		Target:  &audit.Target{Type: TargetAlert, ID: a.ID},
		Summary: summary,
		Details: details,
		Time:    now,
	}
}

// newActivity makes an activity of an alert. The count is the occurrence count
// of the alert at the time of the activity.
func (d AlertDeps) newActivity(a domain.Alert, kind domain.ActivityKind, at time.Time, actor *domain.PrincipalRef) (domain.Activity, error) {
	id, err := d.NewID()
	if err != nil {
		return domain.Activity{}, fmt.Errorf("make the activity ID: %w", err)
	}
	return domain.Activity{ID: id, AlertID: a.ID, Kind: kind, At: at, Actor: actor, OccurrenceCount: a.OccurrenceCount}, nil
}

func principalRef(p auth.Principal) domain.PrincipalRef {
	return domain.PrincipalRef{ID: p.ID, Type: string(p.Type)}
}

// Intake is the command of the intake of a service.
type Intake struct {
	// Principal is the service that sends the alert. Its App claim is the app of
	// the origin.
	Principal auth.Principal
	Input     domain.Intake
}

// IntakeResult is the result of an intake request. AlertID is empty for the
// outcome ignored.
type IntakeResult struct {
	Outcome string
	AlertID string
}

// IntakeHandler runs Intake.
type IntakeHandler struct {
	d       AlertDeps
	limiter ratelimit.Limiter
	limit   int
	counter metric.Int64Counter
	// failed counts the rate limit checks that failed.
	failed metric.Int64Counter
	// fallback limits each app in memory when the limiter fails.
	fallback *RefusedLimiter
}

// NewIntake makes the handler. limit is the largest number of requests of one
// app in one minute.
func NewIntake(d AlertDeps, limiter ratelimit.Limiter, limit int) (*IntakeHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	if limiter == nil || limit < 1 {
		return nil, errors.New("make the intake command: the limiter and a limit of 1 or more are required")
	}
	counter, err := otel.Meter("pager").Int64Counter("constellation.pager.alerts.intake",
		metric.WithUnit("{request}"),
		metric.WithDescription("Intake requests of services, by origin kind and outcome."))
	if err != nil {
		return nil, fmt.Errorf("make the intake counter: %w", err)
	}
	failed, err := otel.Meter("pager").Int64Counter("constellation.pager.ratelimit.check_failed",
		metric.WithUnit("{check}"),
		metric.WithDescription("Intake rate limit checks that failed. The intake used the limit in memory."))
	if err != nil {
		return nil, fmt.Errorf("make the rate limit failure counter: %w", err)
	}
	return &IntakeHandler{
		d: d, limiter: limiter, limit: limit, counter: counter, failed: failed,
		fallback: NewRefusedLimiter(limit, d.Now),
	}, nil
}

func (h *IntakeHandler) count(ctx context.Context, outcome string) {
	h.counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("origin_kind", string(domain.OriginService)), attribute.String("outcome", outcome)))
}

// Execute does the intake request. A caller with no valid app claim gets a 422
// error with the code app_claim_required. A caller over the limit of its app gets
// a 429 error. A request with a field that is not valid gets a 422 error with
// the code validation_failed.
func (h *IntakeHandler) Execute(ctx context.Context, cmd Intake) (IntakeResult, error) {
	action := ActionAlertCreate
	switch cmd.Input.Action {
	case domain.ActionTrigger:
		action = ActionAlertTrigger
	case domain.ActionResolve:
		action = ActionAlertResolve
	}
	if !domain.ValidAppKey(cmd.Principal.App) {
		h.d.refuse(ctx, cmd.Principal, ActionAlertCreate, "", "", domain.CodeAppClaimRequired, "Alert intake refused")
		h.count(ctx, OutcomeInvalid)
		return IntakeResult{}, &apperrors.ValidationError{Code: domain.CodeAppClaimRequired}
	}
	app := cmd.Principal.App
	switch dec, err := h.limiter.Allow(ctx, "intake:"+app, h.limit, intakeWindow); {
	case err != nil:
		// A failed counter must not stop the alerts, and it must not remove the
		// limit. The handler uses a counter in memory for each app (decision D10).
		h.failed.Add(context.WithoutCancel(ctx), 1)
		h.d.Log.WarnContext(ctx, "the intake rate limit cannot be checked", "app", app, "error_type", fmt.Sprintf("%T", err))
		if !h.fallback.Allow(app) {
			h.count(ctx, OutcomeRateLimited)
			pe := apperrors.NewProblem(429, CodeRateLimited, "The app sent too many requests. Try again later.")
			pe.RetryAfter = intakeWindow
			return IntakeResult{}, pe
		}
	case !dec.Allowed:
		h.count(ctx, OutcomeRateLimited)
		pe := apperrors.NewProblem(429, CodeRateLimited, "The app sent too many requests. Try again later.")
		pe.RetryAfter = dec.RetryAfter
		return IntakeResult{}, pe
	}
	if v := cmd.Input.Validate(); v != nil {
		h.d.refuse(ctx, cmd.Principal, action, "", "", v.Code, "Alert intake refused")
		h.count(ctx, OutcomeInvalid)
		return IntakeResult{}, violation(v)
	}
	origin := domain.Origin{Kind: domain.OriginService, App: app}
	var (
		res IntakeResult
		err error
	)
	if cmd.Input.Action == domain.ActionTrigger {
		res, err = h.trigger(ctx, origin, cmd.Input)
	} else {
		res, err = h.resolve(ctx, origin, cmd.Input)
	}
	if err != nil {
		return IntakeResult{}, err
	}
	h.count(ctx, res.Outcome)
	return res, nil
}

func (h *IntakeHandler) trigger(ctx context.Context, origin domain.Origin, in domain.Intake) (IntakeResult, error) {
	now := timestamp(h.d.Now)
	var res IntakeResult
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		r, err := h.d.triggerIn(ctx, origin, in, now, nil)
		res = r
		return err
	}, transaction.Name("alert_trigger"))
	if err != nil {
		return IntakeResult{}, h.d.failure(ctx, err)
	}
	return res, nil
}

func (h *IntakeHandler) resolve(ctx context.Context, origin domain.Origin, in domain.Intake) (IntakeResult, error) {
	now := timestamp(h.d.Now)
	var res IntakeResult
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		r, err := h.d.resolveIn(ctx, origin, in.DedupKey, now, nil)
		res = r
		return err
	}, transaction.Name("alert_intake_resolve"))
	if err != nil {
		return IntakeResult{}, h.d.failure(ctx, err)
	}
	return res, nil
}

// triggerIn adds the alert or counts the trigger on the open alert of the key, in
// the transaction of the context. A new alert also gets its activity, its audit
// entry, and its event. extra gives more detail fields for the audit entry.
func (d AlertDeps) triggerIn(ctx context.Context, origin domain.Origin, in domain.Intake, now time.Time, extra map[string]any) (IntakeResult, error) {
	id, err := d.NewID()
	if err != nil {
		return IntakeResult{}, fmt.Errorf("make the alert ID: %w", err)
	}
	labels := in.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	links := in.Links
	if links == nil {
		links = []domain.Link{}
	}
	a := domain.Alert{
		ID: id, Origin: origin, DedupKey: in.DedupKey, Status: domain.StatusTriggered, Severity: in.Severity,
		Summary: in.Summary, Details: in.Details, Labels: labels, Links: links, Resource: in.Resource,
		OccurrenceCount: 1, FirstTriggeredAt: now, LastTriggeredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	r, err := d.Store.Trigger(ctx, a)
	if err != nil {
		return IntakeResult{}, err
	}
	if !r.Created {
		// A grouped trigger writes no activity, no audit entry, and no event
		// (decision D7).
		return IntakeResult{Outcome: OutcomeGrouped, AlertID: r.Alert.ID}, nil
	}
	act, err := d.newActivity(r.Alert, domain.ActivityTriggered, now, nil)
	if err != nil {
		return IntakeResult{}, err
	}
	if err := d.Store.AddActivity(ctx, act); err != nil {
		return IntakeResult{}, err
	}
	if err := d.writeAudit(ctx, AuditEntryWith(ActionAlertTrigger, "Alert triggered", r.Alert, now, extra)); err != nil {
		return IntakeResult{}, err
	}
	err = d.writeEvent(ctx, EventTriggered, r.Alert.ID, map[string]any{
		"alertId": r.Alert.ID, "originKind": string(r.Alert.Origin.Kind), "severity": string(r.Alert.Severity),
	})
	if err != nil {
		return IntakeResult{}, err
	}
	if err := d.enqueue(ctx, r.Alert, domain.TriggerTriggered, now); err != nil {
		return IntakeResult{}, err
	}
	return IntakeResult{Outcome: OutcomeCreated, AlertID: r.Alert.ID}, nil
}

// resolveIn resolves the open alert of the key by its origin, in the transaction
// of the context. It writes no change if the key has no open alert.
func (d AlertDeps) resolveIn(ctx context.Context, origin domain.Origin, dedupKey string, now time.Time, extra map[string]any) (IntakeResult, error) {
	a, ok, err := d.Store.ResolveOpen(ctx, origin.Key(), dedupKey, now, domain.Resolver{Kind: domain.ResolverOrigin})
	if err != nil || !ok {
		return IntakeResult{Outcome: OutcomeIgnored}, err
	}
	act, err := d.newActivity(a, domain.ActivityResolved, now, nil)
	if err != nil {
		return IntakeResult{}, err
	}
	if err := d.Store.AddActivity(ctx, act); err != nil {
		return IntakeResult{}, err
	}
	if err := d.writeAudit(ctx, AuditEntryWith(ActionAlertResolve, "Alert resolved", a, now, extra)); err != nil {
		return IntakeResult{}, err
	}
	err = d.writeEvent(ctx, EventResolved, a.ID, map[string]any{"alertId": a.ID, "resolvedBy": string(domain.ResolverOrigin)})
	if err != nil {
		return IntakeResult{}, err
	}
	if err := d.enqueue(ctx, a, domain.TriggerResolved, now); err != nil {
		return IntakeResult{}, err
	}
	return IntakeResult{Outcome: OutcomeResolved, AlertID: a.ID}, nil
}

// AcknowledgeAlert is the command that acknowledges an alert.
type AcknowledgeAlert struct {
	// ID is the ID of the alert, in lower case text form.
	ID        string
	Principal auth.Principal
}

// AcknowledgeHandler runs AcknowledgeAlert.
type AcknowledgeHandler struct{ d AlertDeps }

// NewAcknowledge makes the handler.
func NewAcknowledge(d AlertDeps) (*AcknowledgeHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &AcknowledgeHandler{d: d}, nil
}

// Execute acknowledges the alert. The row is locked, so two callers at the same
// time do not lose an update. An alert that is acknowledged gives the alert with
// no change. An alert that is resolved gives a 409 error. An alert that does not
// exist gives a 404 error.
func (h *AcknowledgeHandler) Execute(ctx context.Context, cmd AcknowledgeAlert) (domain.Alert, error) {
	var out domain.Alert
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		a, err := h.d.Store.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		now := timestamp(h.d.Now)
		by := principalRef(cmd.Principal)
		changed, err := a.Acknowledge(now, by)
		if err != nil {
			return err
		}
		out = a
		if !changed {
			return nil
		}
		if err := h.d.Store.Update(ctx, a); err != nil {
			return err
		}
		act, err := h.d.newActivity(a, domain.ActivityAcknowledged, now, &by)
		if err != nil {
			return err
		}
		if err := h.d.Store.AddActivity(ctx, act); err != nil {
			return err
		}
		if err := h.d.writeAudit(ctx, AuditEntry(ActionAlertAcknowledge, "Alert acknowledged", a, now)); err != nil {
			return err
		}
		if err := h.d.writeEvent(ctx, EventAcknowledged, a.ID, map[string]any{"alertId": a.ID}); err != nil {
			return err
		}
		return h.d.enqueue(ctx, a, domain.TriggerAcknowledged, now)
	}, transaction.Name("alert_acknowledge"))
	switch {
	case errors.Is(err, alertstore.ErrNotFound):
		return domain.Alert{}, apperrors.NewNotFound(CodeAlertNotFound, "The alert does not exist.")
	case errors.Is(err, domain.ErrAlertResolved):
		return domain.Alert{}, apperrors.NewConflict(CodeAlertResolved, "The alert is resolved.")
	case err != nil:
		return domain.Alert{}, h.d.failure(ctx, err)
	}
	return out, nil
}

// ResolveAlert is the command that resolves an alert.
type ResolveAlert struct {
	// ID is the ID of the alert, in lower case text form.
	ID        string
	Principal auth.Principal
}

// ResolveHandler runs ResolveAlert.
type ResolveHandler struct{ d AlertDeps }

// NewResolve makes the handler.
func NewResolve(d AlertDeps) (*ResolveHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &ResolveHandler{d: d}, nil
}

// Execute resolves the alert. An alert that is resolved gives the alert with no
// change. An alert that does not exist gives a 404 error.
func (h *ResolveHandler) Execute(ctx context.Context, cmd ResolveAlert) (domain.Alert, error) {
	var out domain.Alert
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		a, err := h.d.Store.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		now := timestamp(h.d.Now)
		by := principalRef(cmd.Principal)
		changed := a.Resolve(now, domain.Resolver{Kind: domain.ResolverPrincipal, Principal: &by})
		out = a
		if !changed {
			return nil
		}
		if err := h.d.Store.Update(ctx, a); err != nil {
			return err
		}
		act, err := h.d.newActivity(a, domain.ActivityResolved, now, &by)
		if err != nil {
			return err
		}
		if err := h.d.Store.AddActivity(ctx, act); err != nil {
			return err
		}
		if err := h.d.writeAudit(ctx, AuditEntry(ActionAlertResolve, "Alert resolved", a, now)); err != nil {
			return err
		}
		err = h.d.writeEvent(ctx, EventResolved, a.ID, map[string]any{"alertId": a.ID, "resolvedBy": string(domain.ResolverPrincipal)})
		if err != nil {
			return err
		}
		return h.d.enqueue(ctx, a, domain.TriggerResolved, now)
	}, transaction.Name("alert_resolve"))
	switch {
	case errors.Is(err, alertstore.ErrNotFound):
		return domain.Alert{}, apperrors.NewNotFound(CodeAlertNotFound, "The alert does not exist.")
	case err != nil:
		return domain.Alert{}, h.d.failure(ctx, err)
	}
	return out, nil
}
