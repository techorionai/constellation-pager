// Package emailout is the output adapter that sends a notification as an email
// through the email service. It uses the email client of platform-go.
package emailout

import (
	"context"
	"errors"
	"net"
	"net/http"

	"github.com/techorionai/constellation-platform-go/clients/email"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/notifier"
)

// Client is the part of the email client that the adapter uses.
type Client interface {
	MessagesSendWithResponse(ctx context.Context, params *email.MessagesSendParams, body email.MessagesSendJSONRequestBody,
		reqEditors ...email.RequestEditorFn) (*email.MessagesSendResponse, error)
}

// Config is the config of the sender.
type Config struct {
	// From is the address of the sender. A sender rule of the app pager must allow
	// it.
	From string
	// FromName is the display name of the sender. It can be empty.
	FromName string
}

// Sender sends a notification as an email. It implements notifier.Sender.
type Sender struct {
	client Client
	cfg    Config
}

var _ notifier.Sender = (*Sender)(nil)

// New makes the sender.
func New(c Client, cfg Config) *Sender { return &Sender{client: c, cfg: cfg} }

// Send sends the email. The idempotency key is the ID of the notification, so
// that a retry after a timeout does not send a second email in 24 hours. The
// result has no address and no text of the email service.
func (s *Sender) Send(ctx context.Context, r notifier.Request) domain.SendResult {
	to := make([]email.EmailAddress, 0, len(r.Channel.Addresses))
	to = append(to, r.Channel.Addresses...)
	req := email.ContentSendRequest{
		From: s.cfg.From,
		To:   to,
		Content: email.MessageContent{
			Subject: r.Message.EmailSubject(),
			Text:    r.Message.EmailText(),
		},
	}
	if s.cfg.FromName != "" {
		name := s.cfg.FromName
		req.FromName = &name
	}
	var body email.SendMessageRequest
	if err := body.FromContentSendRequest(req); err != nil {
		return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: domain.KindInvalid}
	}
	key := r.Message.NotificationID
	resp, err := s.client.MessagesSendWithResponse(ctx, &email.MessagesSendParams{IdempotencyKey: &key}, body)
	if err != nil {
		err = email.RequestError(err)
	} else {
		err = email.ResponseError(resp.HTTPResponse, resp.Body)
	}
	return Result(err)
}

// Result maps the error of a send to the result (plan 003 D7). A nil error is a
// result sent, also for a 202 with the status suppressed: the email service owns
// the delivery after the 202.
func Result(err error) domain.SendResult {
	switch {
	case err == nil:
		return domain.SendResult{Outcome: domain.OutcomeSent}
	case errors.Is(err, context.Canceled):
		return domain.SendResult{Outcome: domain.OutcomeCanceled}
	case errors.Is(err, email.ErrIdempotencyInProgress):
		return retry(err, domain.KindInProgress)
	case errors.Is(err, email.ErrUnavailable):
		return retry(err, unavailableKind(err))
	case errors.Is(err, email.ErrSenderNotAllowed):
		return permanent(domain.KindSenderNotAllowed)
	case errors.Is(err, email.ErrInvalid):
		return permanent(domain.KindInvalid)
	case isUnauthorized(err):
		// A 401 can come from an old token that a new token fixes.
		return retry(err, domain.KindDenied)
	case errors.Is(err, email.ErrDenied):
		return permanent(domain.KindDenied)
	case errors.Is(err, email.ErrIdempotencyKeyReused):
		return permanent(domain.KindKeyReused)
	default:
		// ErrRejected and each other error of the service.
		return permanent(domain.KindRejected)
	}
}

func isUnauthorized(err error) bool {
	var e *email.Error
	return errors.As(err, &e) && e.Status == http.StatusUnauthorized
}

func permanent(kind string) domain.SendResult {
	return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: kind}
}

func retry(err error, kind string) domain.SendResult {
	res := domain.SendResult{Outcome: domain.OutcomeRetry, ErrorKind: kind}
	if d, ok := email.RetryAfter(err); ok {
		res.RetryAfter = d
	}
	return res
}

// unavailableKind gives unavailable for a response of the service, and timeout or
// connection for an error before a response.
func unavailableKind(err error) string {
	var e *email.Error
	if errors.As(err, &e) && e.Status != 0 {
		return domain.KindUnavailable
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return domain.KindTimeout
	}
	return domain.KindConnection
}
