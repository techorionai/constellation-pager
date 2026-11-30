package httpapi

import (
	"context"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/apimap"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

// invalidIntake writes the invalid audit entry of an intake that the server
// cannot read, and returns the 400 error.
func (s *Server) invalidIntake(ctx context.Context) error {
	if p, err := principal(ctx); err == nil && s.d.AuditInvalid != nil {
		s.d.AuditInvalid(ctx, p, commands.ActionAlertCreate, "", "", CodeInvalidRequest)
	}
	return apperrors.NewBadRequest(CodeInvalidRequest, "The request is not valid.")
}

// AlertsCreate implements gen.StrictServerInterface.
func (s *Server) AlertsCreate(ctx context.Context, req gen.AlertsCreateRequestObject) (gen.AlertsCreateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, s.invalidIntake(ctx)
	}
	b := req.Body
	in := domain.Intake{Action: string(b.Action), DedupKey: b.DedupKey, Details: b.Details}
	if b.Severity != nil {
		in.Severity = domain.Severity(*b.Severity)
	}
	if b.Summary != nil {
		in.Summary = *b.Summary
	}
	if b.Labels != nil {
		in.Labels = map[string]string(*b.Labels)
	}
	if b.Resource != nil {
		in.Resource = &domain.Resource{App: b.Resource.App, Type: b.Resource.Type, ID: b.Resource.Id}
	}
	res, err := s.d.Intake.Execute(ctx, commands.Intake{Principal: p, Input: in})
	if err != nil {
		return nil, err
	}
	body := gen.AlertIntakeResult{Outcome: gen.AlertIntakeOutcome(res.Outcome)}
	if res.AlertID != "" {
		id, err := apimap.ParseID(res.AlertID)
		if err != nil {
			return nil, err
		}
		body.AlertId = &id
	}
	if res.Outcome == commands.OutcomeCreated {
		return gen.AlertsCreate201JSONResponse{
			Body: body, Headers: gen.AlertsCreate201ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
		}, nil
	}
	return gen.AlertsCreate200JSONResponse{
		Body: body, Headers: gen.AlertsCreate200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertsList implements gen.StrictServerInterface.
func (s *Server) AlertsList(ctx context.Context, req gen.AlertsListRequestObject) (gen.AlertsListResponseObject, error) {
	q := queries.ListAlerts{From: req.Params.From, To: req.Params.To}
	if req.Params.Status != nil {
		for _, v := range *req.Params.Status {
			q.Statuses = append(q.Statuses, string(v))
		}
	}
	if req.Params.Severity != nil {
		for _, v := range *req.Params.Severity {
			q.Severities = append(q.Severities, string(v))
		}
	}
	if req.Params.OriginKind != nil {
		q.OriginKind = string(*req.Params.OriginKind)
	}
	if req.Params.SourceId != nil {
		q.SourceID = req.Params.SourceId.String()
	}
	if req.Params.App != nil {
		q.App = *req.Params.App
	}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	res, err := s.d.ListAlerts.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.Alert, 0, len(res.Items))
	for _, a := range res.Items {
		item, err := apimap.Alert(a)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.AlertPage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.AlertsList200JSONResponse{
		Body:    page,
		Headers: gen.AlertsList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertsGet implements gen.StrictServerInterface.
func (s *Server) AlertsGet(ctx context.Context, req gen.AlertsGetRequestObject) (gen.AlertsGetResponseObject, error) {
	a, err := s.d.GetAlert.Execute(ctx, queries.GetAlert{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Alert(a)
	if err != nil {
		return nil, err
	}
	return gen.AlertsGet200JSONResponse{
		Body:    body,
		Headers: gen.AlertsGet200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertsAcknowledge implements gen.StrictServerInterface.
func (s *Server) AlertsAcknowledge(ctx context.Context, req gen.AlertsAcknowledgeRequestObject) (gen.AlertsAcknowledgeResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.d.AcknowledgeAlert.Execute(ctx, commands.AcknowledgeAlert{ID: req.Id.String(), Principal: p})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Alert(a)
	if err != nil {
		return nil, err
	}
	return gen.AlertsAcknowledge200JSONResponse{
		Body:    body,
		Headers: gen.AlertsAcknowledge200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertsResolve implements gen.StrictServerInterface.
func (s *Server) AlertsResolve(ctx context.Context, req gen.AlertsResolveRequestObject) (gen.AlertsResolveResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.d.ResolveAlert.Execute(ctx, commands.ResolveAlert{ID: req.Id.String(), Principal: p})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Alert(a)
	if err != nil {
		return nil, err
	}
	return gen.AlertsResolve200JSONResponse{
		Body:    body,
		Headers: gen.AlertsResolve200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertActivitiesList implements gen.StrictServerInterface.
func (s *Server) AlertActivitiesList(ctx context.Context, req gen.AlertActivitiesListRequestObject) (gen.AlertActivitiesListResponseObject, error) {
	q := queries.ListActivities{AlertID: req.Id.String()}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	res, err := s.d.ListActivities.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.AlertActivity, 0, len(res.Items))
	for _, a := range res.Items {
		item, err := apimap.Activity(a)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.AlertActivityPage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.AlertActivitiesList200JSONResponse{
		Body:    page,
		Headers: gen.AlertActivitiesList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// The alert source operations and the Grafana intake come with
// techorionai/constellation-pager#2. They return 501 until then (decision D14).

// AlertSourcesList implements gen.StrictServerInterface.
func (s *Server) AlertSourcesList(context.Context, gen.AlertSourcesListRequestObject) (gen.AlertSourcesListResponseObject, error) {
	return nil, notImplemented()
}

// AlertSourcesCreate implements gen.StrictServerInterface.
func (s *Server) AlertSourcesCreate(context.Context, gen.AlertSourcesCreateRequestObject) (gen.AlertSourcesCreateResponseObject, error) {
	return nil, notImplemented()
}

// AlertSourcesDelete implements gen.StrictServerInterface.
func (s *Server) AlertSourcesDelete(context.Context, gen.AlertSourcesDeleteRequestObject) (gen.AlertSourcesDeleteResponseObject, error) {
	return nil, notImplemented()
}

// AlertSourcesGet implements gen.StrictServerInterface.
func (s *Server) AlertSourcesGet(context.Context, gen.AlertSourcesGetRequestObject) (gen.AlertSourcesGetResponseObject, error) {
	return nil, notImplemented()
}

// AlertSourcesUpdate implements gen.StrictServerInterface.
func (s *Server) AlertSourcesUpdate(context.Context, gen.AlertSourcesUpdateRequestObject) (gen.AlertSourcesUpdateResponseObject, error) {
	return nil, notImplemented()
}

// AlertSourcesRotateToken implements gen.StrictServerInterface.
func (s *Server) AlertSourcesRotateToken(context.Context, gen.AlertSourcesRotateTokenRequestObject) (gen.AlertSourcesRotateTokenResponseObject, error) {
	return nil, notImplemented()
}

// GrafanaIntakeReceive implements gen.StrictServerInterface.
func (s *Server) GrafanaIntakeReceive(context.Context, gen.GrafanaIntakeReceiveRequestObject) (gen.GrafanaIntakeReceiveResponseObject, error) {
	return nil, notImplemented()
}
