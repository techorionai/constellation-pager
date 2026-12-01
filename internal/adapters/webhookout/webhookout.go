// Package webhookout is the output adapter that sends a notification to a webhook
// URL. It uses the egress and webhook packages of platform-go. The client checks
// the address of each connection after DNS resolution, follows no redirect, and
// uses no proxy.
package webhookout

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/techorionai/constellation-platform-go/egress"
	"github.com/techorionai/constellation-platform-go/webhook"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/notifier"
)

// ContentType is the media type of the body of a request.
const ContentType = "application/json"

// Config is the config of the sender.
type Config struct {
	Policy egress.Policy
	// AllowHTTP lets the sender use an http URL.
	AllowHTTP bool
	// Timeout is the time limit of one attempt, and of the response headers.
	Timeout time.Duration
	// Version is in the header User-Agent.
	Version string
	// MeterProvider is for the metric constellation.egress.refused.
	MeterProvider metric.MeterProvider
	// Now gives the time of the classification. It is time.Now if nil.
	Now func() time.Time
}

// Sender sends the requests. It implements notifier.Sender.
type Sender struct {
	client    *egress.Client
	policy    egress.Policy
	allowHTTP bool
	userAgent string
	now       func() time.Time
}

var _ notifier.Sender = (*Sender)(nil)

// New makes the sender.
func New(c Config) *Sender {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	version := c.Version
	if version == "" {
		version = "dev"
	}
	return &Sender{
		client: egress.NewClient(c.Policy, egress.Options{
			Timeout: c.Timeout, ResponseHeaderTimeout: c.Timeout, MeterProvider: c.MeterProvider,
		}),
		policy: c.Policy, allowHTTP: c.AllowHTTP, userAgent: "constellation-pager/" + version, now: now,
	}
}

// Close closes the idle connections.
func (s *Sender) Close() { s.client.CloseIdleConnections() }

// Send checks the URL, signs and sends the request. The result never has the
// URL, a header value, or a body.
func (s *Sender) Send(ctx context.Context, r notifier.Request) domain.SendResult {
	// The check at the start of the send stops a clear-text send or a send to a
	// refused address after a change of the config (plan 003 D10).
	if _, err := egress.CheckURL(r.URL, s.policy, s.allowHTTP); err != nil {
		if errors.Is(err, egress.ErrAddressRefused) {
			return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: domain.KindAddressRefused}
		}
		return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: domain.KindURLRefused}
	}
	req, err := s.build(ctx, r)
	if err != nil {
		return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: domain.KindURLRefused}
	}
	resp, err := s.client.Do(req) //nolint:bodyclose // egress.Drain closes the body.
	if err != nil {
		egress.Drain(resp)
		return Map(0, nil, err, s.now())
	}
	status, header := resp.StatusCode, resp.Header
	egress.Drain(resp)
	return Map(status, header, nil, s.now())
}

// build makes the request. A generic channel has the signature headers.
func (s *Sender) build(ctx context.Context, r notifier.Request) (*http.Request, error) {
	if _, err := url.Parse(r.URL); err != nil {
		return nil, err
	}
	body, err := r.Message.Body(r.Channel.Format)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ContentType)
	req.Header.Set("User-Agent", s.userAgent)
	if r.Channel.Format != domain.FormatGeneric {
		return req, nil
	}
	secrets := make([]webhook.Secret, 0, len(r.Secrets))
	for _, raw := range r.Secrets {
		sec, err := webhook.ParseSecret(raw)
		if err != nil {
			return nil, errors.New("a signing secret is not valid")
		}
		secrets = append(secrets, sec)
	}
	at := r.Message.SentAt
	sig, err := webhook.Sign(r.Message.NotificationID, at, body, secrets...)
	if err != nil {
		return nil, errors.New("the request cannot be signed")
	}
	req.Header.Set(webhook.HeaderID, r.Message.NotificationID)
	req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(at.Unix(), 10))
	req.Header.Set(webhook.HeaderSignature, sig)
	return req, nil
}

// Map gives the result of a send from the status, the response header, and the
// error of the request (plan 003 D6). The classification of platform-go gives the
// first result. The pager changes a retry of 400, 401, 403, and 404 to a
// permanent failure, and an address that the dial refused too.
func Map(status int, header http.Header, err error, now time.Time) domain.SendResult {
	c := webhook.Classify(status, header, err, now)
	switch c.Outcome {
	case webhook.Canceled:
		return domain.SendResult{Outcome: domain.OutcomeCanceled}
	case webhook.Success:
		return domain.SendResult{Outcome: domain.OutcomeSent}
	case webhook.Gone:
		return domain.SendResult{Outcome: domain.OutcomeGone, ErrorKind: httpKind(status)}
	}
	if err != nil {
		kind := egress.Kind(err)
		if kind == domain.KindAddressRefused {
			return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: kind}
		}
		return domain.SendResult{Outcome: domain.OutcomeRetry, ErrorKind: kind}
	}
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return domain.SendResult{Outcome: domain.OutcomePermanent, ErrorKind: httpKind(status)}
	}
	return domain.SendResult{Outcome: domain.OutcomeRetry, ErrorKind: httpKind(status), RetryAfter: c.RetryAfter}
}

func httpKind(status int) string { return "http_" + strconv.Itoa(status) }
