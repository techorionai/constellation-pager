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
	return gen.AlertActivity{
		Id: id, AlertId: alertID, Kind: gen.AlertActivityKind(a.Kind), At: a.At, Actor: principal(a.Actor), OccurrenceCount: &count,
	}, nil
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
