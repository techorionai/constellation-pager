package domain_test

import (
	"testing"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// U6 (plan 002): the mapping of the events of the events service.
func TestU6_EventMapping(t *testing.T) {
	for _, tc := range []struct {
		name, typ, reason string
		want              domain.EventAction
		summary           string
	}{
		{"disabled failing", domain.EventWebhookEndpointDisabled, "failing", domain.EventTrigger, domain.SummaryEndpointFailing},
		{"disabled gone", domain.EventWebhookEndpointDisabled, "gone", domain.EventTrigger, domain.SummaryEndpointGone},
		{"disabled admin", domain.EventWebhookEndpointDisabled, "admin", domain.EventNone, ""},
		{"enabled", domain.EventWebhookEndpointEnabled, "", domain.EventResolve, ""},
		{"deleted", domain.EventWebhookEndpointDeleted, "", domain.EventResolve, ""},
		{"created", "events.webhook_endpoint.created", "", domain.EventNone, ""},
	} {
		got := domain.MapEvent(tc.typ, "ep-1", tc.reason)
		if got.Action != tc.want {
			t.Errorf("%s: action = %v, want %v", tc.name, got.Action, tc.want)
			continue
		}
		switch tc.want {
		case domain.EventTrigger:
			in := got.Intake
			if in.DedupKey != "webhook_endpoint:ep-1" || in.Severity != domain.SeverityWarning || in.Summary != tc.summary ||
				in.Resource == nil || *in.Resource != (domain.Resource{App: "events", Type: "webhook_endpoint", ID: "ep-1"}) {
				t.Errorf("%s: intake = %+v", tc.name, in)
			}
			if v := in.Validate(); v != nil {
				t.Errorf("%s: the intake is not valid: %+v", tc.name, v)
			}
		case domain.EventResolve:
			if got.Intake.DedupKey != "webhook_endpoint:ep-1" || got.Intake.Action != domain.ActionResolve {
				t.Errorf("%s: intake = %+v", tc.name, got.Intake)
			}
		}
	}
	if !domain.ConsumedEvent(domain.EventWebhookEndpointDisabled) || domain.ConsumedEvent("events.webhook_endpoint.created") {
		t.Error("ConsumedEvent gives a wrong answer")
	}
	for _, id := range []string{"", "a b", "a/b"} {
		if domain.ValidEndpointID(id) {
			t.Errorf("endpoint ID %q is valid", id)
		}
	}
	if !domain.ValidEndpointID("0194f9a2-7c1e-7a55-b6a4-0123456789ab") {
		t.Error("a UUID is not a valid endpoint ID")
	}
}
