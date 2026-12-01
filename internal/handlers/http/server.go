// Package httpapi holds the HTTP handlers of the pager service. They are the
// primary adapters. They call internal/app only.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/executor"
	"github.com/techorionai/constellation-platform-go/requestid"
	"go.opentelemetry.io/otel/trace"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

// Body limits. The alert operations have a body of a maximum of 64 KiB
// (contract). The Grafana intake has a maximum of 1 MiB (contract).
const (
	MaxBodyBytes        = 64 << 10
	MaxGrafanaBodyBytes = 1 << 20
)

// Codes of the Problem of a request that the server cannot serve.
const (
	// CodeInvalidRequest is the code of the 400 Problem of a request that the
	// server cannot read.
	CodeInvalidRequest = "invalid_request"
	// CodeContentTooLarge is the code of the 413 Problem of a body that is too
	// large.
	CodeContentTooLarge = "content_too_large"
	// CodeUnsupportedMediaType is the code of the 415 Problem of a body with a
	// media type that the route does not take.
	CodeUnsupportedMediaType = "unsupported_media_type"
	// CodeInvalidIntakeToken is the code of the 401 Problem of the Grafana intake.
	CodeInvalidIntakeToken = "invalid_intake_token"
)

// Cache headers of each response (contract decision D14).
const (
	cacheControl = "no-store"
	pragma       = "no-cache"
)

// grafanaPattern is the route pattern of the Grafana intake. The route has no
// bearer token of the platform.
const grafanaPattern = "POST /v1/intake/grafana"

// RouteClass tells if a route changes data.
type RouteClass int

// The classes of a route. The scope table of the contract gives the class: a
// route with a scope that ends with ":write", ":create", or ":manage" changes
// data.
const (
	ClassRead RouteClass = iota
	ClassWrite
)

// ClassOf returns the class of a route from its scopes.
func ClassOf(scopes []string) RouteClass {
	for _, s := range scopes {
		if strings.HasSuffix(s, ":write") || strings.HasSuffix(s, ":create") || strings.HasSuffix(s, ":manage") {
			return ClassWrite
		}
	}
	return ClassRead
}

// auditRoute gives the audit data of a route that changes data. The denied step
// of the audit trail runs on these routes.
type auditRoute struct {
	action     string
	targetType string
	// idParam is the name of the path parameter with the ID of the target. It
	// is empty if the route has no target.
	idParam string
}

// auditRoutes are the audit data of the routes that change data, by route
// pattern. CheckAuditRoutes checks that each route of class ClassWrite has an
// entry.
var auditRoutes = map[string]auditRoute{
	"POST /v1/alerts":                          {action: commands.ActionAlertCreate},
	"POST /v1/alerts/{id}/acknowledge":         {action: commands.ActionAlertAcknowledge, targetType: commands.TargetAlert, idParam: "id"},
	"POST /v1/alerts/{id}/resolve":             {action: commands.ActionAlertResolve, targetType: commands.TargetAlert, idParam: "id"},
	"POST /v1/alert-sources":                   {action: commands.ActionSourceCreate},
	"PATCH /v1/alert-sources/{id}":             {action: commands.ActionSourceUpdate, targetType: commands.TargetSource, idParam: "id"},
	"DELETE /v1/alert-sources/{id}":            {action: commands.ActionSourceDelete, targetType: commands.TargetSource, idParam: "id"},
	"POST /v1/notification-channels":           {action: commands.ActionChannelCreate},
	"PATCH /v1/notification-channels/{id}":     {action: commands.ActionChannelUpdate, targetType: commands.TargetChannel, idParam: "id"},
	"DELETE /v1/notification-channels/{id}":    {action: commands.ActionChannelDelete, targetType: commands.TargetChannel, idParam: "id"},
	"POST /v1/notification-channels/{id}/test": {action: commands.ActionChannelTest, targetType: commands.TargetChannel, idParam: "id"},
	"POST /v1/notification-channels/{id}/rotate-secret": {
		action: commands.ActionChannelRotateSecret, targetType: commands.TargetChannel, idParam: "id",
	},
	"POST /v1/alert-sources/{id}/rotate-token": {action: commands.ActionSourceRotateToken, targetType: commands.TargetSource, idParam: "id"},
}

// CheckAuditRoutes checks that each route of class ClassWrite in the scope table
// has audit data, and that each route with audit data is a route of class
// ClassWrite. A new write route with no audit data would skip the denied step,
// so the start of the service fails.
func CheckAuditRoutes(table ScopeTable) error {
	var errs []error
	for pattern, scopes := range table {
		_, has := auditRoutes[pattern]
		switch {
		case ClassOf(scopes) == ClassWrite && !has:
			errs = append(errs, fmt.Errorf("audit routes: the write route %q has no audit data", pattern))
		case ClassOf(scopes) == ClassRead && has:
			errs = append(errs, fmt.Errorf("audit routes: the read route %q has audit data", pattern))
		}
	}
	for pattern := range auditRoutes {
		if _, ok := table[pattern]; !ok {
			errs = append(errs, fmt.Errorf("audit routes: the route %q is not in the scope table", pattern))
		}
	}
	return errors.Join(errs...)
}

// Server implements the generated strict server interface.
type Server struct {
	d       Deps
	log     *slog.Logger
	authMW  func(http.Handler) http.Handler
	metrics intakeMetrics
}

var _ gen.StrictServerInterface = (*Server)(nil)

// IntakeLimiter counts the requests of the Grafana intake. Each method returns a
// 429 error when the key is over its limit.
type IntakeLimiter interface {
	CheckIP(ctx context.Context, ip string) error
	CheckSource(ctx context.Context, sourceID string) error
}

// Deps are the use cases that the handlers call, and the token check of /v1.
type Deps struct {
	Intake           executor.ExecutorWithReturn[commands.Intake, commands.IntakeResult]
	AcknowledgeAlert executor.ExecutorWithReturn[commands.AcknowledgeAlert, domain.Alert]
	ResolveAlert     executor.ExecutorWithReturn[commands.ResolveAlert, domain.Alert]
	GetAlert         executor.ExecutorWithReturn[queries.GetAlert, domain.Alert]
	ListAlerts       executor.ExecutorWithReturn[queries.ListAlerts, queries.ListAlertsResult]
	ListActivities   executor.ExecutorWithReturn[queries.ListActivities, queries.ListActivitiesResult]

	CreateSource      executor.ExecutorWithReturn[commands.CreateSource, commands.SourceWithToken]
	UpdateSource      executor.ExecutorWithReturn[commands.UpdateSource, domain.AlertSource]
	DeleteSource      executor.ExecutorWithReturn[commands.DeleteSource, struct{}]
	RotateSourceToken executor.ExecutorWithReturn[commands.RotateSourceToken, commands.SourceWithToken]
	GetSource         executor.ExecutorWithReturn[queries.GetSource, domain.AlertSource]
	ListSources       executor.ExecutorWithReturn[queries.ListSources, queries.ListSourcesResult]

	CreateChannel       executor.ExecutorWithReturn[commands.CreateChannel, commands.ChannelWithSecret]
	UpdateChannel       executor.ExecutorWithReturn[commands.UpdateChannel, domain.Channel]
	DeleteChannel       executor.ExecutorWithReturn[commands.DeleteChannel, struct{}]
	TestChannel         executor.ExecutorWithReturn[commands.TestChannel, domain.Notification]
	RotateChannelSecret executor.ExecutorWithReturn[commands.RotateChannelSecret, commands.ChannelWithSecret]
	GetChannel          executor.ExecutorWithReturn[queries.GetChannel, domain.Channel]
	ListChannels        executor.ExecutorWithReturn[queries.ListChannels, queries.ListChannelsResult]
	ListNotifications   executor.ExecutorWithReturn[queries.ListNotifications, queries.ListNotificationsResult]

	// The Grafana intake. IntakeLimits are the rate limits of the intake.
	// VerifyIntakeToken finds the alert source of a token. GrafanaIntake maps and
	// stores the alerts. Without them, the intake fails with a 500 Problem.
	IntakeLimits      IntakeLimiter
	VerifyIntakeToken executor.ExecutorWithReturn[queries.VerifyIntakeToken, queries.IntakeSource]
	GrafanaIntake     executor.ExecutorWithReturn[commands.GrafanaIntake, struct{}]

	// Verifier checks the bearer token of each /v1 request. Scopes gives the
	// scopes of each /v1 operation. Without them, each /v1 request fails with
	// a 500 Problem, because the service fails closed.
	Verifier auth.Verifier
	Scopes   ScopeTable
	Log      *slog.Logger
	// AuditDenied writes the audit entry of a change that the scope check
	// denies. The server calls it before RequireScopes sends the 403. The
	// target ID is empty when the route has no target or the ID is not valid. A
	// nil value writes no entry.
	AuditDenied func(ctx context.Context, p auth.Principal, action, targetType, targetID string)
	// AuditInvalid writes the audit entry of a change with a request that the
	// server cannot read, for example a body that is not valid JSON or is too
	// large. It has the same route data as AuditDenied. A nil value writes no
	// entry.
	AuditInvalid func(ctx context.Context, p auth.Principal, action, targetType, targetID, code string)
	// TestRoutes are extra routes for tests, by route pattern. They run inside
	// the cache headers and the panic recovery. Production code sets none.
	TestRoutes map[string]http.Handler
}

// New makes the server.
func New(d Deps) *Server {
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	s := &Server{d: d, log: log, metrics: newIntakeMetrics()}
	if d.Verifier != nil {
		s.authMW = auth.Middleware(d.Verifier)
	}
	return s
}

// Handler returns the router of all operations of the contract, with the
// error handlers that write Problem bodies. The cache headers are the outermost
// layer, so that each response has them: the Problem responses of the token
// check and of the scope check, the 404 and 405 responses of the router, the
// 413 response of the body limit, and the 500 response of a panic. Then come the
// panic recovery and the body limit. The chain of each /v1 route is the token
// check, the scope check, and then the handler.
func (s *Server) Handler() http.Handler {
	strict := gen.NewStrictHandlerWithOptions(s, nil, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  s.requestError,
		ResponseErrorHandlerFunc: s.responseError,
	})
	// The token check is part of the router and not a middleware of the
	// generated wrapper. The wrapper binds and checks the path and query
	// parameters before it runs a middleware, so a middleware would let a bad
	// parameter give 400 before the 401 or 403 and the denied audit entry.
	api := gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{
		BaseRouter:       &protectedMux{ServeMux: http.NewServeMux(), protect: s.protect},
		ErrorHandlerFunc: s.requestError,
	})
	root := http.Handler(api)
	if len(s.d.TestRoutes) > 0 {
		mux := http.NewServeMux()
		for pattern, h := range s.d.TestRoutes {
			mux.Handle(pattern, h)
		}
		mux.Handle("/", api)
		root = mux
	}
	return noStore(s.recoverPanic(limitBody(root)))
}

// protectedMux is a router that runs the token check, the scope check, and the
// denied audit before the generated wrapper of each route. The mux sets
// r.Pattern before it calls the handler, so protect finds the scopes.
type protectedMux struct {
	*http.ServeMux
	protect func(http.Handler) http.Handler
}

// HandleFunc registers the handler behind the token check.
func (m *protectedMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, m.protect(http.HandlerFunc(handler)))
}

// noStore sets the cache headers of the contract on each response.
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", cacheControl)
		h.Set("Pragma", pragma)
		next.ServeHTTP(w, r)
	})
}

// recoverPanic turns a panic of a handler into a 500 Problem. The log record
// has the type of the panic value and no text of it, because the text can have
// request data.
func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { //nolint:errorlint // The standard library compares the value itself.
				panic(v)
			}
			s.log.ErrorContext(r.Context(), "a handler panicked", "panic_type", fmt.Sprintf("%T", v))
			s.writeProblem(w, r, http.StatusInternalServerError, "internal_error", "Internal error", "The server has an internal error.")
		}()
		next.ServeHTTP(w, r)
	})
}

// limitBody limits the size of the request body.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			limit := int64(MaxBodyBytes)
			if r.URL.Path == "/v1/intake/grafana" {
				limit = MaxGrafanaBodyBytes
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// protect runs the token check on the /v1 routes. The route pattern gives the
// scopes. A route with no entry in the scope table is an error of the service,
// and the request fails (fail closed).
func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		scopes, ok := s.d.Scopes[r.Pattern]
		if ok && len(scopes) == 0 && r.Pattern == grafanaPattern {
			// The Grafana intake has no bearer token of the platform. It has its own
			// checks, in the order of the contract. The generated code does not read
			// the body, so a caller with no valid token cannot make the service parse
			// a large body.
			s.grafanaIntake(w, r)
			return
		}
		if !ok || s.authMW == nil {
			s.log.ErrorContext(r.Context(), "a /v1 route has no scope table entry or the service has no verifier", "pattern", r.Pattern)
			s.writeProblem(w, r, http.StatusInternalServerError, "auth_not_configured", "Authentication not configured", "The server has an internal error.")
			return
		}
		inner := auth.RequireScopes(scopes...)(next)
		if ClassOf(scopes) == ClassWrite {
			if route, ok := auditRoutes[r.Pattern]; ok {
				inner = s.auditDenied(route, scopes, inner)
			} else {
				s.log.ErrorContext(r.Context(), "a write route has no audit data", "pattern", r.Pattern)
			}
		}
		s.authMW(inner).ServeHTTP(w, r)
	})
}

// auditDenied writes the audit entry of a change by a principal that has not
// all scopes. It runs after the token check and before RequireScopes, so the
// entry does not depend on the response status or on the connection of the
// client. RequireScopes then sends the 403.
func (s *Server) auditDenied(route auditRoute, scopes []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.PrincipalFromContext(r.Context()); ok && s.d.AuditDenied != nil && len(p.MissingScopes(scopes...)) > 0 {
			s.d.AuditDenied(r.Context(), p, route.action, route.targetType, targetID(route, r))
		}
		next.ServeHTTP(w, r)
	})
}

// targetID returns the ID of the target of a route in lower case text form, or
// an empty text if the route has no target or the ID is not a UUID.
func targetID(route auditRoute, r *http.Request) string {
	if route.idParam == "" {
		return ""
	}
	id, err := uuid.Parse(r.PathValue(route.idParam))
	if err != nil {
		return ""
	}
	return id.String()
}

// principal returns the verified principal of the request.
func principal(ctx context.Context) (auth.Principal, error) {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return auth.Principal{}, errors.New("the request has no principal")
	}
	return p, nil
}

// auditInvalid writes the invalid audit entry of a refused change on a route
// that has audit data.
func (s *Server) auditInvalid(r *http.Request, code string) {
	route, ok := auditRoutes[r.Pattern]
	if !ok || s.d.AuditInvalid == nil {
		return
	}
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		s.d.AuditInvalid(r.Context(), p, route.action, route.targetType, targetID(route, r), code)
	}
}

// requestError writes the 400 Problem of a request that the server cannot
// read, or the 413 Problem of a body that is too large. On a route that changes
// data, it also writes an audit entry with the result invalid, because the
// request is a refused write.
func (s *Server) requestError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.auditInvalid(r, CodeContentTooLarge)
		s.writeProblem(w, r, http.StatusRequestEntityTooLarge, CodeContentTooLarge, "Content too large", "The request body is too large.")
		return
	}
	// A filter value that cannot be read is a filter value that is not valid.
	// The list is a read, so it writes no audit entry.
	var paramErr *gen.InvalidParamFormatError
	if errors.As(err, &paramErr) && strings.HasPrefix(r.Pattern, "GET ") {
		s.writeProblem(w, r, http.StatusBadRequest, queries.CodeInvalidParameter, "Invalid request", "The "+paramErr.ParamName+" is not valid.")
		return
	}
	s.auditInvalid(r, CodeInvalidRequest)
	s.writeProblem(w, r, http.StatusBadRequest, CodeInvalidRequest, "Invalid request", "The request is not valid.")
}

func (s *Server) responseError(w http.ResponseWriter, r *http.Request, err error) {
	if ve, ok := apperrors.AsValidationError(err); ok {
		s.writeValidation(w, r, ve)
		return
	}
	if pe, ok := apperrors.AsProblem(err); ok {
		if pe.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int((pe.RetryAfter+time.Second-1)/time.Second)))
		}
		s.writeProblem(w, r, pe.Status, pe.Code, http.StatusText(pe.Status), pe.Detail)
		return
	}
	// The error text can hold internal data. It goes to the log only.
	s.log.ErrorContext(r.Context(), "request failed", "error", err)
	s.writeProblem(w, r, http.StatusInternalServerError, "internal_error", "Internal error", "The server has an internal error.")
}

func (s *Server) problem(r *http.Request, status int, code, title, detail string) gen.PagerBadRequest {
	p := gen.PagerBadRequest{
		Type:   "about:blank",
		Title:  title,
		Status: int32(status), //nolint:gosec // The status is a small constant.
		Code:   code,
		Detail: &detail,
	}
	if id := requestid.FromContext(r.Context()); id != "" {
		p.RequestId = &id
	}
	if sc := trace.SpanContextFromContext(r.Context()); sc.HasTraceID() {
		t := sc.TraceID().String()
		p.TraceId = &t
	}
	return p
}

func (s *Server) writeProblem(w http.ResponseWriter, r *http.Request, status int, code, title, detail string) {
	p := s.problem(r, status, code, title, detail)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

// writeValidation writes a 422 Problem with the field errors.
func (s *Server) writeValidation(w http.ResponseWriter, r *http.Request, ve *apperrors.ValidationError) {
	p := s.problem(r, http.StatusUnprocessableEntity, ve.Code, "Unprocessable content", "The content of the request is not valid.")
	if len(ve.Fields) > 0 {
		fields := make([]gen.FieldError, 0, len(ve.Fields))
		for _, f := range ve.Fields {
			fields = append(fields, gen.FieldError{Code: f.Code, Field: f.Field, Message: f.Message})
		}
		p.Errors = &fields
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusUnprocessableEntity)
	_ = json.NewEncoder(w).Encode(p)
}
