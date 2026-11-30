//go:build integration

package services_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// I5: a responder acknowledges an alert 2 times, resolves it 2 times, and then
// acknowledges it. The answers are 200 with the status acknowledged, 200 with no
// change, 200 with the status resolved, 200 with no change, and 409
// alert_resolved. The changes write 2 audit entries and 2 events. The
// activities are triggered, acknowledged, and resolved in order.
func TestI5_AcknowledgeAndResolve(t *testing.T) {
	srv := started(t)
	created := mustIntake(t, srv, reporterToken(t), triggerBody("disk-full"), "created")
	audits := env.NewStreamReader(t, testserver.AuditStream)
	events := env.NewStreamReader(t, testserver.EventStream)
	responder := responderToken(t)
	path := alertsPath + "/" + created.AlertID

	post := func(action string) testserver.Response {
		return srv.Do(t, http.MethodPost, path+"/"+action, responder, nil)
	}
	decode := func(resp testserver.Response) alertJSON {
		t.Helper()
		if resp.Status != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
		}
		var a alertJSON
		resp.JSON(t, &a)
		return a
	}

	a := decode(post("acknowledge"))
	if a.Status != "acknowledged" || a.AcknowledgedBy == nil || a.AcknowledgedBy.PrincipalType != "service" {
		t.Fatalf("acknowledge: %+v", a)
	}
	if again := decode(post("acknowledge")); again.Status != "acknowledged" {
		t.Fatalf("second acknowledge: %+v", again)
	}
	a = decode(post("resolve"))
	if a.Status != "resolved" || a.ResolvedBy == nil || a.ResolvedBy.Kind != "principal" || a.ResolvedBy.PrincipalID == "" {
		t.Fatalf("resolve: %+v", a)
	}
	if again := decode(post("resolve")); again.Status != "resolved" {
		t.Fatalf("second resolve: %+v", again)
	}
	resp := post("acknowledge")
	if resp.Status != http.StatusConflict || resp.Code(t) != "alert_resolved" {
		t.Fatalf("acknowledge of a resolved alert: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodPost, alertsPath+"/"+uuid.NewString()+"/resolve", responder, nil); resp.Status != http.StatusNotFound || resp.Code(t) != "alert_not_found" {
		t.Fatalf("resolve of an unknown alert: status = %d, body = %s", resp.Status, resp.Body)
	}

	entries := auditWith(t, audits.WaitEvents(2), "", "")
	if len(entries) != 2 || entries[0].Entry.Action != "pager:alert:acknowledge" || entries[1].Entry.Action != "pager:alert:resolve" {
		t.Fatalf("audit entries = %+v", entries)
	}
	evs := events.WaitEvents(2)
	if len(evs) != 2 || evs[0].Type != "pager.alert.acknowledged" || evs[1].Type != "pager.alert.resolved" {
		t.Fatalf("events = %+v", evs)
	}
	time.Sleep(time.Second)
	if n := len(audits.Events()); n != 2 {
		t.Errorf("%d audit entries, want 2", n)
	}
	if n := len(events.Events()); n != 2 {
		t.Errorf("%d events, want 2", n)
	}

	acts := listActivities(t, srv, responder, created.AlertID)
	if len(acts) != 3 || acts[0].Kind != "triggered" || acts[1].Kind != "acknowledged" || acts[2].Kind != "resolved" {
		t.Fatalf("activities = %+v", acts)
	}
	if acts[1].Actor == nil || acts[2].Actor == nil || acts[0].Actor != nil {
		t.Fatalf("activity actors = %+v", acts)
	}
}

// I6: a list with each filter, and a list with filters that are not valid.
func TestI6_ListFilters(t *testing.T) {
	srv := started(t)
	rep, rep2 := reporterToken(t), reporter2Token(t)
	viewer := viewerToken(t)

	ids := map[string]string{}
	for _, tc := range []struct {
		token, key, severity string
	}{
		{rep, "a", "critical"}, {rep, "b", "warning"}, {rep2, "c", "info"}, {rep2, "d", "critical"},
	} {
		body := triggerBody(tc.key)
		body["severity"] = tc.severity
		ids[tc.key] = mustIntake(t, srv, tc.token, body, "created").AlertID
		time.Sleep(5 * time.Millisecond)
	}
	mustIntake(t, srv, rep, resolveBody("b"), "resolved")
	if resp := srv.Do(t, http.MethodPost, alertsPath+"/"+ids["d"]+"/acknowledge", responderToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("acknowledge: %d", resp.Status)
	}

	keys := func(page alertPage) string {
		var out []string
		for _, a := range page.Items {
			out = append(out, a.DedupKey)
		}
		return strings.Join(out, "")
	}
	all := listAlerts(t, srv, viewer, nil)
	if got := keys(all); got != "dcba" {
		t.Fatalf("all alerts = %q, want dcba (newest first)", got)
	}
	for name, tc := range map[string]struct {
		query url.Values
		want  string
	}{
		"status":          {url.Values{"status": {"triggered"}}, "ca"},
		"two statuses":    {url.Values{"status": {"triggered", "acknowledged"}}, "dca"},
		"severity":        {url.Values{"severity": {"critical"}}, "da"},
		"two severities":  {url.Values{"severity": {"critical", "info"}}, "dca"},
		"originKind":      {url.Values{"originKind": {"service"}}, "dcba"},
		"originKind none": {url.Values{"originKind": {"grafana"}}, ""},
		"app":             {url.Values{"app": {"reporter"}}, "ba"},
		"app 2":           {url.Values{"app": {"reporter2"}}, "dc"},
		"sourceId":        {url.Values{"sourceId": {uuid.NewString()}}, ""},
		"combined":        {url.Values{"app": {"reporter2"}, "severity": {"critical"}}, "d"},
	} {
		if got := keys(listAlerts(t, srv, viewer, tc.query)); got != tc.want {
			t.Errorf("filter %s: alerts = %q, want %q", name, got, tc.want)
		}
	}

	// from and to apply to firstTriggeredAt. from is inclusive. to is exclusive.
	var firstTimes []time.Time
	for _, id := range []string{ids["a"], ids["b"], ids["c"], ids["d"]} {
		var ts time.Time
		if err := srv.Pool(t).QueryRow(t.Context(), `SELECT first_triggered_at FROM alerts WHERE id = $1`, id).Scan(&ts); err != nil {
			t.Fatal(err)
		}
		firstTimes = append(firstTimes, ts)
	}
	from := firstTimes[1].UTC().Format(time.RFC3339Nano)
	to := firstTimes[3].UTC().Format(time.RFC3339Nano)
	if got := keys(listAlerts(t, srv, viewer, url.Values{"from": {from}, "to": {to}})); got != "cb" {
		t.Errorf("from and to: alerts = %q, want cb", got)
	}

	// Paging with a token: 2 pages of 2.
	page := listAlerts(t, srv, viewer, url.Values{"pageSize": {"2"}})
	if keys(page) != "dc" || page.NextPageToken == "" {
		t.Fatalf("first page = %q, token = %q", keys(page), page.NextPageToken)
	}
	next := listAlerts(t, srv, viewer, url.Values{"pageSize": {"2"}, "pageToken": {page.NextPageToken}})
	if keys(next) != "ba" || next.NextPageToken != "" {
		t.Fatalf("second page = %q, token = %q", keys(next), next.NextPageToken)
	}

	for name, query := range map[string]url.Values{
		"from after to":      {"from": {to}, "to": {from}},
		"app of 33 chars":    {"app": {strings.Repeat("a", 33)}},
		"sourceId not UUID":  {"sourceId": {"not-a-uuid"}},
		"unknown status":     {"status": {"open"}},
		"page size 0":        {"pageSize": {"0"}},
		"page size too big":  {"pageSize": {"201"}},
		"token with filters": {"status": {"resolved"}, "pageToken": {page.NextPageToken}},
		"token not valid":    {"pageToken": {"abc"}},
	} {
		resp := srv.Do(t, http.MethodGet, alertsPath+"?"+query.Encode(), viewer, nil)
		wantCode := "invalid_parameter"
		if strings.HasPrefix(name, "token") {
			wantCode = "invalid_page_token"
		}
		if resp.Status != http.StatusBadRequest || resp.Code(t) != wantCode {
			t.Errorf("%s: status = %d, body = %s, want 400 %s", name, resp.Status, resp.Body, wantCode)
		}
	}
	if n := count(t, srv, `SELECT count(*) FROM alerts`); n != 4 {
		t.Fatalf("%d alerts, want 4", n)
	}
}

// I15: the 6 alert source operations with all scopes, and the Grafana intake with
// no token, give 501 not_implemented.
func TestI15_NotImplemented(t *testing.T) {
	srv := started(t)
	admin := adminToken(t)
	id := uuid.NewString()
	for _, tc := range []struct {
		method, path string
		body         []byte
	}{
		{http.MethodGet, "/v1/alert-sources", nil},
		{http.MethodPost, "/v1/alert-sources", jsonBody(t, map[string]string{"name": "grafana-main", "kind": "grafana"})},
		{http.MethodGet, "/v1/alert-sources/" + id, nil},
		{http.MethodPatch, "/v1/alert-sources/" + id, jsonBody(t, map[string]string{"name": "other"})},
		{http.MethodDelete, "/v1/alert-sources/" + id, nil},
		{http.MethodPost, "/v1/alert-sources/" + id + "/rotate-token", jsonBody(t, map[string]int{"gracePeriodSeconds": 0})},
	} {
		resp := srv.Do(t, tc.method, tc.path, admin, tc.body)
		if resp.Status != http.StatusNotImplemented || resp.Code(t) != "not_implemented" {
			t.Errorf("%s %s: status = %d, body = %s", tc.method, tc.path, resp.Status, resp.Body)
		}
	}
	resp := srv.Do(t, http.MethodPost, "/v1/intake/grafana", "", jsonBody(t, map[string]any{"version": "1", "alerts": []any{}}))
	if resp.Status != http.StatusNotImplemented || resp.Code(t) != "not_implemented" {
		t.Errorf("grafana intake: status = %d, body = %s", resp.Status, resp.Body)
	}
}
