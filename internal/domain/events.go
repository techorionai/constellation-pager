package domain

// The event types that the pager consumes (plan 002 D9).
const (
	EventWebhookEndpointDisabled = "events.webhook_endpoint.disabled"
	EventWebhookEndpointEnabled  = "events.webhook_endpoint.enabled"
	EventWebhookEndpointDeleted  = "events.webhook_endpoint.deleted"
)

// The values of the field reason of the event disabled.
const (
	DisabledByAdmin   = "admin"
	DisabledFailing   = "failing"
	DisabledGone      = "gone"
	eventsApp         = "events"
	webhookEndpoint   = "webhook_endpoint"
	endpointDedupBase = "webhook_endpoint:"
)

// The fixed summaries of the alerts for a disabled webhook endpoint. The event
// has no URL, so the text is fixed.
const (
	SummaryEndpointFailing = "A webhook endpoint was disabled after repeated delivery failures."
	SummaryEndpointGone    = "A webhook endpoint was disabled because the receiver answered 410 Gone."
)

// EventAction is what an event does to the alerts.
type EventAction int

// The actions of an event.
const (
	// EventNone means that the event changes no alert.
	EventNone EventAction = iota
	// EventTrigger means that the event triggers an alert.
	EventTrigger
	// EventResolve means that the event resolves the alert of its key.
	EventResolve
)

// EventAlert is the result of the mapping of an event.
type EventAlert struct {
	Action EventAction
	// Intake has the dedup key for each action, and the full alert for a trigger.
	Intake Intake
}

// MapEvent maps an event of the events service to an alert action (plan 002
// D9). The endpoint ID is the ID of the data of the event. An event with a type
// that the pager does not use gives EventNone. A disabled event with the reason
// admin gives EventNone. An enabled or deleted event is a resolve of the key.
func MapEvent(eventType, endpointID, reason string) EventAlert {
	if endpointID == "" {
		return EventAlert{}
	}
	key := endpointDedupBase + endpointID
	switch eventType {
	case EventWebhookEndpointDisabled:
		var summary string
		switch reason {
		case DisabledFailing:
			summary = SummaryEndpointFailing
		case DisabledGone:
			summary = SummaryEndpointGone
		default:
			return EventAlert{}
		}
		return EventAlert{Action: EventTrigger, Intake: Intake{
			Action: ActionTrigger, DedupKey: key, Severity: SeverityWarning, Summary: summary,
			Labels:   map[string]string{},
			Resource: &Resource{App: eventsApp, Type: webhookEndpoint, ID: endpointID},
		}}
	case EventWebhookEndpointEnabled, EventWebhookEndpointDeleted:
		return EventAlert{Action: EventResolve, Intake: Intake{Action: ActionResolve, DedupKey: key}}
	}
	return EventAlert{}
}

// ConsumedEvent tells whether the pager reads the event type.
func ConsumedEvent(eventType string) bool {
	switch eventType {
	case EventWebhookEndpointDisabled, EventWebhookEndpointEnabled, EventWebhookEndpointDeleted:
		return true
	}
	return false
}

// ValidEndpointID tells whether id can be the ID of a webhook endpoint in a dedup
// key and in a resource.
func ValidEndpointID(id string) bool {
	return len(id) >= 1 && len(id) <= MaxResourceIDLen && resourceIDPattern.MatchString(id)
}
