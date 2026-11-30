package queries

import (
	"context"
	"errors"
	"time"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/sourcestore"
)

// CodeSourceNotFound is the code of the 404 Problem of an unknown alert source.
const CodeSourceNotFound = "alert_source_not_found"

func mapSourceStoreError(err error) error {
	if errors.Is(err, sourcestore.ErrUnavailable) {
		return apperrors.NewUnavailable()
	}
	return err
}

// GetSource reads one alert source.
type GetSource struct {
	// ID is the ID of the source, in lower case text form.
	ID string
}

// GetSourceHandler runs GetSource.
type GetSourceHandler struct{ store sourcestore.Store }

// NewGetSource makes the handler.
func NewGetSource(s sourcestore.Store) *GetSourceHandler { return &GetSourceHandler{store: s} }

// Execute returns the source, or a 404 error. The source has no token.
func (h *GetSourceHandler) Execute(ctx context.Context, q GetSource) (domain.AlertSource, error) {
	s, err := h.store.Get(ctx, q.ID)
	switch {
	case errors.Is(err, sourcestore.ErrNotFound):
		return domain.AlertSource{}, apperrors.NewNotFound(CodeSourceNotFound, "The alert source does not exist.")
	case err != nil:
		return domain.AlertSource{}, mapSourceStoreError(err)
	}
	return s, nil
}

// ListSources reads a page of alert sources, newest first.
type ListSources struct {
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListSourcesResult is a page of alert sources.
type ListSourcesResult struct {
	Items         []domain.AlertSource
	NextPageToken string
}

// ListSourcesHandler runs ListSources.
type ListSourcesHandler struct{ store sourcestore.Store }

// NewListSources makes the handler.
func NewListSources(s sourcestore.Store) *ListSourcesHandler { return &ListSourcesHandler{store: s} }

// Execute returns a page. A page size or a token that is not valid gives a 400
// error.
func (h *ListSourcesHandler) Execute(ctx context.Context, q ListSources) (ListSourcesResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListSourcesResult{}, err
	}
	var cur *sourcestore.Cursor
	if q.PageToken != "" {
		p, err := decodePageToken(OpSourcesList, filters{}, q.PageToken)
		if err != nil {
			return ListSourcesResult{}, apperrors.NewBadRequest(CodeInvalidPageToken, "The page token is not valid.")
		}
		cur = &sourcestore.Cursor{At: p.At, ID: p.ID}
	}
	items, err := h.store.List(ctx, cur, size+1)
	if err != nil {
		return ListSourcesResult{}, mapSourceStoreError(err)
	}
	var next string
	if len(items) > size {
		items = items[:size]
		last := items[len(items)-1]
		next = encodePageToken(OpSourcesList, filters{}, position{At: last.CreatedAt, ID: last.ID})
	}
	return ListSourcesResult{Items: items, NextPageToken: next}, nil
}

// Reasons of a refused intake token. They are the reasons of the metric and of
// the security log.
const (
	ReasonUnknown   = "unknown"
	ReasonExpired   = "expired"
	ReasonWrongKind = "wrong_kind"
)

// IntakeTokenError is the error of an intake token that the service refuses. Its
// text has the reason only and never the token. SourceID is set when the token
// found a source (the reasons expired and wrong_kind).
type IntakeTokenError struct {
	Reason   string
	SourceID string
}

// Error returns the reason.
func (e *IntakeTokenError) Error() string { return "the intake token is not valid: " + e.Reason }

// AsIntakeTokenError returns the IntakeTokenError in the chain.
func AsIntakeTokenError(err error) (*IntakeTokenError, bool) {
	var te *IntakeTokenError
	if errors.As(err, &te) {
		return te, true
	}
	return nil, false
}

// VerifyIntakeToken is the query that finds the alert source of an intake token.
type VerifyIntakeToken struct {
	// Token is the token from the Authorization header.
	Token string
	// Kind is the kind of the intake route.
	Kind domain.SourceKind
}

// IntakeSource is the alert source that a token selected.
type IntakeSource struct {
	ID              string
	DefaultSeverity domain.Severity
	// Token is "current" or "previous".
	Token string
}

// VerifyIntakeTokenHandler runs VerifyIntakeToken.
type VerifyIntakeTokenHandler struct {
	store sourcestore.Store
	now   func() time.Time
}

// NewVerifyIntakeToken makes the handler. A nil clock means time.Now.
func NewVerifyIntakeToken(s sourcestore.Store, now func() time.Time) *VerifyIntakeTokenHandler {
	if now == nil {
		now = time.Now
	}
	return &VerifyIntakeTokenHandler{store: s, now: now}
}

// Execute finds the source of the token. A token with a wrong form, with an
// unknown hash, of a source of another kind, or a previous token after its end
// gives an IntakeTokenError. The lookup uses the hash of the token. The attacker
// does not control the stored hash, so a compare in constant time is not needed.
func (h *VerifyIntakeTokenHandler) Execute(ctx context.Context, q VerifyIntakeToken) (IntakeSource, error) {
	if !domain.ValidToken(q.Token) {
		return IntakeSource{}, &IntakeTokenError{Reason: ReasonUnknown}
	}
	m, err := h.store.FindByToken(ctx, domain.HashToken(q.Token))
	switch {
	case errors.Is(err, sourcestore.ErrNotFound):
		return IntakeSource{}, &IntakeTokenError{Reason: ReasonUnknown}
	case err != nil:
		return IntakeSource{}, mapSourceStoreError(err)
	}
	if m.Which == sourcestore.TokenPrevious && (m.PreviousExpiresAt == nil || !h.now().Before(*m.PreviousExpiresAt)) {
		return IntakeSource{}, &IntakeTokenError{Reason: ReasonExpired, SourceID: m.SourceID}
	}
	if m.Kind != q.Kind {
		return IntakeSource{}, &IntakeTokenError{Reason: ReasonWrongKind, SourceID: m.SourceID}
	}
	return IntakeSource{ID: m.SourceID, DefaultSeverity: m.DefaultSeverity, Token: string(m.Which)}, nil
}
