package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/techorionai/constellation-pager/api/openapi"
	httpapi "github.com/techorionai/constellation-pager/internal/handlers/http"
)

// U3: the scope table from the embedded spec gives the scope of the contract for
// each route. The Grafana intake has no scope. The audit routes match the write
// routes. A route with no entry in the table gives 500.
func TestU3_ScopeTable(t *testing.T) {
	table, err := httpapi.NewScopeTable(openapi.Spec)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"GET /v1/alert-sources":                             {"pager:source:read"},
		"POST /v1/alert-sources":                            {"pager:source:write"},
		"GET /v1/alert-sources/{id}":                        {"pager:source:read"},
		"PATCH /v1/alert-sources/{id}":                      {"pager:source:write"},
		"DELETE /v1/alert-sources/{id}":                     {"pager:source:write"},
		"POST /v1/alert-sources/{id}/rotate-token":          {"pager:source:write"},
		"POST /v1/alerts":                                   {"pager:alert:create"},
		"GET /v1/alerts":                                    {"pager:alert:read"},
		"GET /v1/alerts/{id}":                               {"pager:alert:read"},
		"POST /v1/alerts/{id}/acknowledge":                  {"pager:alert:manage"},
		"GET /v1/alerts/{id}/activities":                    {"pager:alert:read"},
		"POST /v1/alerts/{id}/resolve":                      {"pager:alert:manage"},
		"POST /v1/intake/grafana":                           {},
		"GET /v1/alerts/{id}/notifications":                 {"pager:alert:read"},
		"GET /v1/notification-channels":                     {"pager:channel:read"},
		"POST /v1/notification-channels":                    {"pager:channel:write"},
		"GET /v1/notification-channels/{id}":                {"pager:channel:read"},
		"PATCH /v1/notification-channels/{id}":              {"pager:channel:write"},
		"DELETE /v1/notification-channels/{id}":             {"pager:channel:write"},
		"POST /v1/notification-channels/{id}/test":          {"pager:channel:write"},
		"POST /v1/notification-channels/{id}/rotate-secret": {"pager:channel:write"},
		"GET /v1/notification-channels/{id}/notifications":  {"pager:channel:read"},
	}
	if len(table) != len(want) {
		t.Fatalf("the table has %d routes, want %d: %v", len(table), len(want), table)
	}
	for pattern, scopes := range want {
		got, ok := table[pattern]
		if !ok || strings.Join(got, ",") != strings.Join(scopes, ",") {
			t.Errorf("%s: scopes = %v, want %v", pattern, got, scopes)
		}
	}
	if err := httpapi.CheckAuditRoutes(table); err != nil {
		t.Fatalf("CheckAuditRoutes: %v", err)
	}

	// A route with no entry in the table fails closed with a 500 Problem.
	s := httpapi.New(httpapi.Deps{Scopes: httpapi.ScopeTable{}})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/alerts", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}
