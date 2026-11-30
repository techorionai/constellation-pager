//go:build integration

package services_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// I10: authorization. A viewer cannot acknowledge (403 and one denied audit
// entry). A reporter cannot list. A client with no role cannot get an alert. A
// token for another audience and a personal token that does not exist give 401.
func TestI10_Authorization(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	created := mustIntake(t, srv, reporterToken(t), triggerBody("disk-full"), "created")
	audits.WaitEvents(1)
	denied := env.NewStreamReader(t, testserver.AuditStream)

	resp := srv.Do(t, http.MethodPost, alertsPath+"/"+created.AlertID+"/acknowledge", viewerToken(t), nil)
	if resp.Status != http.StatusForbidden {
		t.Fatalf("viewer acknowledge: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodGet, alertsPath, reporterToken(t), nil); resp.Status != http.StatusForbidden {
		t.Fatalf("reporter list: status = %d", resp.Status)
	}
	// A client with no role gets no token for the scopes of the pager.
	if _, err := env.Source(t, "noroles-svc").Token(context.Background(), apiAudience, alertRead); err == nil {
		t.Fatal("a client with no role got a token with the scope pager:alert:read")
	}
	// A token that has other scopes only does not read alerts.
	narrow := env.Token(t, "viewer-svc", apiAudience, sourceRead)
	if resp := srv.Do(t, http.MethodGet, alertsPath, narrow, nil); resp.Status != http.StatusForbidden {
		t.Fatalf("narrow token list: status = %d", resp.Status)
	}
	other := env.Token(t, "pager", "identity", "identity:manifest:publish")
	if resp := srv.Do(t, http.MethodGet, alertsPath, other, nil); resp.Status != http.StatusUnauthorized {
		t.Fatalf("token for another audience: status = %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodGet, alertsPath, "cpat_"+strings.Repeat("a", 43), nil); resp.Status != http.StatusUnauthorized {
		t.Fatalf("unknown personal token: status = %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodGet, alertsPath, "", nil); resp.Status != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d", resp.Status)
	}

	entries := auditWith(t, denied.WaitEvents(1), "", "denied")
	if len(entries) != 1 || entries[0].Entry.Action != "pager:alert:acknowledge" || entries[0].Entry.Target == nil ||
		entries[0].Entry.Target.ID != created.AlertID {
		t.Fatalf("denied entries = %+v", entries)
	}
	time.Sleep(time.Second)
	if n := len(denied.Events()); n != 1 {
		t.Errorf("%d audit entries, want 1 (a read writes no entry)", n)
	}
	if a := getAlert(t, srv, viewerToken(t), created.AlertID); a.Status != "triggered" {
		t.Errorf("the denied acknowledge changed the alert: %+v", a)
	}

	// A personal API token with the role responder can acknowledge.
	api, _ := env.APIToken(t, "pager:responder")
	if resp := srv.Do(t, http.MethodPost, alertsPath+"/"+created.AlertID+"/acknowledge", api, nil); resp.Status != http.StatusOK {
		t.Fatalf("personal token acknowledge: status = %d, body = %s", resp.Status, resp.Body)
	}
	a := getAlert(t, srv, viewerToken(t), created.AlertID)
	if a.AcknowledgedBy == nil || a.AcknowledgedBy.PrincipalType != "user" {
		t.Fatalf("acknowledgedBy = %+v, want a user", a.AcknowledgedBy)
	}
}

// I11: each response has the no-store headers: the answers 200, 201, 400, 401,
// 403, 404, 409, 413, 422, and 429, the 404 and 405 of the router, and the 500
// of a panic. A stopped database gives 503 with the headers.
func TestI11_NoStoreHeaders(t *testing.T) {
	db := env.NewDB(t)
	proxy, proxied := env.NewProxy(t, db)
	srv := started(t, testserver.WithDB(proxied), testserver.WithPanicRoute(),
		testserver.WithConfigure(func(c *config.Config) { c.Intake.ServiceRateLimitPerMinute = 12 }))
	resetRateLimit(t, "reporter")
	rep, responder, viewer := reporterToken(t), responderToken(t), viewerToken(t)
	created := mustIntake(t, srv, rep, triggerBody("disk-full"), "created")
	if resp := srv.Do(t, http.MethodPost, alertsPath+"/"+created.AlertID+"/resolve", responder, nil); resp.Status != http.StatusOK {
		t.Fatalf("resolve: %d", resp.Status)
	}

	large := triggerBody("large")
	large["details"] = strings.Repeat("a", 65<<10)
	bad := triggerBody("bad")
	bad["summary"] = ""
	cases := []struct {
		name         string
		method, path string
		token        string
		body         []byte
		want         int
	}{
		{"200", http.MethodGet, alertsPath, viewer, nil, 200},
		{"201", http.MethodPost, alertsPath, rep, jsonBody(t, triggerBody("new")), 201},
		{"400", http.MethodGet, alertsPath + "?pageSize=0", viewer, nil, 400},
		{"400 body", http.MethodPost, alertsPath, rep, []byte("{"), 400},
		{"401", http.MethodGet, alertsPath, "", nil, 401},
		{"403", http.MethodGet, alertsPath, rep, nil, 403},
		{"404", http.MethodGet, alertsPath + "/" + uuid.NewString(), viewer, nil, 404},
		{"409", http.MethodPost, alertsPath + "/" + created.AlertID + "/acknowledge", responder, nil, 409},
		{"413", http.MethodPost, alertsPath, rep, jsonBody(t, large), 413},
		{"422", http.MethodPost, alertsPath, rep, jsonBody(t, bad), 422},
		{"200 sources", http.MethodGet, "/v1/alert-sources", viewer, nil, 200},
		{"401 grafana", http.MethodPost, "/v1/intake/grafana", "", []byte("{}"), 401},
		{"router 404", http.MethodGet, "/nothing", "", nil, 404},
		{"router 405", http.MethodDelete, alertsPath, viewer, nil, 405},
		{"500 panic", http.MethodGet, testserver.PanicPath, "", nil, 500},
	}
	for _, tc := range cases {
		resp := srv.Do(t, tc.method, tc.path, tc.token, tc.body)
		if resp.Status != tc.want {
			t.Errorf("%s: status = %d, want %d, body = %.200s", tc.name, resp.Status, tc.want, resp.Body)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Pragma") != "no-cache" {
			t.Errorf("%s: Cache-Control = %q, Pragma = %q", tc.name, resp.Header.Get("Cache-Control"), resp.Header.Get("Pragma"))
		}
	}
	// 429: the limit is 12 requests, and the cases above used some of them.
	got429 := false
	for i := 0; i < 20 && !got429; i++ {
		resp := intake(t, srv, rep, triggerBody("many-"+uuid.NewString()))
		if resp.Status == http.StatusTooManyRequests {
			got429 = true
			if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Pragma") != "no-cache" {
				t.Errorf("429: Cache-Control = %q, Pragma = %q", resp.Header.Get("Cache-Control"), resp.Header.Get("Pragma"))
			}
		}
	}
	if !got429 {
		t.Error("no 429 after 20 more requests")
	}

	// 503: the database is not available.
	proxy.Stop()
	resp := srv.Do(t, http.MethodGet, alertsPath, viewer, nil)
	if resp.Status != http.StatusServiceUnavailable || resp.Code(t) != "unavailable" || resp.Header.Get("Retry-After") != "5" {
		t.Errorf("503: status = %d, Retry-After = %q, body = %s", resp.Status, resp.Header.Get("Retry-After"), resp.Body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Pragma") != "no-cache" {
		t.Errorf("503: Cache-Control = %q, Pragma = %q", resp.Header.Get("Cache-Control"), resp.Header.Get("Pragma"))
	}
}

// I14: the logs and the spans have no summary, no label value, and no token.
func TestI14_NoSecretsInLogsAndSpans(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	token := reporterToken(t)
	const summary, labelValue = "summary-i14-9f3a1c", "label-value-i14-7b2d"
	body := triggerBody("i14")
	body["summary"] = summary
	body["details"] = "details-i14-4c8e"
	body["labels"] = map[string]string{"host": labelValue}
	mustIntake(t, srv, token, body, "created")
	mustIntake(t, srv, token, body, "grouped")
	invalid := triggerBody("i14-bad")
	invalid["summary"] = summary + "\n"
	invalid["labels"] = map[string]string{"host": labelValue}
	if resp := intake(t, srv, token, invalid); resp.Status != http.StatusUnprocessableEntity {
		t.Fatalf(triggerError, resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodGet, alertsPath, "bad-"+token, nil); resp.Status != http.StatusUnauthorized {
		t.Fatalf("bad token: status = %d", resp.Status)
	}
	time.Sleep(time.Second)
	needles := []string{summary, labelValue, "details-i14-4c8e", token, "bad-" + token}
	for name, text := range map[string]string{"logs": capture.Text(), "spans": spans.Text()} {
		if n := contains(text, needles...); n != "" {
			t.Errorf("the %s have %q", name, n)
		}
	}
}
