package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/transaction"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/sourcestore"
)

// Codes of the Problem of an alert source operation.
const (
	CodeSourceNotFound  = "alert_source_not_found"
	CodeSourceNameTaken = "alert_source_name_taken"
	// CodeSourceTokenInUse is the code of a token that another source has.
	CodeSourceTokenInUse = "alert_source_token_in_use"
	CodeEmptyUpdate      = "empty_update"
)

// SourceDeps are the dependencies of the alert source commands.
type SourceDeps struct {
	Base
	Store sourcestore.Store
	// NewToken makes an intake token. A nil value means domain.NewToken.
	NewToken func() (string, error)
}

func (d *SourceDeps) check() error {
	if d.Store == nil {
		return errors.New("make the alert source command: the store is required")
	}
	if d.NewToken == nil {
		d.NewToken = domain.NewToken
	}
	return d.Base.check()
}

func (d SourceDeps) failure(ctx context.Context, err error) error {
	return d.Base.failure(ctx, "alert source", err, errors.Is(err, sourcestore.ErrUnavailable) || d.Store.Unavailable(err))
}

// mapSourceError maps the errors of the store that all commands share.
func mapSourceError(err error) error {
	switch {
	case errors.Is(err, sourcestore.ErrNotFound):
		return apperrors.NewNotFound(CodeSourceNotFound, "The alert source does not exist.")
	case errors.Is(err, sourcestore.ErrNameTaken):
		return apperrors.NewConflict(CodeSourceNameTaken, "An alert source with this name exists.")
	case errors.Is(err, sourcestore.ErrTokenInUse):
		return apperrors.NewConflict(CodeSourceTokenInUse, "Another alert source has this token.")
	}
	return nil
}

// sourceAudit makes the audit entry of a change of an alert source. The entry has
// no token and no hash of a token.
func sourceAudit(action, summary string, s domain.AlertSource, extra map[string]any, now time.Time) audit.Entry {
	details := map[string]any{"name": s.Name}
	for k, v := range extra {
		details[k] = v
	}
	return audit.Entry{
		Action:  action,
		Target:  &audit.Target{Type: TargetSource, ID: s.ID},
		Summary: summary,
		Details: details,
		Time:    now,
	}
}

// SourceWithToken is an alert source and its token. The token is in the result
// of a create and of a rotation only.
type SourceWithToken struct {
	Source domain.AlertSource
	Token  string
}

// CreateSource is the command that creates an alert source.
type CreateSource struct {
	Principal auth.Principal
	Input     domain.SourceInput
}

// CreateSourceHandler runs CreateSource.
type CreateSourceHandler struct{ d SourceDeps }

// NewCreateSource makes the handler.
func NewCreateSource(d SourceDeps) (*CreateSourceHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &CreateSourceHandler{d: d}, nil
}

// Execute creates the source and its token. A field that is not valid gives a
// 422 error. A name that exists gives a 409 error.
func (h *CreateSourceHandler) Execute(ctx context.Context, cmd CreateSource) (SourceWithToken, error) {
	in := cmd.Input.WithDefaults()
	if v := in.Validate(); v != nil {
		h.d.refuse(ctx, cmd.Principal, ActionSourceCreate, "", "", v.Code, "Alert source create refused")
		return SourceWithToken{}, violation(v)
	}
	token, err := h.d.NewToken()
	if err != nil {
		return SourceWithToken{}, fmt.Errorf("make the token: %w", err)
	}
	id, err := h.d.NewID()
	if err != nil {
		return SourceWithToken{}, fmt.Errorf("make the alert source ID: %w", err)
	}
	now := timestamp(h.d.Now)
	s := domain.AlertSource{
		ID: id, Name: in.Name, Kind: in.Kind, Description: emptyToNil(in.Description), DefaultSeverity: in.DefaultSeverity,
		TokenHint: domain.TokenHint(token), CreatedAt: now, UpdatedAt: now,
	}
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := h.d.Store.Create(ctx, s, domain.HashToken(token)); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, sourceAudit(ActionSourceCreate, "Alert source created", s, nil, now))
	}, transaction.Name("alert_source_create"))
	if mapped := mapSourceError(err); mapped != nil {
		return SourceWithToken{}, mapped
	}
	if err != nil {
		return SourceWithToken{}, h.d.failure(ctx, err)
	}
	return SourceWithToken{Source: s, Token: token}, nil
}

// emptyToNil returns nil for an empty text. A source has no empty description.
func emptyToNil(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}

// UpdateSource is the command that changes an alert source.
type UpdateSource struct {
	Principal auth.Principal
	// ID is the ID of the source, in lower case text form.
	ID     string
	Update domain.SourceUpdate
}

// UpdateSourceHandler runs UpdateSource.
type UpdateSourceHandler struct{ d SourceDeps }

// NewUpdateSource makes the handler.
func NewUpdateSource(d SourceDeps) (*UpdateSourceHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &UpdateSourceHandler{d: d}, nil
}

// Execute changes the source. A body with no field gives a 400 error. A field
// that is not valid gives a 422 error.
func (h *UpdateSourceHandler) Execute(ctx context.Context, cmd UpdateSource) (domain.AlertSource, error) {
	if cmd.Update.Empty() {
		return domain.AlertSource{}, apperrors.NewBadRequest(CodeEmptyUpdate, "The request has no field to change.")
	}
	if v := cmd.Update.Validate(); v != nil {
		h.d.refuse(ctx, cmd.Principal, ActionSourceUpdate, TargetSource, cmd.ID, v.Code, "Alert source update refused")
		return domain.AlertSource{}, violation(v)
	}
	var out domain.AlertSource
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		s, err := h.d.Store.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		now := timestamp(h.d.Now)
		if cmd.Update.Name != nil {
			s.Name = *cmd.Update.Name
		}
		if cmd.Update.Description != nil {
			s.Description = emptyToNil(cmd.Update.Description)
		}
		if cmd.Update.DefaultSeverity != nil {
			s.DefaultSeverity = *cmd.Update.DefaultSeverity
		}
		s.UpdatedAt = now
		if err := h.d.Store.Update(ctx, s); err != nil {
			return err
		}
		out = s
		return h.d.writeAudit(ctx, sourceAudit(ActionSourceUpdate, "Alert source changed", s,
			map[string]any{"fields": cmd.Update.Fields()}, now))
	}, transaction.Name("alert_source_update"))
	if mapped := mapSourceError(err); mapped != nil {
		return domain.AlertSource{}, mapped
	}
	if err != nil {
		return domain.AlertSource{}, h.d.failure(ctx, err)
	}
	return out, nil
}

// DeleteSource is the command that deletes an alert source.
type DeleteSource struct {
	// ID is the ID of the source, in lower case text form.
	ID string
}

// DeleteSourceHandler runs DeleteSource.
type DeleteSourceHandler struct{ d SourceDeps }

// NewDeleteSource makes the handler.
func NewDeleteSource(d SourceDeps) (*DeleteSourceHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &DeleteSourceHandler{d: d}, nil
}

// Execute deletes the source. Its alerts stay (plan 002 D12). A source that does
// not exist gives a 404 error.
func (h *DeleteSourceHandler) Execute(ctx context.Context, cmd DeleteSource) (struct{}, error) {
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		s, err := h.d.Store.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		if err := h.d.Store.Delete(ctx, cmd.ID); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, sourceAudit(ActionSourceDelete, "Alert source deleted", s, nil, timestamp(h.d.Now)))
	}, transaction.Name("alert_source_delete"))
	if mapped := mapSourceError(err); mapped != nil {
		return struct{}{}, mapped
	}
	if err != nil {
		return struct{}{}, h.d.failure(ctx, err)
	}
	return struct{}{}, nil
}

// RotateSourceToken is the command that makes a new token for an alert source.
type RotateSourceToken struct {
	Principal auth.Principal
	// ID is the ID of the source, in lower case text form.
	ID string
	// GracePeriod is the time that the previous token stays valid. A nil value
	// means 24 hours.
	GracePeriod *time.Duration
}

// RotateSourceTokenHandler runs RotateSourceToken.
type RotateSourceTokenHandler struct{ d SourceDeps }

// NewRotateSourceToken makes the handler.
func NewRotateSourceToken(d SourceDeps) (*RotateSourceTokenHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &RotateSourceTokenHandler{d: d}, nil
}

// Execute makes a new token. The old token stays valid for the grace period.
// With a grace period of 0, the old token stops at once. A grace period over 24
// hours or under 0 gives a 422 error.
func (h *RotateSourceTokenHandler) Execute(ctx context.Context, cmd RotateSourceToken) (SourceWithToken, error) {
	grace := domain.DefaultGracePeriod
	if cmd.GracePeriod != nil {
		grace = *cmd.GracePeriod
	}
	if grace < 0 || grace > domain.MaxGracePeriod {
		v := &domain.Violation{Code: domain.CodeValidationFailed, Fields: []domain.FieldIssue{{
			Field: "/gracePeriodSeconds", Code: domain.FieldInvalidFormat, Message: "The grace period must be from 0 to 86400 seconds.",
		}}}
		h.d.refuse(ctx, cmd.Principal, ActionSourceRotateToken, TargetSource, cmd.ID, v.Code, "Alert source token rotation refused")
		return SourceWithToken{}, violation(v)
	}
	token, err := h.d.NewToken()
	if err != nil {
		return SourceWithToken{}, fmt.Errorf("make the token: %w", err)
	}
	var out SourceWithToken
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if _, err := h.d.Store.GetForUpdate(ctx, cmd.ID); err != nil {
			return err
		}
		now := timestamp(h.d.Now)
		var until *time.Time
		if grace > 0 {
			u := now.Add(grace)
			until = &u
		}
		s, err := h.d.Store.SetToken(ctx, cmd.ID, domain.HashToken(token), domain.TokenHint(token), until, now)
		if err != nil {
			return err
		}
		out = SourceWithToken{Source: s, Token: token}
		return h.d.writeAudit(ctx, sourceAudit(ActionSourceRotateToken, "Alert source token rotated", s,
			map[string]any{"gracePeriodSeconds": int64(grace / time.Second)}, now))
	}, transaction.Name("alert_source_rotate_token"))
	if mapped := mapSourceError(err); mapped != nil {
		return SourceWithToken{}, mapped
	}
	if err != nil {
		return SourceWithToken{}, h.d.failure(ctx, err)
	}
	return out, nil
}
