package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/techorionai/constellation-platform-go/clientinfo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

// Reasons of a refused intake request. Each one is a value of the attribute
// reason of the metric constellation.pager.intake.refused. The reasons unknown,
// expired, and wrong_kind are the reasons of the contract for a 401.
const (
	reasonTooLarge           = "content_too_large"
	reasonIPRateLimited      = "ip_rate_limited"
	reasonSourceRateLimited  = "source_rate_limited"
	reasonUnsupportedMedia   = "unsupported_media_type"
	reasonInvalidPayload     = "invalid_alert_payload"
	reasonUnsupportedVersion = "unsupported_payload_version"
	reasonTooManyAlerts      = "too_many_alerts"
)

// Results of the metric constellation.pager.intake.requests.
const (
	resultAccepted = "accepted"
	resultRefused  = "refused"
	resultError    = "error"
)

// intakeMetrics are the instruments of the Grafana intake.
type intakeMetrics struct {
	requests metric.Int64Counter
	refused  metric.Int64Counter
}

func newIntakeMetrics() intakeMetrics {
	m := otel.Meter("pager")
	// An instrument that cannot be made is a no-op. The error has no effect on the
	// intake.
	requests, _ := m.Int64Counter("constellation.pager.intake.requests",
		metric.WithUnit("{request}"),
		metric.WithDescription("Intake requests of alert sources, by kind and result."))
	refused, _ := m.Int64Counter("constellation.pager.intake.refused",
		metric.WithUnit("{request}"),
		metric.WithDescription("Intake requests that the service refused, by reason."))
	return intakeMetrics{requests: requests, refused: refused}
}

func (s *Server) countIntake(ctx context.Context, result string) {
	if s.metrics.requests == nil {
		return
	}
	s.metrics.requests.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("kind", string(domain.SourceGrafana)), attribute.String("result", result)))
}

// refuseIntake counts and logs a refused intake request. The log record has the
// reason, the client IP address, and the source ID if the token selected one. It
// has no token, no hash, no header value, and no body data.
func (s *Server) refuseIntake(ctx context.Context, reason, sourceID string) {
	s.countIntake(ctx, resultRefused)
	if s.metrics.refused != nil {
		s.metrics.refused.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
	attrs := []any{"reason", reason, "client_ip", clientIP(ctx)}
	if sourceID != "" {
		attrs = append(attrs, "source_id", sourceID)
	}
	s.log.WarnContext(ctx, "an intake request was refused", attrs...)
}

// clientIP returns the client IP address of the request, or "unknown".
func clientIP(ctx context.Context) string {
	if info, ok := clientinfo.FromContext(ctx); ok && info.IP.IsValid() {
		return info.IP.String()
	}
	return "unknown"
}

// bearerToken reads the token of an Authorization header with the scheme Bearer.
func bearerToken(h string) (string, bool) {
	scheme, token, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}

// grafanaPayload is the part of the webhook payload that the service reads.
type grafanaPayload struct {
	Version string                `json:"version"`
	Alerts  []grafanaAlertPayload `json:"alerts"`
}

type grafanaAlertPayload struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	Fingerprint  string            `json:"fingerprint"`
	GeneratorURL string            `json:"generatorURL"`
	DashboardURL string            `json:"dashboardURL"`
	PanelURL     string            `json:"panelURL"`
	SilenceURL   string            `json:"silenceURL"`
}

// grafanaIntake runs the 8 checks of the contract in order, and then the intake
// command. The route has no platform token, so no audit entry of a refused
// request exists: a request with a bad token has no known actor, and an entry
// for each bad request would let a caller fill the audit stream.
func (s *Server) grafanaIntake(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.d.IntakeLimits == nil || s.d.VerifyIntakeToken == nil || s.d.GrafanaIntake == nil {
		s.log.ErrorContext(ctx, "the Grafana intake has no dependencies")
		s.writeProblem(w, r, http.StatusInternalServerError, "internal_error", "Internal error", "The server has an internal error.")
		return
	}
	// 1. The body size.
	if r.ContentLength > MaxGrafanaBodyBytes {
		s.refuseIntake(ctx, reasonTooLarge, "")
		s.writeProblem(w, r, http.StatusRequestEntityTooLarge, CodeContentTooLarge, "Content too large", "The request body is too large.")
		return
	}
	// 2. The rate limit of the client IP address.
	if err := s.d.IntakeLimits.CheckIP(ctx, clientIP(ctx)); err != nil {
		s.intakeError(w, r, err, reasonIPRateLimited, "")
		return
	}
	// 3. The token.
	token, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		s.unauthorizedIntake(w, r, queries.ReasonUnknown, "")
		return
	}
	src, err := s.d.VerifyIntakeToken.Execute(ctx, queries.VerifyIntakeToken{Token: token, Kind: domain.SourceGrafana})
	if err != nil {
		if te, isToken := queries.AsIntakeTokenError(err); isToken {
			s.unauthorizedIntake(w, r, te.Reason, te.SourceID)
			return
		}
		s.countIntake(ctx, resultError)
		s.responseError(w, r, err)
		return
	}
	// 4. The rate limit of the alert source.
	if err := s.d.IntakeLimits.CheckSource(ctx, src.ID); err != nil {
		s.intakeError(w, r, err, reasonSourceRateLimited, src.ID)
		return
	}
	// 5. The media type.
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		s.refuseIntake(ctx, reasonUnsupportedMedia, src.ID)
		s.writeProblem(w, r, http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, "Unsupported media type", "The media type must be application/json.")
		return
	}
	// 6. The decode.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.refuseIntake(ctx, reasonTooLarge, src.ID)
			s.writeProblem(w, r, http.StatusRequestEntityTooLarge, CodeContentTooLarge, "Content too large", "The request body is too large.")
			return
		}
		s.refuseIntake(ctx, reasonInvalidPayload, src.ID)
		s.writeProblem(w, r, http.StatusBadRequest, commands.CodeInvalidAlertPayload, "Invalid request", "The request is not valid.")
		return
	}
	var payload grafanaPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		s.refuseIntake(ctx, reasonInvalidPayload, src.ID)
		s.writeProblem(w, r, http.StatusBadRequest, commands.CodeInvalidAlertPayload, "Invalid request", "The request is not valid.")
		return
	}
	// 7 and 8. The version and the count of the alerts, then the change.
	cmd := commands.GrafanaIntake{
		SourceID: src.ID, Token: src.Token, DefaultSeverity: src.DefaultSeverity, Version: payload.Version,
		Alerts: make([]domain.GrafanaAlert, 0, len(payload.Alerts)),
	}
	for _, a := range payload.Alerts {
		cmd.Alerts = append(cmd.Alerts, domain.GrafanaAlert{
			Status: a.Status, Labels: a.Labels, Annotations: a.Annotations, Fingerprint: a.Fingerprint,
			GeneratorURL: a.GeneratorURL, DashboardURL: a.DashboardURL, PanelURL: a.PanelURL, SilenceURL: a.SilenceURL,
		})
	}
	if _, err := s.d.GrafanaIntake.Execute(ctx, cmd); err != nil {
		s.intakeError(w, r, err, commandReason(err), src.ID)
		return
	}
	s.countIntake(ctx, resultAccepted)
	w.WriteHeader(http.StatusNoContent)
}

// commandReason gives the refusal reason of an error of the intake command. It
// returns an empty text for an error that is not a refusal of the request.
func commandReason(err error) string {
	pe, ok := apperrors.AsProblem(err)
	if !ok {
		return ""
	}
	switch pe.Code {
	case commands.CodeInvalidAlertPayload:
		return reasonInvalidPayload
	case commands.CodeUnsupportedVersion:
		return reasonUnsupportedVersion
	case commands.CodeTooManyAlerts:
		return reasonTooManyAlerts
	}
	return ""
}

// intakeError answers an error of a step. A step that refuses the request has a
// reason, and the service counts and logs it. Another error is a failure of the
// service.
func (s *Server) intakeError(w http.ResponseWriter, r *http.Request, err error, reason, sourceID string) {
	if reason != "" {
		s.refuseIntake(r.Context(), reason, sourceID)
	} else {
		s.countIntake(r.Context(), resultError)
	}
	s.responseError(w, r, err)
}

// unauthorizedIntake answers 401 invalid_intake_token. The problem does not say
// if the token is unknown, expired, or of another kind. The reason is in the
// security log and in the metric only. The source ID is empty when the token
// found no source.
func (s *Server) unauthorizedIntake(w http.ResponseWriter, r *http.Request, reason, sourceID string) {
	s.refuseIntake(r.Context(), reason, sourceID)
	w.Header().Set("WWW-Authenticate", "Bearer")
	s.writeProblem(w, r, http.StatusUnauthorized, CodeInvalidIntakeToken, "Unauthorized", "The intake token is not valid.")
}

// GrafanaIntakeReceive implements gen.StrictServerInterface. The router sends the
// route to grafanaIntake before the generated code runs, so this method is not
// called.
func (s *Server) GrafanaIntakeReceive(context.Context, gen.GrafanaIntakeReceiveRequestObject) (gen.GrafanaIntakeReceiveResponseObject, error) {
	return nil, errors.New("the Grafana intake is not served by the generated handler")
}

// invalidRequest is the 400 error of a request that the server cannot read.
func invalidRequest() error {
	return apperrors.NewBadRequest(CodeInvalidRequest, "The request is not valid.")
}
