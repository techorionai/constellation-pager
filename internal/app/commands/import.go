package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/transaction"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/sourcestore"
)

// Results of the import of an alert source.
const (
	ImportCreated   = "created"
	ImportRotated   = "rotated"
	ImportUnchanged = "unchanged"
)

// ImportDeps are the dependencies of the import command. It runs in the CLI, so
// it has no refusals writer and no audit relay. The relay of the running service
// sends the audit entry.
type ImportDeps struct {
	Tx    transaction.Transactor
	Audit audit.Writer
	Store sourcestore.Store
	Now   func() time.Time
	// NewID makes the ID of a source. A nil value makes a UUIDv7.
	NewID func() (string, error)
}

// ImportSource is the command that creates an alert source, or changes the
// token of the source with the same name, from a token that the operator gives.
type ImportSource struct {
	Name string
	Kind domain.SourceKind
	// Token is the intake token. It must have the form of a token.
	Token string
}

// ImportHandler runs ImportSource.
type ImportHandler struct{ d ImportDeps }

// NewImport makes the handler. d.Audit must be the audit writer of the actor
// operator (plan 002 D7).
func NewImport(d ImportDeps) (*ImportHandler, error) {
	if d.Tx == nil || d.Audit == nil || d.Store == nil {
		return nil, errors.New("make the import command: the transactor, the audit writer, and the store are required")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = newID
	}
	return &ImportHandler{d: d}, nil
}

// Execute creates the source, or changes its token. A token with the same hash
// gives no change and no audit entry. A token change has no grace period. It
// clears the previous token.
func (h *ImportHandler) Execute(ctx context.Context, cmd ImportSource) (string, error) {
	in := domain.SourceInput{Name: cmd.Name, Kind: cmd.Kind, DefaultSeverity: domain.SeverityCritical}
	if v := in.Validate(); v != nil {
		return "", fmt.Errorf("the source is not valid: %s", v.Fields[0].Field)
	}
	if !domain.ValidToken(cmd.Token) {
		return "", errors.New("the token has not the form of an intake token")
	}
	hash, hint := domain.HashToken(cmd.Token), domain.TokenHint(cmd.Token)
	now := timestamp(h.d.Now)
	result := ImportUnchanged
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		rec, err := h.d.Store.GetByNameForUpdate(ctx, cmd.Name)
		switch {
		case errors.Is(err, sourcestore.ErrNotFound):
			id, err := h.d.NewID()
			if err != nil {
				return fmt.Errorf("make the alert source ID: %w", err)
			}
			s := domain.AlertSource{
				ID: id, Name: cmd.Name, Kind: cmd.Kind, DefaultSeverity: domain.SeverityCritical,
				TokenHint: hint, CreatedAt: now, UpdatedAt: now,
			}
			if err := h.d.Store.Create(ctx, s, hash); err != nil {
				return err
			}
			result = ImportCreated
			return h.writeAudit(ctx, sourceAudit(ActionSourceCreate, "Alert source created", s, nil, now))
		case err != nil:
			return err
		}
		if rec.Source.Kind != cmd.Kind {
			return fmt.Errorf("the source %q has the kind %q, not %q", cmd.Name, rec.Source.Kind, cmd.Kind)
		}
		if bytes.Equal(rec.TokenHash, hash) {
			return nil
		}
		s, err := h.d.Store.SetToken(ctx, rec.Source.ID, hash, hint, nil, now)
		if err != nil {
			return err
		}
		result = ImportRotated
		return h.writeAudit(ctx, sourceAudit(ActionSourceRotateToken, "Alert source token rotated", s,
			map[string]any{"gracePeriodSeconds": 0}, now))
	}, transaction.Name("alert_source_import"))
	if errors.Is(err, sourcestore.ErrTokenInUse) {
		return "", errors.New("import the alert source: another alert source has this token")
	}
	if err != nil {
		return "", fmt.Errorf("import the alert source: %w", err)
	}
	return result, nil
}

func (h *ImportHandler) writeAudit(ctx context.Context, e audit.Entry) error {
	e.Result = audit.Success
	if err := h.d.Audit.Write(ctx, e); err != nil {
		return fmt.Errorf("write the audit entry: %w", err)
	}
	return nil
}
