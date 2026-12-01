package emailout_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/clients/email"

	"github.com/techorionai/constellation-pager/internal/adapters/emailout"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/notifier"
)

func status(code int, body string, header http.Header) error {
	if header == nil {
		header = http.Header{}
	}
	return email.ResponseError(&http.Response{StatusCode: code, Header: header}, []byte(body))
}

// U9 (plan 003): the result map of an email send.
func TestU9_ResultMap(t *testing.T) {
	retryHeader := http.Header{"Retry-After": {"7"}}
	cases := []struct {
		name  string
		err   error
		want  domain.SendOutcome
		kind  string
		after time.Duration
	}{
		{"202 suppressed", status(202, `{"status":"suppressed"}`, nil), domain.OutcomeSent, "", 0},
		{"unavailable 503", status(503, "", retryHeader), domain.OutcomeRetry, domain.KindUnavailable, 7 * time.Second},
		{"in progress", status(409, `{"code":"idempotency_request_in_progress"}`, http.Header{"Retry-After": {"1"}}), domain.OutcomeRetry, domain.KindInProgress, time.Second},
		{"request error", email.RequestError(context.DeadlineExceeded), domain.OutcomeRetry, domain.KindTimeout, 0},
		{"connection", email.RequestError(errors.New("connection refused")), domain.OutcomeRetry, domain.KindConnection, 0},
		{"sender not allowed", status(422, `{"code":"sender_not_allowed"}`, nil), domain.OutcomePermanent, domain.KindSenderNotAllowed, 0},
		{"invalid 400", status(400, "", nil), domain.OutcomePermanent, domain.KindInvalid, 0},
		{"invalid 422", status(422, `{"code":"validation_failed"}`, nil), domain.OutcomePermanent, domain.KindInvalid, 0},
		{"unauthorized 401", status(401, "", nil), domain.OutcomeRetry, domain.KindDenied, 0},
		{"denied", status(403, "", nil), domain.OutcomePermanent, domain.KindDenied, 0},
		{"rejected", status(301, "", nil), domain.OutcomePermanent, domain.KindRejected, 0},
		{"key reused", status(422, `{"code":"idempotency_key_reused"}`, nil), domain.OutcomePermanent, domain.KindKeyReused, 0},
		{"canceled", email.RequestError(context.Canceled), domain.OutcomeCanceled, "", 0},
	}
	for _, tc := range cases {
		got := emailout.Result(tc.err)
		if got.Outcome != tc.want || got.ErrorKind != tc.kind || got.RetryAfter != tc.after {
			t.Errorf("%s: result = %+v, want %s %q %s", tc.name, got, tc.want, tc.kind, tc.after)
		}
	}
}

type fakeClient struct {
	key  string
	body email.SendMessageRequest
}

func (f *fakeClient) MessagesSendWithResponse(_ context.Context, p *email.MessagesSendParams, b email.MessagesSendJSONRequestBody, _ ...email.RequestEditorFn) (*email.MessagesSendResponse, error) {
	f.key, f.body = *p.IdempotencyKey, b
	return &email.MessagesSendResponse{HTTPResponse: &http.Response{StatusCode: 202}}, nil
}

// The send uses the notification ID as the idempotency key, the configured sender,
// and the addresses of the channel.
func TestSendBuildsContentRequest(t *testing.T) {
	fc := &fakeClient{}
	s := emailout.New(fc, emailout.Config{From: "pager@example.com", FromName: "Pager"})
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	a := domain.Alert{ID: "a", Origin: domain.Origin{Kind: domain.OriginService, App: "x"}, Severity: domain.SeverityCritical,
		Summary: "Disk full", OccurrenceCount: 1, FirstTriggeredAt: at}
	res := s.Send(context.Background(), notifier.Request{
		Channel: domain.Channel{Kind: domain.ChannelEmail, Addresses: []string{"a@example.com", "b@example.com"}},
		Message: domain.Message{NotificationID: "n-1", Trigger: domain.TriggerTriggered, Alert: &a, SentAt: at},
	})
	if res.Outcome != domain.OutcomeSent || fc.key != "n-1" {
		t.Fatalf("result = %+v, key = %q", res, fc.key)
	}
	req, err := fc.body.AsContentSendRequest()
	if err != nil || req.From != "pager@example.com" || len(req.To) != 2 || req.Content.Subject != "[CRITICAL] Triggered: Disk full" {
		t.Fatalf("request = %+v, %v", req, err)
	}
}
