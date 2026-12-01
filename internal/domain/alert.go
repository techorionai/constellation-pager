// Package domain holds the alert model and its rules. It imports the standard
// library only.
package domain

import (
	"errors"
	"time"
)

// OriginKind is the kind of the origin of an alert.
type OriginKind string

// The origin kinds of the contract.
const (
	OriginGrafana       OriginKind = "grafana"
	OriginService       OriginKind = "service"
	OriginPlatformEvent OriginKind = "platform_event"
)

// Valid tells whether k is a known origin kind.
func (k OriginKind) Valid() bool {
	return k == OriginGrafana || k == OriginService || k == OriginPlatformEvent
}

// Severity is the severity of an alert.
type Severity string

// The severities of the contract.
const (
	SeverityCritical Severity = "critical"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// Valid tells whether s is a known severity.
func (s Severity) Valid() bool {
	return s == SeverityCritical || s == SeverityWarning || s == SeverityInfo
}

// Status is the status of an alert.
type Status string

// The statuses of the contract.
const (
	StatusTriggered    Status = "triggered"
	StatusAcknowledged Status = "acknowledged"
	StatusResolved     Status = "resolved"
)

// Valid tells whether s is a known status.
func (s Status) Valid() bool {
	return s == StatusTriggered || s == StatusAcknowledged || s == StatusResolved
}

// ActivityKind is the kind of an activity of an alert.
type ActivityKind string

// The activity kinds of this release.
const (
	ActivityTriggered    ActivityKind = "triggered"
	ActivityAcknowledged ActivityKind = "acknowledged"
	ActivityResolved     ActivityKind = "resolved"
	// ActivityNotificationSent and ActivityNotificationFailed have no actor, a
	// notification ID, and a channel ID.
	ActivityNotificationSent   ActivityKind = "notification_sent"
	ActivityNotificationFailed ActivityKind = "notification_failed"
)

// PrincipalRef names the principal that did an action on an alert. Type is the
// principal type of the contract: user, service, agent, or workflow.
type PrincipalRef struct {
	ID   string
	Type string
}

// ResolverKind tells who resolved an alert.
type ResolverKind string

// The resolver kinds of the contract.
const (
	ResolverOrigin    ResolverKind = "origin"
	ResolverPrincipal ResolverKind = "principal"
)

// Resolver tells who resolved an alert. Principal is set for the kind
// principal only.
type Resolver struct {
	Kind      ResolverKind
	Principal *PrincipalRef
}

// Origin is the origin of an alert. SourceID is set for the kind grafana. App is
// set for the kinds service and platform_event.
type Origin struct {
	Kind     OriginKind
	SourceID string
	App      string
}

// Key returns the origin key: service:<app>, grafana:<sourceId>, or
// platform_event:<app>. The origin key and the dedup key make the key of an
// alert.
func (o Origin) Key() string {
	if o.Kind == OriginGrafana {
		return string(o.Kind) + ":" + o.SourceID
	}
	return string(o.Kind) + ":" + o.App
}

// Resource is the resource that an alert is about.
type Resource struct {
	App  string
	Type string
	ID   string
}

// Link is a link that an alert source gave.
type Link struct {
	Kind string
	URL  string
}

// Alert is one deduplicated problem.
type Alert struct {
	ID               string
	Origin           Origin
	DedupKey         string
	Status           Status
	Severity         Severity
	Summary          string
	Details          *string
	Labels           map[string]string
	Links            []Link
	Resource         *Resource
	OccurrenceCount  int
	FirstTriggeredAt time.Time
	LastTriggeredAt  time.Time
	AcknowledgedAt   *time.Time
	AcknowledgedBy   *PrincipalRef
	ResolvedAt       *time.Time
	ResolvedBy       *Resolver
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Activity is one entry in the history of an alert. Actor is nil for an
// activity of an origin.
type Activity struct {
	ID              string
	AlertID         string
	Kind            ActivityKind
	At              time.Time
	Actor           *PrincipalRef
	OccurrenceCount int
	// NotificationID and ChannelID are set for the notification kinds only.
	NotificationID string
	ChannelID      string
}

// ErrAlertResolved means that the alert is resolved and cannot be acknowledged.
var ErrAlertResolved = errors.New("the alert is resolved")

// Acknowledge acknowledges the alert. It returns true if the alert changed.
// An alert that is acknowledged does not change. An alert that is resolved
// gives ErrAlertResolved.
func (a *Alert) Acknowledge(now time.Time, by PrincipalRef) (bool, error) {
	switch a.Status {
	case StatusResolved:
		return false, ErrAlertResolved
	case StatusAcknowledged:
		return false, nil
	}
	t := now
	a.Status = StatusAcknowledged
	a.AcknowledgedAt = &t
	a.AcknowledgedBy = &by
	a.UpdatedAt = now
	return true, nil
}

// Resolve resolves the alert. It returns true if the alert changed. An alert
// that is resolved does not change.
func (a *Alert) Resolve(now time.Time, by Resolver) bool {
	if a.Status == StatusResolved {
		return false
	}
	t := now
	a.Status = StatusResolved
	a.ResolvedAt = &t
	a.ResolvedBy = &by
	a.UpdatedAt = now
	return true
}
