package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/channelstore"
)

// Channels is the PostgreSQL store of the notification channels.
type Channels struct {
	pool *pgxpool.Pool
}

var _ channelstore.Store = (*Channels)(nil)

// NewChannels makes the store.
func NewChannels(pool *pgxpool.Pool) *Channels { return &Channels{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (s *Channels) Unavailable(err error) bool { return unavailable(err) }

const channelColumns = `id::text, name, kind, enabled, disabled_reason, min_severity, notify_on, addresses, format, url_host,
	has_signing_secret, previous_secret_expires_at, created_at, updated_at`

func scanChannel(row pgx.Row) (domain.Channel, error) {
	var (
		c                       domain.Channel
		kind, severity          string
		reason, format, urlHost *string
		notifyOn                []string
		addresses               []byte
	)
	err := row.Scan(&c.ID, &c.Name, &kind, &c.Enabled, &reason, &severity, &notifyOn, &addresses, &format, &urlHost,
		&c.HasSigningSecret, &c.PreviousSecretExpiresAt, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return domain.Channel{}, err
	}
	c.Kind, c.MinSeverity = domain.ChannelKind(kind), domain.Severity(severity)
	if reason != nil {
		c.DisabledReason = domain.DisabledReason(*reason)
	}
	if format != nil {
		c.Format = domain.WebhookFormat(*format)
	}
	if urlHost != nil {
		c.URLHost = *urlHost
	}
	for _, n := range notifyOn {
		c.NotifyOn = append(c.NotifyOn, domain.Trigger(n))
	}
	if len(addresses) > 0 {
		if err := json.Unmarshal(addresses, &c.Addresses); err != nil {
			return domain.Channel{}, fmt.Errorf("read addresses: %w", err)
		}
	}
	c.CreatedAt, c.UpdatedAt = c.CreatedAt.UTC(), c.UpdatedAt.UTC()
	c.PreviousSecretExpiresAt = utcPtr(c.PreviousSecretExpiresAt)
	return c, nil
}

// channelErr maps an error of the driver. A unique violation of the name gives the
// error of the port.
func channelErr(op string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == "notification_channels_name_key" {
		return channelstore.ErrNameTaken
	}
	return notFoundOr(op, channelstore.ErrUnavailable, channelstore.ErrNotFound, err)
}

func triggerStrings(in []domain.Trigger) []string {
	out := make([]string, 0, len(in))
	for _, t := range in {
		out = append(out, string(t))
	}
	return out
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func addressBytes(a []string) ([]byte, error) {
	if a == nil {
		return nil, nil
	}
	return json.Marshal(a)
}

// Create adds a channel.
func (s *Channels) Create(ctx context.Context, c domain.Channel) error {
	addr, err := addressBytes(c.Addresses)
	if err != nil {
		return fmt.Errorf("write addresses: %w", err)
	}
	_, err = clientpg.Conn(ctx, s.pool).Exec(ctx, `
		INSERT INTO notification_channels (id, name, kind, enabled, disabled_reason, min_severity, notify_on, addresses, format,
			url_host, has_signing_secret, previous_secret_expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		c.ID, c.Name, string(c.Kind), c.Enabled, nilIfEmpty(string(c.DisabledReason)), string(c.MinSeverity), triggerStrings(c.NotifyOn),
		addr, nilIfEmpty(string(c.Format)), nilIfEmpty(c.URLHost), c.HasSigningSecret, microPtr(c.PreviousSecretExpiresAt),
		micro(c.CreatedAt), micro(c.UpdatedAt))
	if err != nil {
		return channelErr("create notification channel", err)
	}
	return nil
}

// Get returns a channel.
func (s *Channels) Get(ctx context.Context, id string) (domain.Channel, error) {
	c, err := scanChannel(clientpg.Conn(ctx, s.pool).QueryRow(ctx,
		`SELECT `+channelColumns+` FROM notification_channels WHERE id = $1`, id))
	if err != nil {
		return domain.Channel{}, channelErr("get notification channel", err)
	}
	return c, nil
}

// GetForUpdate returns a channel and locks its row.
func (s *Channels) GetForUpdate(ctx context.Context, id string) (domain.Channel, error) {
	c, err := scanChannel(clientpg.Conn(ctx, s.pool).QueryRow(ctx,
		`SELECT `+channelColumns+` FROM notification_channels WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return domain.Channel{}, channelErr("lock notification channel", err)
	}
	return c, nil
}

func (s *Channels) scanRows(rows pgx.Rows, op string) ([]domain.Channel, error) {
	defer rows.Close()
	out := []domain.Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, wrap("read notification channel", channelstore.ErrUnavailable, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(op, channelstore.ErrUnavailable, err)
	}
	return out, nil
}

// List returns a page of channels, newest first.
func (s *Channels) List(ctx context.Context, after *channelstore.Cursor, limit int) ([]domain.Channel, error) {
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, s.pool)
	if after == nil {
		rows, err = conn.Query(ctx, `SELECT `+channelColumns+` FROM notification_channels ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	} else {
		rows, err = conn.Query(ctx, `SELECT `+channelColumns+` FROM notification_channels
			WHERE (created_at, id) < ($1, $2::uuid) ORDER BY created_at DESC, id DESC LIMIT $3`, micro(after.At), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list notification channels", channelstore.ErrUnavailable, err)
	}
	return s.scanRows(rows, "list notification channels")
}

// ListEnabled returns all enabled channels.
func (s *Channels) ListEnabled(ctx context.Context) ([]domain.Channel, error) {
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx,
		`SELECT `+channelColumns+` FROM notification_channels WHERE enabled ORDER BY created_at, id`)
	if err != nil {
		return nil, wrap("list enabled notification channels", channelstore.ErrUnavailable, err)
	}
	return s.scanRows(rows, "list enabled notification channels")
}

// Update writes the fields that an update can change.
func (s *Channels) Update(ctx context.Context, c domain.Channel) error {
	addr, err := addressBytes(c.Addresses)
	if err != nil {
		return fmt.Errorf("write addresses: %w", err)
	}
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE notification_channels SET name = $2, enabled = $3, disabled_reason = $4, min_severity = $5, notify_on = $6,
			addresses = $7, url_host = $8, has_signing_secret = $9, previous_secret_expires_at = $10, updated_at = $11
		WHERE id = $1`,
		c.ID, c.Name, c.Enabled, nilIfEmpty(string(c.DisabledReason)), string(c.MinSeverity), triggerStrings(c.NotifyOn), addr,
		nilIfEmpty(c.URLHost), c.HasSigningSecret, microPtr(c.PreviousSecretExpiresAt), micro(c.UpdatedAt))
	if err != nil {
		return channelErr("update notification channel", err)
	}
	if tag.RowsAffected() == 0 {
		return channelstore.ErrNotFound
	}
	return nil
}

// Disable sets enabled to false with the reason, if the channel is enabled.
func (s *Channels) Disable(ctx context.Context, id string, reason domain.DisabledReason, now time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE notification_channels SET enabled = false, disabled_reason = $2, updated_at = $3
		WHERE id = $1 AND enabled`, id, string(reason), micro(now))
	if err != nil {
		return false, wrap("disable notification channel", channelstore.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// Delete deletes a channel.
func (s *Channels) Delete(ctx context.Context, id string) error {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `DELETE FROM notification_channels WHERE id = $1`, id)
	if err != nil {
		return wrap("delete notification channel", channelstore.ErrUnavailable, err)
	}
	if tag.RowsAffected() == 0 {
		return channelstore.ErrNotFound
	}
	return nil
}
