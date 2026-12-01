// Package apimap maps domain values to the types of the contract.
package apimap

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

func parseID(kind, id string) (uuid.UUID, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("the ID of a %s is not a UUID: %w", kind, err)
	}
	return u, nil
}

// ParseID parses the ID of an alert.
func ParseID(id string) (uuid.UUID, error) { return parseID("alert", id) }

func principal(p *domain.PrincipalRef) *gen.AlertPrincipal {
	if p == nil {
		return nil
	}
	return &gen.AlertPrincipal{PrincipalId: p.ID, PrincipalType: gen.PrincipalType(p.Type)}
}

// Alert maps an alert to the type of the contract. It returns an error if an ID
// is not a UUID.
func Alert(a domain.Alert) (gen.Alert, error) {
	id, err := parseID("alert", a.ID)
	if err != nil {
		return gen.Alert{}, err
	}
	origin := gen.AlertOrigin{Kind: gen.OriginKind(a.Origin.Kind)}
	if a.Origin.SourceID != "" {
		sid, err := parseID("alert source", a.Origin.SourceID)
		if err != nil {
			return gen.Alert{}, err
		}
		origin.SourceId = &sid
	}
	if a.Origin.App != "" {
		app := a.Origin.App
		origin.App = &app
	}
	labels := make(gen.AlertLabels, len(a.Labels))
	for k, v := range a.Labels {
		labels[k] = v
	}
	links := make([]gen.AlertLink, 0, len(a.Links))
	for _, l := range a.Links {
		links = append(links, gen.AlertLink{Kind: gen.AlertLinkKind(l.Kind), Url: l.URL})
	}
	out := gen.Alert{
		Id: id, Origin: origin, DedupKey: a.DedupKey, Status: gen.AlertStatus(a.Status), Severity: gen.AlertSeverity(a.Severity),
		Summary: a.Summary, Details: a.Details, Labels: labels, Links: links,
		OccurrenceCount:  int32(a.OccurrenceCount), //nolint:gosec // The count is a small number.
		FirstTriggeredAt: a.FirstTriggeredAt, LastTriggeredAt: a.LastTriggeredAt,
		AcknowledgedAt: a.AcknowledgedAt, AcknowledgedBy: principal(a.AcknowledgedBy), ResolvedAt: a.ResolvedAt,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}
	if a.Resource != nil {
		out.Resource = &gen.AlertResource{App: a.Resource.App, Type: a.Resource.Type, Id: a.Resource.ID}
	}
	if r := a.ResolvedBy; r != nil {
		res := gen.AlertResolver{Kind: gen.ResolverKind(r.Kind)}
		if r.Principal != nil {
			pid, pt := r.Principal.ID, gen.PrincipalType(r.Principal.Type)
			res.PrincipalId, res.PrincipalType = &pid, &pt
		}
		out.ResolvedBy = &res
	}
	return out, nil
}

// Activity maps an activity to the type of the contract.
func Activity(a domain.Activity) (gen.AlertActivity, error) {
	id, err := parseID("activity", a.ID)
	if err != nil {
		return gen.AlertActivity{}, err
	}
	alertID, err := parseID("alert", a.AlertID)
	if err != nil {
		return gen.AlertActivity{}, err
	}
	count := int32(a.OccurrenceCount) //nolint:gosec // The count is a small number.
	out := gen.AlertActivity{
		Id: id, AlertId: alertID, Kind: gen.AlertActivityKind(a.Kind), At: a.At, Actor: principal(a.Actor), OccurrenceCount: &count,
	}
	if a.NotificationID != "" {
		nid, err := parseID("notification", a.NotificationID)
		if err != nil {
			return gen.AlertActivity{}, err
		}
		out.NotificationId = &nid
	}
	if a.ChannelID != "" {
		cid, err := parseID("notification channel", a.ChannelID)
		if err != nil {
			return gen.AlertActivity{}, err
		}
		out.ChannelId = &cid
	}
	return out, nil
}

// Source maps an alert source to the type of the contract. It returns an error
// if the ID is not a UUID.
func Source(s domain.AlertSource) (gen.AlertSource, error) {
	id, err := parseID("alert source", s.ID)
	if err != nil {
		return gen.AlertSource{}, err
	}
	return gen.AlertSource{
		Id: id, Name: s.Name, Kind: gen.AlertSourceKind(s.Kind), Description: s.Description,
		DefaultSeverity: gen.AlertSeverity(s.DefaultSeverity), TokenHint: s.TokenHint,
		PreviousTokenExpiresAt: s.PreviousTokenExpiresAt, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}, nil
}

// SourceWithToken maps an alert source and its token to the type of the
// contract.
func SourceWithToken(s domain.AlertSource, token string) (gen.AlertSourceWithToken, error) {
	src, err := Source(s)
	if err != nil {
		return gen.AlertSourceWithToken{}, err
	}
	return gen.AlertSourceWithToken{Source: src, Token: token}, nil
}

// Channel maps a notification channel to the type of the contract. It has no
// webhook URL and no secret. It returns an error if the ID is not a UUID.
func Channel(c domain.Channel) (gen.NotificationChannel, error) {
	id, err := parseID("notification channel", c.ID)
	if err != nil {
		return gen.NotificationChannel{}, err
	}
	notifyOn := make([]gen.ChannelNotifyOn, 0, len(c.NotifyOn))
	for _, t := range c.NotifyOn {
		notifyOn = append(notifyOn, gen.ChannelNotifyOn(t))
	}
	out := gen.NotificationChannel{
		Id: id, Name: c.Name, Kind: gen.ChannelKind(c.Kind), Enabled: c.Enabled, MinSeverity: gen.AlertSeverity(c.MinSeverity),
		NotifyOn: notifyOn, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
	if c.DisabledReason != "" {
		r := gen.ChannelDisabledReason(c.DisabledReason)
		out.DisabledReason = &r
	}
	if c.Kind == domain.ChannelEmail {
		addr := append([]string{}, c.Addresses...)
		out.Addresses = &addr
	}
	if c.Format != "" {
		f := gen.WebhookFormat(c.Format)
		out.Format = &f
	}
	if c.URLHost != "" {
		h := c.URLHost
		out.UrlHost = &h
	}
	return out, nil
}

// ChannelWithSecret maps a channel and its signing secret. An empty secret is not
// in the result.
func ChannelWithSecret(c domain.Channel, secret string) (gen.NotificationChannelWithSecret, error) {
	ch, err := Channel(c)
	if err != nil {
		return gen.NotificationChannelWithSecret{}, err
	}
	out := gen.NotificationChannelWithSecret{Channel: ch}
	if secret != "" {
		out.SigningSecret = &secret
	}
	return out, nil
}

// Notification maps a notification to the type of the contract.
func Notification(n domain.Notification) (gen.Notification, error) {
	id, err := parseID("notification", n.ID)
	if err != nil {
		return gen.Notification{}, err
	}
	cid, err := parseID("notification channel", n.ChannelID)
	if err != nil {
		return gen.Notification{}, err
	}
	out := gen.Notification{
		Id: id, ChannelId: cid, Trigger: gen.NotificationTrigger(n.Trigger), Status: gen.NotificationStatus(n.Status),
		Attempts:  int32(n.Attempts), //nolint:gosec // The count is a small number.
		CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, SentAt: n.SentAt,
	}
	if n.AlertID != "" {
		aid, err := parseID("alert", n.AlertID)
		if err != nil {
			return gen.Notification{}, err
		}
		out.AlertId = &aid
	}
	if n.FailureCode != "" {
		f := gen.NotificationFailureCode(n.FailureCode)
		out.FailureCode = &f
	}
	if n.LastErrorKind != "" {
		k := n.LastErrorKind
		out.LastErrorKind = &k
	}
	return out, nil
}
