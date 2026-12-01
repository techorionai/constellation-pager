package webhookout_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/egress"
	"github.com/techorionai/constellation-platform-go/webhook"

	"github.com/techorionai/constellation-pager/internal/adapters/webhookout"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/notifier"
)

// U8 (plan 003): the result map of a webhook send.
func TestU8_ResultMap(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	h30 := http.Header{"Retry-After": {"30"}}
	cases := []struct {
		name   string
		status int
		header http.Header
		err    error
		want   domain.SendOutcome
		kind   string
		after  time.Duration
	}{
		{"200", 200, nil, nil, domain.OutcomeSent, "", 0},
		{"400", 400, nil, nil, domain.OutcomePermanent, "http_400", 0},
		{"401", 401, nil, nil, domain.OutcomePermanent, "http_401", 0},
		{"403", 403, nil, nil, domain.OutcomePermanent, "http_403", 0},
		{"404", 404, nil, nil, domain.OutcomePermanent, "http_404", 0},
		{"408", 408, nil, nil, domain.OutcomeRetry, "http_408", 0},
		{"410", 410, nil, nil, domain.OutcomeGone, "http_410", 0},
		{"429", 429, h30, nil, domain.OutcomeRetry, "http_429", 30 * time.Second},
		{"500", 500, nil, nil, domain.OutcomeRetry, "http_500", 0},
		{"302", 302, nil, nil, domain.OutcomeRetry, "http_302", 0},
		{"timeout", 0, nil, context.DeadlineExceeded, domain.OutcomeRetry, "timeout", 0},
		{"address refused", 0, nil, egress.ErrAddressRefused, domain.OutcomePermanent, "address_refused", 0},
		{"canceled", 0, nil, context.Canceled, domain.OutcomeCanceled, "", 0},
	}
	for _, tc := range cases {
		got := webhookout.Map(tc.status, tc.header, tc.err, now)
		if got.Outcome != tc.want || got.ErrorKind != tc.kind || got.RetryAfter != tc.after {
			t.Errorf("%s: result = %+v, want %s %q %s", tc.name, got, tc.want, tc.kind, tc.after)
		}
	}
}

func message() domain.Message {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	a := domain.Alert{
		ID: "11111111-1111-4111-8111-111111111111", Origin: domain.Origin{Kind: domain.OriginService, App: "billing"}, DedupKey: "k",
		Status: domain.StatusTriggered, Severity: domain.SeverityCritical, Summary: "Disk full", OccurrenceCount: 1,
		FirstTriggeredAt: at, LastTriggeredAt: at, CreatedAt: at, UpdatedAt: at,
	}
	return domain.Message{NotificationID: "22222222-2222-4222-8222-222222222222", Trigger: domain.TriggerTriggered, Alert: &a, ChannelName: "c", SentAt: at}
}

// The second check of the URL at the start of the send: a refused address and a
// clear-text URL give a permanent result after no request (plan 003 D10).
func TestSendChecksURLAgain(t *testing.T) {
	s := webhookout.New(webhookout.Config{Timeout: time.Second})
	defer s.Close()
	for url, kind := range map[string]string{
		"https://localhost:1/x":      domain.KindAddressRefused,
		"https://169.254.169.254/x":  domain.KindAddressRefused,
		"http://example.com/x":       domain.KindURLRefused,
		"https://user:pw@e.example/": domain.KindURLRefused,
	} {
		res := s.Send(context.Background(), notifier.Request{
			Channel: domain.Channel{Format: domain.FormatSlack}, Message: message(), URL: url,
		})
		if res.Outcome != domain.OutcomePermanent || res.ErrorKind != kind {
			t.Errorf("%s: result = %+v, want permanent %s", url, res, kind)
		}
	}
}

// A real request: the sender posts the Slack body, and signs the generic body with
// both secrets in the grace period.
func TestSendSignsGenericBody(t *testing.T) {
	var gotBody []byte
	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotHeader = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	policy := egress.Policy{Allowed: nil, AllowPrivate: true}
	// The loopback address needs the allow list.
	policy.Allowed = append(policy.Allowed, mustPrefix(t, "127.0.0.0/8"))
	s := webhookout.New(webhookout.Config{Policy: policy, AllowHTTP: true, Timeout: 5 * time.Second})
	defer s.Close()
	cur, prev := webhook.GenerateSecret(), webhook.GenerateSecret()
	res := s.Send(context.Background(), notifier.Request{
		Channel: domain.Channel{Format: domain.FormatGeneric}, Message: message(), URL: srv.URL + "/hook", Secrets: []string{cur, prev},
	})
	if res.Outcome != domain.OutcomeSent {
		t.Fatalf("result = %+v", res)
	}
	for _, raw := range []string{cur, prev} {
		sec, err := webhook.ParseSecret(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := webhook.Verify(gotHeader, gotBody, message().SentAt, 0, sec); err != nil {
			t.Errorf("the signature does not verify with a secret: %v", err)
		}
	}
	if !strings.Contains(string(gotBody), `"type":"triggered"`) || gotHeader.Get("Content-Type") != "application/json" {
		t.Errorf("body = %s, header = %v", gotBody, gotHeader)
	}
	if gotHeader.Get(webhook.HeaderID) != message().NotificationID {
		t.Errorf("webhook-id = %q", gotHeader.Get(webhook.HeaderID))
	}

}

func mustPrefix(t *testing.T, s string) netip.Prefix {
	t.Helper()
	p, err := netip.ParsePrefix(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
