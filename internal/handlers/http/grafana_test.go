package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/executor"

	"github.com/techorionai/constellation-pager/api/openapi"
	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	httpapi "github.com/techorionai/constellation-pager/internal/handlers/http"
)

const goodToken = "pgi_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type fakeLimits struct {
	ipErr, srcErr error
	ipCalls       int
	srcCalls      int
}

func (f *fakeLimits) CheckIP(context.Context, string) error     { f.ipCalls++; return f.ipErr }
func (f *fakeLimits) CheckSource(context.Context, string) error { f.srcCalls++; return f.srcErr }

type intakeFixture struct {
	limits   *fakeLimits
	verified int
	executed int
	last     commands.GrafanaIntake
	handler  http.Handler
}

func newIntakeFixture(t *testing.T) *intakeFixture {
	t.Helper()
	table, err := httpapi.NewScopeTable(openapi.Spec)
	if err != nil {
		t.Fatal(err)
	}
	f := &intakeFixture{limits: &fakeLimits{}}
	s := httpapi.New(httpapi.Deps{
		Scopes:       table,
		IntakeLimits: f.limits,
		VerifyIntakeToken: executor.FuncWithReturn[queries.VerifyIntakeToken, queries.IntakeSource](
			func(_ context.Context, q queries.VerifyIntakeToken) (queries.IntakeSource, error) {
				f.verified++
				if q.Token != goodToken {
					return queries.IntakeSource{}, &queries.IntakeTokenError{Reason: queries.ReasonUnknown}
				}
				return queries.IntakeSource{ID: "src-1", DefaultSeverity: domain.SeverityWarning, Token: "current"}, nil
			}),
		GrafanaIntake: executor.FuncWithReturn[commands.GrafanaIntake, struct{}](
			func(_ context.Context, c commands.GrafanaIntake) (struct{}, error) {
				f.executed++
				f.last = c
				switch c.Version {
				case "1":
					return struct{}{}, nil
				default:
					return struct{}{}, apperrors.NewProblem(422, commands.CodeUnsupportedVersion, "The payload version is not supported.")
				}
			}),
	})
	f.handler = s.Handler()
	return f
}

func (f *intakeFixture) send(body string, mod func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/intake/grafana", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+goodToken)
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func problemCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return p.Code
}

// U8 (plan 002): the order of the checks before the command.
func TestU8_IntakePrecheckOrder(t *testing.T) {
	const valid = `{"version":"1","alerts":[{"status":"firing","fingerprint":"a1"}]}`

	// Case 1: a body of 2 MiB with no token. The body check comes first.
	f := newIntakeFixture(t)
	rec := f.send(strings.Repeat("x", 2<<20), func(r *http.Request) { r.Header.Del("Authorization") })
	if rec.Code != http.StatusRequestEntityTooLarge || problemCode(t, rec) != "content_too_large" || f.limits.ipCalls != 0 || f.verified != 0 {
		t.Errorf("case 1: status = %d, ip calls = %d, verified = %d", rec.Code, f.limits.ipCalls, f.verified)
	}

	// Case 2: a request over the IP limit with a bad token. The limit comes before
	// the token check. The body has no limit key and no limit value.
	f = newIntakeFixture(t)
	pe := apperrors.NewProblem(429, commands.CodeRateLimited, "The client sent too many requests. Try again later.")
	pe.RetryAfter = 42 * time.Second
	f.limits.ipErr = pe
	rec = f.send(valid, func(r *http.Request) { r.Header.Set("Authorization", "Bearer pgi_bad") })
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "42" || problemCode(t, rec) != "rate_limited" || f.verified != 0 {
		t.Errorf("case 2: status = %d, Retry-After = %q, verified = %d", rec.Code, rec.Header().Get("Retry-After"), f.verified)
	}
	if strings.Contains(rec.Body.String(), "600") || strings.Contains(rec.Body.String(), "intake-ip") {
		t.Errorf("case 2: the body has a limit value or key: %s", rec.Body.String())
	}

	// Case 3: a bad token with a valid body.
	f = newIntakeFixture(t)
	rec = f.send(valid, func(r *http.Request) { r.Header.Set("Authorization", "Bearer pgi_bad") })
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" || problemCode(t, rec) != "invalid_intake_token" ||
		f.limits.srcCalls != 0 || f.executed != 0 {
		t.Errorf("case 3: status = %d, header = %q, source calls = %d, executed = %d",
			rec.Code, rec.Header().Get("WWW-Authenticate"), f.limits.srcCalls, f.executed)
	}
	for _, h := range []string{"", "Basic abc", "Bearer", "Bearer  x", "bearer " + goodToken + " extra"} {
		rec = f.send(valid, func(r *http.Request) {
			if h == "" {
				r.Header.Del("Authorization")
			} else {
				r.Header.Set("Authorization", h)
			}
		})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status = %d, want 401", h, rec.Code)
		}
	}
	if f.executed != 0 {
		t.Errorf("a refused token ran the command %d times", f.executed)
	}

	// Case 4: a valid token with text/plain. The source limit ran before.
	f = newIntakeFixture(t)
	rec = f.send(valid, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	if rec.Code != http.StatusUnsupportedMediaType || f.limits.srcCalls != 1 || f.executed != 0 {
		t.Errorf("case 4: status = %d, source calls = %d, executed = %d", rec.Code, f.limits.srcCalls, f.executed)
	}

	// The source limit gives 429 before the media type.
	f = newIntakeFixture(t)
	f.limits.srcErr = pe
	rec = f.send(valid, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("source limit: status = %d, want 429", rec.Code)
	}

	// A valid request, media type with a parameter, and the decoded fields.
	f = newIntakeFixture(t)
	rec = f.send(valid, func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=utf-8") })
	if rec.Code != http.StatusNoContent || f.executed != 1 || f.last.SourceID != "src-1" || f.last.Token != "current" ||
		f.last.DefaultSeverity != domain.SeverityWarning || len(f.last.Alerts) != 1 || f.last.Alerts[0].Fingerprint != "a1" {
		t.Errorf("valid request: status = %d, command = %+v", rec.Code, f.last)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Pragma") != "no-cache" {
		t.Error("the 204 response has no no-store headers")
	}

	// An invalid JSON body gives 400. A version that the command refuses gives 422.
	rec = f.send("{not json", nil)
	if rec.Code != http.StatusBadRequest || problemCode(t, rec) != "invalid_alert_payload" {
		t.Errorf("invalid JSON: status = %d", rec.Code)
	}
	rec = f.send(`{"version":"2","alerts":[]}`, nil)
	if rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != "unsupported_payload_version" {
		t.Errorf("version 2: status = %d", rec.Code)
	}
}

// The intake fails closed when it has no dependencies.
func TestIntakeWithoutDependencies(t *testing.T) {
	table, err := httpapi.NewScopeTable(openapi.Spec)
	if err != nil {
		t.Fatal(err)
	}
	h := httpapi.New(httpapi.Deps{Scopes: table}).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/intake/grafana", strings.NewReader("{}")))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}
