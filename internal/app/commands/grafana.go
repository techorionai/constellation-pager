package commands

import (
	"context"
	"fmt"

	"github.com/techorionai/constellation-platform-go/transaction"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
)

// Codes of the Problem of the Grafana intake.
const (
	CodeInvalidAlertPayload = "invalid_alert_payload"
	CodeTooManyAlerts       = "too_many_alerts"
	CodeUnsupportedVersion  = "unsupported_payload_version"
	// GrafanaPayloadVersion is the only payload version that the service accepts.
	GrafanaPayloadVersion = "1"
)

// GrafanaIntake is the command of one Grafana webhook request. The caller has
// checked the token and has the source.
type GrafanaIntake struct {
	// SourceID is the ID of the alert source that the token selected.
	SourceID string
	// Token is "current" or "previous". It goes in the audit entries.
	Token string
	// DefaultSeverity is the default severity of the source.
	DefaultSeverity domain.Severity
	Version         string
	Alerts          []domain.GrafanaAlert
}

// GrafanaIntakeHandler runs GrafanaIntake. Its audit writer has the actor system.
type GrafanaIntakeHandler struct{ d AlertDeps }

// NewGrafanaIntake makes the handler. d.Audit must be the audit writer of the
// actor system (plan 002 D6).
func NewGrafanaIntake(d AlertDeps) (*GrafanaIntakeHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &GrafanaIntakeHandler{d: d}, nil
}

// Execute does the checks 7 and 8 of the contract and maps and stores the alerts
// in one transaction. A version other than 1 gives a 422 error. More than 100
// alerts give a 422 error. An alert with a status that is not firing and not
// resolved gives a 400 error, and the request changes no data. A repeat of the
// same request is safe, because the grouping makes it a count on the open alerts
// or a resolve with no change.
func (h *GrafanaIntakeHandler) Execute(ctx context.Context, cmd GrafanaIntake) (struct{}, error) {
	if cmd.Version != GrafanaPayloadVersion {
		return struct{}{}, apperrors.NewProblem(422, CodeUnsupportedVersion, "The payload version is not supported.")
	}
	if len(cmd.Alerts) > domain.MaxGrafanaAlerts {
		return struct{}{}, apperrors.NewProblem(422, CodeTooManyAlerts, "The request has too many alerts.")
	}
	mapped := make([]domain.Intake, 0, len(cmd.Alerts))
	for _, a := range cmd.Alerts {
		in, err := domain.MapGrafanaAlert(a, cmd.DefaultSeverity)
		if err != nil {
			return struct{}{}, apperrors.NewBadRequest(CodeInvalidAlertPayload, "The status of an alert is not valid.")
		}
		if v := in.Validate(); v != nil {
			// The mapping gives a valid result for each input. This check keeps the
			// rule if the mapping has a defect.
			h.d.Log.ErrorContext(ctx, "the mapping of a Grafana alert is not valid", "source_id", cmd.SourceID, "code", v.Code)
			return struct{}{}, fmt.Errorf("the mapping of a Grafana alert is not valid: %s", v.Code)
		}
		mapped = append(mapped, in)
	}
	origin := domain.Origin{Kind: domain.OriginGrafana, SourceID: cmd.SourceID}
	extra := map[string]any{"sourceId": cmd.SourceID, "token": cmd.Token}
	now := timestamp(h.d.Now)
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		for _, in := range mapped {
			var err error
			if in.Action == domain.ActionTrigger {
				_, err = h.d.triggerIn(ctx, origin, in, now, extra)
			} else {
				_, err = h.d.resolveIn(ctx, origin, in.DedupKey, now, extra)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}, transaction.Name("grafana_intake"))
	if err != nil {
		return struct{}{}, h.d.failure(ctx, err)
	}
	return struct{}{}, nil
}
