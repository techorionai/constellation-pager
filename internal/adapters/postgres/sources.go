package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/sourcestore"
)

// Sources is the PostgreSQL store of the alert sources.
type Sources struct {
	pool *pgxpool.Pool
}

var _ sourcestore.Store = (*Sources)(nil)

// NewSources makes the store.
func NewSources(pool *pgxpool.Pool) *Sources { return &Sources{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (s *Sources) Unavailable(err error) bool { return unavailable(err) }

const sourceColumns = `id::text, name, kind, description, default_severity, token_hint, previous_token_expires_at, created_at, updated_at`

const uniqueViolation = "23505"

func scanSource(row pgx.Row) (domain.AlertSource, error) {
	var (
		s              domain.AlertSource
		kind, severity string
	)
	if err := row.Scan(&s.ID, &s.Name, &kind, &s.Description, &severity, &s.TokenHint, &s.PreviousTokenExpiresAt,
		&s.CreatedAt, &s.UpdatedAt); err != nil {
		return domain.AlertSource{}, err
	}
	s.Kind, s.DefaultSeverity = domain.SourceKind(kind), domain.Severity(severity)
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	s.PreviousTokenExpiresAt = utcPtr(s.PreviousTokenExpiresAt)
	return s, nil
}

// sourceErr maps an error of the driver. A unique violation of the name or of
// the token hash gives the error of the port.
func sourceErr(op string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		switch pgErr.ConstraintName {
		case "alert_sources_name_key":
			return sourcestore.ErrNameTaken
		case "alert_sources_token_hash_key":
			return sourcestore.ErrTokenInUse
		}
	}
	return notFoundOr(op, sourcestore.ErrUnavailable, sourcestore.ErrNotFound, err)
}

// tokenUsedByOther tells whether a source other than id has the hash as its
// current or previous token hash. A token must find one source only.
func (s *Sources) tokenUsedByOther(ctx context.Context, id string, tokenHash []byte) (bool, error) {
	var used bool
	err := clientpg.Conn(ctx, s.pool).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM alert_sources WHERE id::text <> $1 AND (token_hash = $2 OR previous_token_hash = $2))`,
		id, tokenHash).Scan(&used)
	if err != nil {
		return false, wrap("check the token hash", sourcestore.ErrUnavailable, err)
	}
	return used, nil
}

// Create adds a source.
func (s *Sources) Create(ctx context.Context, a domain.AlertSource, tokenHash []byte) error {
	if used, err := s.tokenUsedByOther(ctx, a.ID, tokenHash); err != nil {
		return err
	} else if used {
		return sourcestore.ErrTokenInUse
	}
	_, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		INSERT INTO alert_sources (id, name, kind, description, default_severity, token_hash, token_hint, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		a.ID, a.Name, string(a.Kind), a.Description, string(a.DefaultSeverity), tokenHash, a.TokenHint,
		micro(a.CreatedAt), micro(a.UpdatedAt))
	if err == nil {
		return nil
	}
	return sourceErr("create alert source", err)
}

// Get returns a source.
func (s *Sources) Get(ctx context.Context, id string) (domain.AlertSource, error) {
	a, err := scanSource(clientpg.Conn(ctx, s.pool).QueryRow(ctx, `SELECT `+sourceColumns+` FROM alert_sources WHERE id = $1`, id))
	if err != nil {
		return domain.AlertSource{}, sourceErr("get alert source", err)
	}
	return a, nil
}

// GetForUpdate returns a source and locks its row.
func (s *Sources) GetForUpdate(ctx context.Context, id string) (domain.AlertSource, error) {
	a, err := scanSource(clientpg.Conn(ctx, s.pool).QueryRow(ctx,
		`SELECT `+sourceColumns+` FROM alert_sources WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return domain.AlertSource{}, sourceErr("lock alert source", err)
	}
	return a, nil
}

// GetByNameForUpdate returns the record of the source with the name and locks
// its row.
func (s *Sources) GetByNameForUpdate(ctx context.Context, name string) (sourcestore.Record, error) {
	var hash []byte
	row := clientpg.Conn(ctx, s.pool).QueryRow(ctx,
		`SELECT `+sourceColumns+`, token_hash FROM alert_sources WHERE name = $1 FOR UPDATE`, name)
	src, err := scanSource(&bytesRow{row: row, extra: &hash})
	if err != nil {
		return sourcestore.Record{}, sourceErr("lock alert source by name", err)
	}
	return sourcestore.Record{Source: src, TokenHash: hash}, nil
}

// bytesRow adds one bytea destination to the destinations of a scan.
type bytesRow struct {
	row   pgx.Row
	extra *[]byte
}

func (r *bytesRow) Scan(dest ...any) error { return r.row.Scan(append(dest, r.extra)...) }

// List returns a page of sources, newest first.
func (s *Sources) List(ctx context.Context, after *sourcestore.Cursor, limit int) ([]domain.AlertSource, error) {
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, s.pool)
	if after == nil {
		rows, err = conn.Query(ctx, `SELECT `+sourceColumns+` FROM alert_sources ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	} else {
		rows, err = conn.Query(ctx, `SELECT `+sourceColumns+` FROM alert_sources
			WHERE (created_at, id) < ($1, $2::uuid) ORDER BY created_at DESC, id DESC LIMIT $3`, micro(after.At), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list alert sources", sourcestore.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.AlertSource{}
	for rows.Next() {
		a, err := scanSource(rows)
		if err != nil {
			return nil, wrap("read alert source", sourcestore.ErrUnavailable, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list alert sources", sourcestore.ErrUnavailable, err)
	}
	return out, nil
}

// Update writes the fields that an update can change.
func (s *Sources) Update(ctx context.Context, a domain.AlertSource) error {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `
		UPDATE alert_sources SET name = $2, description = $3, default_severity = $4, updated_at = $5 WHERE id = $1`,
		a.ID, a.Name, a.Description, string(a.DefaultSeverity), micro(a.UpdatedAt))
	if err != nil {
		return sourceErr("update alert source", err)
	}
	if tag.RowsAffected() == 0 {
		return sourcestore.ErrNotFound
	}
	return nil
}

// Delete deletes a source.
func (s *Sources) Delete(ctx context.Context, id string) error {
	tag, err := clientpg.Conn(ctx, s.pool).Exec(ctx, `DELETE FROM alert_sources WHERE id = $1`, id)
	if err != nil {
		return wrap("delete alert source", sourcestore.ErrUnavailable, err)
	}
	if tag.RowsAffected() == 0 {
		return sourcestore.ErrNotFound
	}
	return nil
}

// SetToken sets the new token hash. The old hash becomes the previous hash when
// previousUntil is set. Else the statement clears the previous hash.
func (s *Sources) SetToken(ctx context.Context, id string, tokenHash []byte, hint string, previousUntil *time.Time, now time.Time) (domain.AlertSource, error) {
	if used, err := s.tokenUsedByOther(ctx, id, tokenHash); err != nil {
		return domain.AlertSource{}, err
	} else if used {
		return domain.AlertSource{}, sourcestore.ErrTokenInUse
	}
	var until *time.Time
	if previousUntil != nil {
		u := micro(*previousUntil)
		until = &u
	}
	a, err := scanSource(clientpg.Conn(ctx, s.pool).QueryRow(ctx, `
		UPDATE alert_sources SET
			previous_token_hash = CASE WHEN $4::timestamptz IS NULL THEN NULL ELSE token_hash END,
			previous_token_expires_at = $4,
			token_hash = $2, token_hint = $3, updated_at = $5
		WHERE id = $1
		RETURNING `+sourceColumns, id, tokenHash, hint, until, micro(now)))
	if err != nil {
		return domain.AlertSource{}, sourceErr("set the token of the alert source", err)
	}
	return a, nil
}

// FindByToken finds the source with the hash as its current or previous token.
func (s *Sources) FindByToken(ctx context.Context, tokenHash []byte) (sourcestore.TokenMatch, error) {
	var (
		m              sourcestore.TokenMatch
		kind, severity string
		current        bool
	)
	// Read 2 rows at most. A hash that more than 1 source has gives no match, so
	// the service never selects a source by chance.
	rows, err := clientpg.Conn(ctx, s.pool).Query(ctx, `
		SELECT id::text, kind, default_severity, token_hash = $1, previous_token_expires_at
		FROM alert_sources WHERE token_hash = $1 OR previous_token_hash = $1 LIMIT 2`, tokenHash)
	if err != nil {
		return sourcestore.TokenMatch{}, wrap("find the alert source by token", sourcestore.ErrUnavailable, err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		if n == 1 {
			if err := rows.Scan(&m.SourceID, &kind, &severity, &current, &m.PreviousExpiresAt); err != nil {
				return sourcestore.TokenMatch{}, wrap("find the alert source by token", sourcestore.ErrUnavailable, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return sourcestore.TokenMatch{}, wrap("find the alert source by token", sourcestore.ErrUnavailable, err)
	}
	if n != 1 {
		return sourcestore.TokenMatch{}, sourcestore.ErrNotFound
	}
	m.Kind, m.DefaultSeverity = domain.SourceKind(kind), domain.Severity(severity)
	m.Which = sourcestore.TokenCurrent
	if !current {
		m.Which = sourcestore.TokenPrevious
	}
	m.PreviousExpiresAt = utcPtr(m.PreviousExpiresAt)
	return m, nil
}
