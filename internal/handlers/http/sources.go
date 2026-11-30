package httpapi

import (
	"context"
	"time"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/apimap"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

// invalidSource writes the invalid audit entry of a source change with a body
// that the server cannot read, and returns the 400 error. The generated code
// gives a nil body for a request with no body.
func (s *Server) invalidSource(ctx context.Context, action, targetType, targetID string) error {
	if p, err := principal(ctx); err == nil && s.d.AuditInvalid != nil {
		s.d.AuditInvalid(ctx, p, action, targetType, targetID, CodeInvalidRequest)
	}
	return invalidRequest()
}

// AlertSourcesList implements gen.StrictServerInterface.
func (s *Server) AlertSourcesList(ctx context.Context, req gen.AlertSourcesListRequestObject) (gen.AlertSourcesListResponseObject, error) {
	q := queries.ListSources{}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	res, err := s.d.ListSources.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.AlertSource, 0, len(res.Items))
	for _, src := range res.Items {
		item, err := apimap.Source(src)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.AlertSourcePage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.AlertSourcesList200JSONResponse{
		Body:    page,
		Headers: gen.AlertSourcesList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertSourcesCreate implements gen.StrictServerInterface.
func (s *Server) AlertSourcesCreate(ctx context.Context, req gen.AlertSourcesCreateRequestObject) (gen.AlertSourcesCreateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, s.invalidSource(ctx, commands.ActionSourceCreate, "", "")
	}
	b := req.Body
	in := domain.SourceInput{Name: b.Name, Kind: domain.SourceKind(b.Kind), Description: b.Description}
	if b.DefaultSeverity != nil {
		in.DefaultSeverity = domain.Severity(*b.DefaultSeverity)
	}
	res, err := s.d.CreateSource.Execute(ctx, commands.CreateSource{Principal: p, Input: in})
	if err != nil {
		return nil, err
	}
	body, err := apimap.SourceWithToken(res.Source, res.Token)
	if err != nil {
		return nil, err
	}
	return gen.AlertSourcesCreate201JSONResponse{
		Body:    body,
		Headers: gen.AlertSourcesCreate201ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertSourcesGet implements gen.StrictServerInterface.
func (s *Server) AlertSourcesGet(ctx context.Context, req gen.AlertSourcesGetRequestObject) (gen.AlertSourcesGetResponseObject, error) {
	src, err := s.d.GetSource.Execute(ctx, queries.GetSource{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Source(src)
	if err != nil {
		return nil, err
	}
	return gen.AlertSourcesGet200JSONResponse{
		Body:    body,
		Headers: gen.AlertSourcesGet200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertSourcesUpdate implements gen.StrictServerInterface.
func (s *Server) AlertSourcesUpdate(ctx context.Context, req gen.AlertSourcesUpdateRequestObject) (gen.AlertSourcesUpdateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, s.invalidSource(ctx, commands.ActionSourceUpdate, commands.TargetSource, req.Id.String())
	}
	u := domain.SourceUpdate{Name: req.Body.Name, Description: req.Body.Description}
	if req.Body.DefaultSeverity != nil {
		sev := domain.Severity(*req.Body.DefaultSeverity)
		u.DefaultSeverity = &sev
	}
	src, err := s.d.UpdateSource.Execute(ctx, commands.UpdateSource{Principal: p, ID: req.Id.String(), Update: u})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Source(src)
	if err != nil {
		return nil, err
	}
	return gen.AlertSourcesUpdate200JSONResponse{
		Body:    body,
		Headers: gen.AlertSourcesUpdate200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertSourcesDelete implements gen.StrictServerInterface.
func (s *Server) AlertSourcesDelete(ctx context.Context, req gen.AlertSourcesDeleteRequestObject) (gen.AlertSourcesDeleteResponseObject, error) {
	if _, err := s.d.DeleteSource.Execute(ctx, commands.DeleteSource{ID: req.Id.String()}); err != nil {
		return nil, err
	}
	return gen.AlertSourcesDelete204Response{
		Headers: gen.AlertSourcesDelete204ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// AlertSourcesRotateToken implements gen.StrictServerInterface. The body is
// optional.
func (s *Server) AlertSourcesRotateToken(ctx context.Context, req gen.AlertSourcesRotateTokenRequestObject) (gen.AlertSourcesRotateTokenResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	cmd := commands.RotateSourceToken{Principal: p, ID: req.Id.String()}
	if req.Body != nil && req.Body.GracePeriodSeconds != nil {
		d := time.Duration(*req.Body.GracePeriodSeconds) * time.Second
		cmd.GracePeriod = &d
	}
	res, err := s.d.RotateSourceToken.Execute(ctx, cmd)
	if err != nil {
		return nil, err
	}
	body, err := apimap.SourceWithToken(res.Source, res.Token)
	if err != nil {
		return nil, err
	}
	return gen.AlertSourcesRotateToken200JSONResponse{
		Body:    body,
		Headers: gen.AlertSourcesRotateToken200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}
