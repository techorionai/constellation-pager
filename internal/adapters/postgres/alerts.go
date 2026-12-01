package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
)

// Alerts is the PostgreSQL store of the alerts and their activities.
type Alerts struct {
	pool *pgxpool.Pool
}

var _ alertstore.Store = (*Alerts)(nil)

// NewAlerts makes the store.
func NewAlerts(pool *pgxpool.Pool) *Alerts { return &Alerts{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (s *Alerts) Unavailable(err error) bool { return unavailable(err) }

const alertColumns = `id::text, origin_kind, source_id::text, origin_app, dedup_key, status, severity, summary, details,
	labels, links, resource, occurrence_count, first_triggered_at, last_triggered_at, acknowledged_at, acknowledged_by,
	resolved_at, resolved_by, created_at, updated_at`

type principalJSON struct {
	PrincipalID   string `json:"principalId"`
	PrincipalType string `json:"principalType"`
}

type resolverJSON struct {
	Kind          string `json:"kind"`
	PrincipalID   string `json:"principalId,omitempty"`
	PrincipalType string `json:"principalType,omitempty"`
}

type resourceJSON struct {
	App  string `json:"app"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

type linkJSON struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

func principalBytes(p *domain.PrincipalRef) ([]byte, error) {
	if p == nil {
		return nil, nil
	}
	return json.Marshal(principalJSON{PrincipalID: p.ID, PrincipalType: p.Type})
}

func resolverBytes(r *domain.Resolver) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	v := resolverJSON{Kind: string(r.Kind)}
	if r.Principal != nil {
		v.PrincipalID, v.PrincipalType = r.Principal.ID, r.Principal.Type
	}
	return json.Marshal(v)
}

func scanAlert(row pgx.Row) (domain.Alert, error) {
	var (
		a                                  domain.Alert
		kind, status, severity             string
		sourceID, app                      *string
		labels, links, resource, ackBy, rb []byte
	)
	err := row.Scan(&a.ID, &kind, &sourceID, &app, &a.DedupKey, &status, &severity, &a.Summary, &a.Details,
		&labels, &links, &resource, &a.OccurrenceCount, &a.FirstTriggeredAt, &a.LastTriggeredAt, &a.AcknowledgedAt, &ackBy,
		&a.ResolvedAt, &rb, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return domain.Alert{}, err
	}
	a.Origin.Kind = domain.OriginKind(kind)
	if sourceID != nil {
		a.Origin.SourceID = *sourceID
	}
	if app != nil {
		a.Origin.App = *app
	}
	a.Status, a.Severity = domain.Status(status), domain.Severity(severity)
	if err := json.Unmarshal(labels, &a.Labels); err != nil {
		return domain.Alert{}, fmt.Errorf("read labels: %w", err)
	}
	var ls []linkJSON
	if err := json.Unmarshal(links, &ls); err != nil {
		return domain.Alert{}, fmt.Errorf("read links: %w", err)
	}
	a.Links = make([]domain.Link, 0, len(ls))
	for _, l := range ls {
		a.Links = append(a.Links, domain.Link{Kind: l.Kind, URL: l.URL})
	}
	if len(resource) > 0 {
		var r resourceJSON
		if err := json.Unmarshal(resource, &r); err != nil {
			return domain.Alert{}, fmt.Errorf("read resource: %w", err)
		}
		a.Resource = &domain.Resource{App: r.App, Type: r.Type, ID: r.ID}
	}
	if len(ackBy) > 0 {
		var p principalJSON
		if err := json.Unmarshal(ackBy, &p); err != nil {
			return domain.Alert{}, fmt.Errorf("read acknowledgedBy: %w", err)
		}
		a.AcknowledgedBy = &domain.PrincipalRef{ID: p.PrincipalID, Type: p.PrincipalType}
	}
	if len(rb) > 0 {
		var r resolverJSON
		if err := json.Unmarshal(rb, &r); err != nil {
			return domain.Alert{}, fmt.Errorf("read resolvedBy: %w", err)
		}
		res := &domain.Resolver{Kind: domain.ResolverKind(r.Kind)}
		if r.PrincipalID != "" {
			res.Principal = &domain.PrincipalRef{ID: r.PrincipalID, Type: r.PrincipalType}
		}
		a.ResolvedBy = res
	}
	a.FirstTriggeredAt, a.LastTriggeredAt = a.FirstTriggeredAt.UTC(), a.LastTriggeredAt.UTC()
	a.CreatedAt, a.UpdatedAt = a.CreatedAt.UTC(), a.UpdatedAt.UTC()
	a.AcknowledgedAt, a.ResolvedAt = utcPtr(a.AcknowledgedAt), utcPtr(a.ResolvedAt)
	return a, nil
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// Trigger adds the alert or counts the trigger on the open alert of the key. The
// statement is one INSERT with ON CONFLICT on the unique partial index of the
// open alerts. The system column xmax is 0 for a row that the statement made.
func (s *Alerts) Trigger(ctx context.Context, a domain.Alert) (alertstore.TriggerResult, error) {
	labels, err := json.Marshal(nonNilLabels(a.Labels))
	if err != nil {
		return alertstore.TriggerResult{}, fmt.Errorf("write labels: %w", err)
	}
	links := make([]linkJSON, 0, len(a.Links))
	for _, l := range a.Links {
		links = append(links, linkJSON{Kind: l.Kind, URL: l.URL})
	}
	linksB, err := json.Marshal(links)
	if err != nil {
		return alertstore.TriggerResult{}, fmt.Errorf("write links: %w", err)
	}
	var resource []byte
	if a.Resource != nil {
		if resource, err = json.Marshal(resourceJSON{App: a.Resource.App, Type: a.Resource.Type, ID: a.Resource.ID}); err != nil {
			return alertstore.TriggerResult{}, fmt.Errorf("write resource: %w", err)
		}
	}
	var sourceID, app *string
	if a.Origin.SourceID != "" {
		sourceID = &a.Origin.SourceID
	}
	if a.Origin.App != "" {
		app = &a.Origin.App
	}
	at := micro(a.FirstTriggeredAt)
	row := clientpg.Conn(ctx, s.pool).QueryRow(ctx, `
		INSERT INTO alerts (id, origin_kind, source_id, origin_app, origin_key, dedup_key, status, severity, summary, details,
			labels, links, resource, occurrence_count, first_triggered_at, last_triggered_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'triggered', $7, $8, $9, $10, $11, $12, 1, $13, $13, $13, $13)
		ON CONFLICT (origin_key, dedup_key) WHERE status <> 'resolved'
		DO UPDATE SET occurrence_count = alerts.occurrence_count + 1,
			last_triggered_at = GREATEST(alerts.last_triggered_at, EXCLUDED.last_triggered_at),
			updated_at = GREATEST(alerts.updated_at, EXCLUDED.updated_at)
		RETURNING `+alertColumns+`, (xmax = 0) AS created`,
		a.ID, string(a.Origin.Kind), sourceID, app, a.Origin.Key(), a.DedupKey, string(a.Severity), a.Summary, a.Details,
		labels, linksB, resource, at)
	var created bool
	out, err := scanAlertWith(row, &created)
	if err != nil {
		return alertstore.TriggerResult{}, wrap("trigger alert", alertstore.ErrUnavailable, err)
	}
	return alertstore.TriggerResult{Alert: out, Created: created}, nil
}

// scanAlertWith scans the alert columns and one more bool column.
func scanAlertWith(row pgx.Row, extra *bool) (domain.Alert, error) {
	return scanAlert(&extraRow{row: row, extra: extra})
}

// extraRow adds one bool destination to the destinations of a scan.
type extraRow struct {
	row   pgx.Row
	extra *bool
}

func (r *extraRow) Scan(dest ...any) error { return r.row.Scan(append(dest, r.extra)...) }

func nonNilLabels(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// ResolveOpen resolves the open alert of the key in one statement.
func (s *Alerts) ResolveOpen(ctx context.Context, originKey, dedupKey string, now time.Time, by domain.Resolver) (domain.Alert, bool, error) {
	rb, err := resolverBytes(&by)
	if err != nil {
		return domain.Alert{}, false, fmt.Errorf("write resolvedBy: %w", err)
	}
	t := micro(now)
	a, err := scanAlert(clientpg.Conn(ctx, s.pool).QueryRow(ctx, `
		UPDATE alerts SET status = 'resolved', resolved_at = $3, resolved_by = $4, updated_at = $3
		WHERE origin_key = $1 AND dedup_key = $2 AND status <> 'resolved'
		RETURNING `+alertColumns, originKey, dedupKey, t, rb))
	switch {
	case err == nil:
		return a, true, nil
	case isNoRows(err):
		return domain.Alert{}, false, nil
	default:
		return domain.Alert{}, false, wrap("resolve open alert", alertstore.ErrUnavailable, err)
	}
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// GetForUpdate returns the alert and locks its row.
func (s *Alerts) GetForUpdate(ctx context.Context, id string) (domain.Alert, error) {
	a, err := scanAlert(clientpg.Conn(ctx, s.pool).QueryRow(ctx,
		`SELECT `+alertColumns+` FROM alerts WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return domain.Alert{}, notFoundOr("lock alert", alertstore.ErrUnavailable, alertstore.ErrNotFound, err)
	}
	return a, nil
}

// Update writes the status fields of the alert.
func (s *Alerts) Update(ctx context.Context, a domain.Alert) error {
	ab, err := principalBytes(a.AcknowledgedBy)
	if err != nil {
		return fmt.Errorf("write acknowledgedBy: %w", err)
	}
	rb, err := resolverBytes(a.ResolvedBy)
	if err != nil {
		return fmt.Errorf("write resolvedBy: %w", err)
	}
	_, err = clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE alerts SET status = $2, acknowledged_at = $3, acknowledged_by = $4, resolved_at = $5, resolved_by = $6, updated_at = $7
		WHERE id = $1`,
		a.ID, string(a.Status), microPtr(a.AcknowledgedAt), ab, microPtr(a.ResolvedAt), rb, micro(a.UpdatedAt))
	return wrap("update alert", alertstore.ErrUnavailable, err)
}

func microPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	m := micro(*t)
	return &m
}

// AddActivity adds an activity.
func (s *Alerts) AddActivity(ctx context.Context, a domain.Activity) error {
	actor, err := principalBytes(a.Actor)
	if err != nil {
		return fmt.Errorf("write actor: %w", err)
	}
	_, err = clientpg.Conn(ctx, s.pool).Exec(ctx, `
		INSERT INTO alert_activities (id, alert_id, kind, at, actor, occurrence_count, notification_id, channel_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		a.ID, a.AlertID, string(a.Kind), micro(a.At), actor, a.OccurrenceCount, nilIfEmpty(a.NotificationID), nilIfEmpty(a.ChannelID))
	return wrap("add activity", alertstore.ErrUnavailable, err)
}

// Get returns an alert.
func (s *Alerts) Get(ctx context.Context, id string) (domain.Alert, error) {
	a, err := scanAlert(clientpg.Conn(ctx, s.pool).QueryRow(ctx, `SELECT `+alertColumns+` FROM alerts WHERE id = $1`, id))
	if err != nil {
		return domain.Alert{}, notFoundOr("get alert", alertstore.ErrUnavailable, alertstore.ErrNotFound, err)
	}
	return a, nil
}

// List returns a page of alerts, newest first.
func (s *Alerts) List(ctx context.Context, f alertstore.Filter, after *alertstore.Cursor, limit int) ([]domain.Alert, error) {
	var (
		where []string
		args  []any
	)
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if len(f.Statuses) > 0 {
		v := make([]string, 0, len(f.Statuses))
		for _, st := range f.Statuses {
			v = append(v, string(st))
		}
		where = append(where, "status = ANY("+arg(v)+")")
	}
	if len(f.Severities) > 0 {
		v := make([]string, 0, len(f.Severities))
		for _, sv := range f.Severities {
			v = append(v, string(sv))
		}
		where = append(where, "severity = ANY("+arg(v)+")")
	}
	if f.OriginKind != "" {
		where = append(where, "origin_kind = "+arg(string(f.OriginKind)))
	}
	if f.SourceID != "" {
		where = append(where, "source_id = "+arg(f.SourceID))
	}
	if f.App != "" {
		where = append(where, "origin_app = "+arg(f.App))
	}
	if f.From != nil {
		where = append(where, "first_triggered_at >= "+arg(micro(*f.From)))
	}
	if f.To != nil {
		where = append(where, "first_triggered_at < "+arg(micro(*f.To)))
	}
	if after != nil {
		where = append(where, "(first_triggered_at, id) < ("+arg(micro(after.At))+", "+arg(after.ID)+")")
	}
	q := `SELECT ` + alertColumns + ` FROM alerts`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY first_triggered_at DESC, id DESC LIMIT " + arg(limit)
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx, q, args...)
	if err != nil {
		return nil, wrap("list alerts", alertstore.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.Alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, wrap("scan alert", alertstore.ErrUnavailable, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list alerts", alertstore.ErrUnavailable, err)
	}
	return out, nil
}

// ListActivities returns a page of activities, oldest first.
func (s *Alerts) ListActivities(ctx context.Context, alertID string, after *alertstore.Cursor, limit int) ([]domain.Activity, error) {
	const cols = `id::text, alert_id::text, kind, at, actor, occurrence_count, notification_id::text, channel_id::text`
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, s.pool)
	if after == nil {
		rows, err = conn.Query(ctx, `SELECT `+cols+` FROM alert_activities WHERE alert_id = $1 ORDER BY at, id LIMIT $2`, alertID, limit)
	} else {
		rows, err = conn.Query(ctx, `SELECT `+cols+` FROM alert_activities WHERE alert_id = $1 AND (at, id) > ($2, $3)
			ORDER BY at, id LIMIT $4`, alertID, micro(after.At), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list activities", alertstore.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.Activity{}
	for rows.Next() {
		var (
			a     domain.Activity
			kind  string
			actor []byte
			nid   *string
			cid   *string
		)
		if err := rows.Scan(&a.ID, &a.AlertID, &kind, &a.At, &actor, &a.OccurrenceCount, &nid, &cid); err != nil {
			return nil, wrap("scan activity", alertstore.ErrUnavailable, err)
		}
		a.Kind, a.At = domain.ActivityKind(kind), a.At.UTC()
		if nid != nil {
			a.NotificationID = *nid
		}
		if cid != nil {
			a.ChannelID = *cid
		}
		if len(actor) > 0 {
			var p principalJSON
			if err := json.Unmarshal(actor, &p); err != nil {
				return nil, fmt.Errorf("read actor: %w", err)
			}
			a.Actor = &domain.PrincipalRef{ID: p.PrincipalID, Type: p.PrincipalType}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list activities", alertstore.ErrUnavailable, err)
	}
	return out, nil
}

// CountOpen returns the number of open alerts for each status and severity.
func (s *Alerts) CountOpen(ctx context.Context) ([]alertstore.OpenCount, error) {
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx,
		`SELECT status, severity, count(*) FROM alerts WHERE status <> 'resolved' GROUP BY status, severity`)
	if err != nil {
		return nil, wrap("count open alerts", alertstore.ErrUnavailable, err)
	}
	defer rows.Close()
	var out []alertstore.OpenCount
	for rows.Next() {
		var st, sv string
		var n int64
		if err := rows.Scan(&st, &sv, &n); err != nil {
			return nil, wrap("scan open count", alertstore.ErrUnavailable, err)
		}
		out = append(out, alertstore.OpenCount{Status: domain.Status(st), Severity: domain.Severity(sv), Count: n})
	}
	return out, wrap("count open alerts", alertstore.ErrUnavailable, rows.Err())
}
