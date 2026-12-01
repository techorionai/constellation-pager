package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	"github.com/techorionai/constellation-platform-go/retention"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/notificationstore"
)

// Notifications is the PostgreSQL store of the notification queue and log.
type Notifications struct {
	pool *pgxpool.Pool
}

var _ notificationstore.Store = (*Notifications)(nil)

// NewNotifications makes the store.
func NewNotifications(pool *pgxpool.Pool) *Notifications { return &Notifications{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (s *Notifications) Unavailable(err error) bool { return unavailable(err) }

const notificationColumns = `id::text, alert_id::text, channel_id::text, trigger, status, attempts, next_attempt_at, lease_until,
	failure_code, last_error_kind, created_at, updated_at, sent_at`

func scanNotification(row pgx.Row) (domain.Notification, error) {
	var (
		n                          domain.Notification
		alertID, failure, lastKind *string
		trig, status               string
	)
	err := row.Scan(&n.ID, &alertID, &n.ChannelID, &trig, &status, &n.Attempts, &n.NextAttemptAt, &n.LeaseUntil,
		&failure, &lastKind, &n.CreatedAt, &n.UpdatedAt, &n.SentAt)
	if err != nil {
		return domain.Notification{}, err
	}
	n.Trigger, n.Status = domain.Trigger(trig), domain.NotificationStatus(status)
	if alertID != nil {
		n.AlertID = *alertID
	}
	if failure != nil {
		n.FailureCode = domain.FailureCode(*failure)
	}
	if lastKind != nil {
		n.LastErrorKind = *lastKind
	}
	n.NextAttemptAt, n.CreatedAt, n.UpdatedAt = n.NextAttemptAt.UTC(), n.CreatedAt.UTC(), n.UpdatedAt.UTC()
	n.LeaseUntil, n.SentAt = utcPtr(n.LeaseUntil), utcPtr(n.SentAt)
	return n, nil
}

// Insert adds the notifications.
func (s *Notifications) Insert(ctx context.Context, list []domain.Notification) error {
	conn := clientpg.Conn(ctx, s.pool)
	for _, n := range list {
		_, err := conn.Exec(ctx, `
			INSERT INTO notifications (id, alert_id, channel_id, trigger, status, attempts, next_attempt_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'pending', 0, $5, $6, $6)`,
			n.ID, nilIfEmpty(n.AlertID), n.ChannelID, string(n.Trigger), micro(n.NextAttemptAt), micro(n.CreatedAt))
		if err != nil {
			return wrap("insert notification", notificationstore.ErrUnavailable, err)
		}
	}
	return nil
}

func (s *Notifications) list(ctx context.Context, column, id string, after *notificationstore.Cursor, limit int) ([]domain.Notification, error) {
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, s.pool)
	base := `SELECT ` + notificationColumns + ` FROM notifications WHERE ` + column + ` = $1`
	if after == nil {
		rows, err = conn.Query(ctx, base+` ORDER BY created_at DESC, id DESC LIMIT $2`, id, limit)
	} else {
		rows, err = conn.Query(ctx, base+` AND (created_at, id) < ($2, $3::uuid) ORDER BY created_at DESC, id DESC LIMIT $4`,
			id, micro(after.At), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list notifications", notificationstore.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, wrap("read notification", notificationstore.ErrUnavailable, err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list notifications", notificationstore.ErrUnavailable, err)
	}
	return out, nil
}

// ListByAlert returns a page of the notifications of an alert.
func (s *Notifications) ListByAlert(ctx context.Context, alertID string, after *notificationstore.Cursor, limit int) ([]domain.Notification, error) {
	return s.list(ctx, "alert_id", alertID, after, limit)
}

// ListByChannel returns a page of the notifications of a channel.
func (s *Notifications) ListByChannel(ctx context.Context, channelID string, after *notificationstore.Cursor, limit int) ([]domain.Notification, error) {
	return s.list(ctx, "channel_id", channelID, after, limit)
}

// Claim takes due notifications with a lease.
func (s *Notifications) Claim(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]domain.ClaimedNotification, error) {
	now = micro(now)
	conn := clientpg.Conn(ctx, s.pool)
	rows, err := conn.Query(ctx, `
		WITH due AS (
			SELECT id FROM notifications
			WHERE (status = 'pending' AND next_attempt_at <= $1) OR (status = 'sending' AND lease_until <= $1)
			ORDER BY next_attempt_at, id
			LIMIT $2
			FOR UPDATE SKIP LOCKED)
		UPDATE notifications n SET status = 'sending', attempts = n.attempts + 1, lease_until = $3, updated_at = $1
		FROM due WHERE n.id = due.id
		RETURNING n.id::text, n.alert_id::text, n.channel_id::text, n.trigger, n.status, n.attempts, n.next_attempt_at,
			n.lease_until, n.failure_code, n.last_error_kind, n.created_at, n.updated_at, n.sent_at`,
		now, limit, now.Add(lease))
	if err != nil {
		return nil, wrap("claim notifications", notificationstore.ErrUnavailable, err)
	}
	var claimed []domain.Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			rows.Close()
			return nil, wrap("read claimed notification", notificationstore.ErrUnavailable, err)
		}
		claimed = append(claimed, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, wrap("claim notifications", notificationstore.ErrUnavailable, err)
	}
	if len(claimed) == 0 {
		return nil, nil
	}
	channelIDs := make([]string, 0, len(claimed))
	alertIDs := make([]string, 0, len(claimed))
	for _, n := range claimed {
		channelIDs = append(channelIDs, n.ChannelID)
		if n.AlertID != "" {
			alertIDs = append(alertIDs, n.AlertID)
		}
	}
	channels, err := s.channelsByID(ctx, channelIDs)
	if err != nil {
		return nil, err
	}
	alerts, err := s.alertsByID(ctx, alertIDs)
	if err != nil {
		return nil, err
	}
	out := make([]domain.ClaimedNotification, 0, len(claimed))
	for _, n := range claimed {
		c := domain.ClaimedNotification{Notification: n}
		if ch, ok := channels[n.ChannelID]; ok {
			c.Channel = &ch
		}
		if a, ok := alerts[n.AlertID]; ok {
			c.Alert = &a
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Notifications) channelsByID(ctx context.Context, ids []string) (map[string]domain.Channel, error) {
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx,
		`SELECT `+channelColumns+` FROM notification_channels WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, wrap("read channels", notificationstore.ErrUnavailable, err)
	}
	defer rows.Close()
	out := map[string]domain.Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, wrap("read channel", notificationstore.ErrUnavailable, err)
		}
		out[c.ID] = c
	}
	return out, wrap("read channels", notificationstore.ErrUnavailable, rows.Err())
}

func (s *Notifications) alertsByID(ctx context.Context, ids []string) (map[string]domain.Alert, error) {
	out := map[string]domain.Alert{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx,
		`SELECT `+alertColumns+` FROM alerts WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, wrap("read alerts", notificationstore.ErrUnavailable, err)
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, wrap("read alert", notificationstore.ErrUnavailable, err)
		}
		out[a.ID] = a
	}
	return out, wrap("read alerts", notificationstore.ErrUnavailable, rows.Err())
}

// guard is the condition that the claim still holds the notification.
const guard = ` WHERE id = $1 AND status = 'sending' AND attempts = $2`

// WriteSent sets the result sent.
func (s *Notifications) WriteSent(ctx context.Context, c domain.ClaimedNotification, now time.Time) (bool, error) {
	t := micro(now)
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE notifications SET status = 'sent', lease_until = NULL, sent_at = $3, updated_at = $3`+guard,
		c.Notification.ID, c.Notification.Attempts, t)
	if err != nil {
		return false, wrap("write sent notification", notificationstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// WriteRetry sets the notification to pending with the next attempt time.
func (s *Notifications) WriteRetry(ctx context.Context, c domain.ClaimedNotification, next time.Time, errorKind string, now time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE notifications SET status = 'pending', next_attempt_at = $3, lease_until = NULL, last_error_kind = $4, updated_at = $5`+guard,
		c.Notification.ID, c.Notification.Attempts, micro(next), nilIfEmpty(errorKind), micro(now))
	if err != nil {
		return false, wrap("write retry of notification", notificationstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// WriteFailed sets the result failed.
func (s *Notifications) WriteFailed(ctx context.Context, c domain.ClaimedNotification, code domain.FailureCode, errorKind string, now time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE notifications SET status = 'failed', lease_until = NULL, failure_code = $3, last_error_kind = $4, updated_at = $5`+guard,
		c.Notification.ID, c.Notification.Attempts, string(code), nilIfEmpty(errorKind), micro(now))
	if err != nil {
		return false, wrap("write failed notification", notificationstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseLease gives the notification back with no attempt counted.
func (s *Notifications) ReleaseLease(ctx context.Context, c domain.ClaimedNotification, now time.Time) (bool, error) {
	t := micro(now)
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE notifications SET status = 'pending', attempts = attempts - 1, next_attempt_at = $3, lease_until = NULL, updated_at = $3`+guard,
		c.Notification.ID, c.Notification.Attempts, t)
	if err != nil {
		return false, wrap("release the lease of a notification", notificationstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// FailPending sets each pending notification of a channel to failed.
func (s *Notifications) FailPending(ctx context.Context, channelID string, code domain.FailureCode, now time.Time) ([]notificationstore.FailedRow, error) {
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx, `
		UPDATE notifications SET status = 'failed', failure_code = $2, lease_until = NULL, updated_at = $3
		WHERE channel_id = $1 AND status = 'pending'
		RETURNING id::text, alert_id::text, channel_id::text`, channelID, string(code), micro(now))
	if err != nil {
		return nil, wrap("fail pending notifications", notificationstore.ErrUnavailable, err)
	}
	defer rows.Close()
	var out []notificationstore.FailedRow
	for rows.Next() {
		var r notificationstore.FailedRow
		var alertID *string
		if err := rows.Scan(&r.NotificationID, &alertID, &r.ChannelID); err != nil {
			return nil, wrap("read failed notification", notificationstore.ErrUnavailable, err)
		}
		if alertID != nil {
			r.AlertID = *alertID
		}
		out = append(out, r)
	}
	return out, wrap("fail pending notifications", notificationstore.ErrUnavailable, rows.Err())
}

// CountDue returns the number of due notifications.
func (s *Notifications) CountDue(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := clientpg.Conn(ctx, s.pool).QueryRow(ctx, `
		SELECT count(*) FROM notifications
		WHERE (status = 'pending' AND next_attempt_at <= $1) OR (status = 'sending' AND lease_until <= $1)`, micro(now)).Scan(&n)
	if err != nil {
		return 0, wrap("count due notifications", notificationstore.ErrUnavailable, err)
	}
	return n, nil
}

// TestPurger deletes the old test notifications. A notification with an alert
// goes with its alert.
type TestPurger struct {
	pool *pgxpool.Pool
}

var _ retention.Purger = (*TestPurger)(nil)

// NewTestPurger makes the purger.
func NewTestPurger(pool *pgxpool.Pool) *TestPurger { return &TestPurger{pool: pool} }

// Purge deletes at most params.Limit test notifications that are older than
// params.Before and are not pending or sending.
func (p *TestPurger) Purge(ctx context.Context, params retention.PurgeParams) (int, error) {
	if params.Limit < 1 {
		return 0, errors.New("retention: the limit must be 1 or more")
	}
	tag, err := p.pool.Exec(ctx, `
		DELETE FROM notifications WHERE id IN (
			SELECT id FROM notifications
			WHERE alert_id IS NULL AND created_at < $1 AND status IN ('sent', 'failed')
			ORDER BY created_at LIMIT $2)`, params.Before, params.Limit)
	if err != nil {
		return 0, fmt.Errorf("retention: purge test notifications: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
