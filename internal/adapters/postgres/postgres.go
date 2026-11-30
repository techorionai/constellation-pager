// Package postgres is the PostgreSQL adapter of the alert store.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// unavailableCode tells whether a PostgreSQL error code means that the store
// cannot serve requests now. The classes are 08 (connection exception), 53
// (insufficient resources), and 57P (operator intervention: shutdown, crash
// shutdown, cannot connect now).
func unavailableCode(code string) bool {
	return strings.HasPrefix(code, "08") || strings.HasPrefix(code, "53") ||
		code == "57P01" || code == "57P02" || code == "57P03"
}

// unavailable tells whether err means that the store cannot serve requests. An
// error with a PostgreSQL error code is unavailable only for a code of class
// 08, class 53, or 57P01 to 57P03. An error with no code is unavailable only
// for a failure of the connection: a closed or refused connection, an end of
// the stream, a connection that the driver closed, or a timeout. A canceled
// context, a scan error, and each other error are not unavailable.
func unavailable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return unavailableCode(pgErr.Code)
	}
	var connErr *pgconn.ConnectError
	var netErr net.Error
	return errors.As(err, &connErr) || errors.As(err, &netErr) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, pgconn.ErrConnClosed) ||
		pgconn.Timeout(err)
}

// wrap maps an error of the driver. An unavailable store gives the sentinel
// error of the port. Each other error is a failure of the service.
func wrap(op string, sentinel, err error) error {
	if err == nil {
		return nil
	}
	if !unavailable(err) {
		return fmt.Errorf("%s: %w", op, err)
	}
	return fmt.Errorf("%s: %w: %w", op, sentinel, err)
}

// micro returns the time that the database keeps.
func micro(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// notFoundOr maps pgx.ErrNoRows to the not found error of the port.
func notFoundOr(op string, sentinelUnavailable, notFound, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound
	}
	return wrap(op, sentinelUnavailable, err)
}
