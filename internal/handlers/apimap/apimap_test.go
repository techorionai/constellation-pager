package apimap_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/apimap"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

func alert() domain.Alert {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	details := "details"
	user := &domain.PrincipalRef{ID: "u-1", Type: "user"}
	return domain.Alert{
		ID: "11111111-1111-4111-8111-111111111111", Origin: domain.Origin{Kind: domain.OriginGrafana, SourceID: "22222222-2222-4222-8222-222222222222"},
		DedupKey: "k", Status: domain.StatusResolved, Severity: domain.SeverityCritical, Summary: "Disk full", Details: &details,
		Labels: map[string]string{"host": "h1"}, Links: []domain.Link{{Kind: "runbook", URL: "https://wiki.example.com/x"}},
		Resource: &domain.Resource{App: "billing", Type: "invoice", ID: "i-1"}, OccurrenceCount: 2,
		FirstTriggeredAt: at, LastTriggeredAt: at, AcknowledgedAt: &at, AcknowledgedBy: user, ResolvedAt: &at,
		ResolvedBy: &domain.Resolver{Kind: domain.ResolverPrincipal, Principal: user}, CreatedAt: at, UpdatedAt: at,
	}
}

func strict(t *testing.T, raw []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("body %s does not fit the contract: %v", raw, err)
	}
}

// U15 (plan 003): the generic body for a trigger has the type, the alert, and the
// send time, and the alert is the Alert model of the contract. A test body has no
// alert.
func TestU15_GenericBody(t *testing.T) {
	a := alert()
	at := a.CreatedAt
	raw, err := domain.Message{NotificationID: "n-1", Trigger: domain.TriggerResolved, Alert: &a, SentAt: at}.GenericBody()
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Type   gen.NotificationTrigger `json:"type"`
		Alert  *gen.Alert              `json:"alert"`
		SentAt time.Time               `json:"sentAt"`
	}
	strict(t, raw, &body)
	if body.Type != "resolved" || body.Alert == nil || body.SentAt.IsZero() {
		t.Fatalf("body = %+v", body)
	}
	// The alert of the body is the alert of the API.
	api, err := apimap.Alert(a)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(api)
	var got, exp map[string]any
	embedded, _ := json.Marshal(body.Alert)
	_ = json.Unmarshal(embedded, &got)
	_ = json.Unmarshal(want, &exp)
	for k := range exp {
		if _, ok := got[k]; !ok {
			t.Errorf("the alert of the body has no field %s", k)
		}
	}

	raw, err = domain.Message{NotificationID: "n-2", Trigger: domain.TriggerTest, ChannelName: "c", SentAt: at}.GenericBody()
	if err != nil {
		t.Fatal(err)
	}
	body.Alert = nil
	strict(t, raw, &body)
	if body.Type != "test" || body.Alert != nil {
		t.Fatalf("test body = %s", raw)
	}
}

// A channel response has the host of the URL and no URL, no secret.
func TestChannelHasNoSecretData(t *testing.T) {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	c := domain.Channel{
		ID: "11111111-1111-4111-8111-111111111111", Name: "slack", Kind: domain.ChannelWebhook, Enabled: true, MinSeverity: domain.SeverityWarning,
		NotifyOn: domain.AllNotifyOn(), Format: domain.FormatSlack, URLHost: "hooks.slack.com", CreatedAt: at, UpdatedAt: at,
	}
	out, err := apimap.ChannelWithSecret(c, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	s := string(raw)
	if !strings.Contains(s, `"urlHost":"hooks.slack.com"`) || strings.Contains(s, "signingSecret") || strings.Contains(s, "addresses") || strings.Contains(s, "url\"") {
		t.Fatalf("channel = %s", s)
	}
}
