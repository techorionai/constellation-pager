//go:build integration

package services_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/services"
	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// I2 (plan 002): a Grafana payload with one firing alert, sent 3 times with the
// token, and then the same alert as resolved.
func TestI2_GrafanaGroupAndResolve(t *testing.T) {
	logger, _ := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	audits := env.NewStreamReader(t, testserver.AuditStream)
	accepted := metricSum(t, "constellation.pager.intake.requests", map[string]string{"kind": "grafana", "result": "accepted"})

	firing := readGrafana(t, "firing.json")
	for i := range 3 {
		resp := grafana(t, srv, src.Token, firing)
		if resp.Status != http.StatusNoContent || len(resp.Body) != 0 {
			t.Fatalf("firing %d: status = %d, body = %s", i, resp.Status, resp.Body)
		}
	}
	alerts := alertsOf(t, srv, "grafana")
	if len(alerts) != 1 {
		t.Fatalf("%d alerts, want 1", len(alerts))
	}
	a := alerts[0]
	if a.Status != "triggered" || a.OccurrenceCount != 3 || a.DedupKey != "5f3a0c2b9d1e7a44" || a.Severity != "critical" ||
		a.Summary != "Disk of host-17 is almost full" || a.Origin.Kind != "grafana" || a.Origin.SourceID != src.Source.ID {
		t.Fatalf("alert = %+v", a)
	}
	kinds := map[string]string{}
	for _, l := range a.Links {
		kinds[l.Kind] = l.URL
	}
	if len(kinds) != 4 || !strings.HasPrefix(kinds["generator"], "https://grafana.example.com/alerting/") || !strings.Contains(kinds["panel"], "viewPanel=2") {
		t.Fatalf("links = %+v", a.Links)
	}
	if a.Labels["instance"] != "host-17" || a.Labels["grafana_folder"] != "Infrastructure" {
		t.Fatalf("labels = %v", a.Labels)
	}

	resp := grafana(t, srv, src.Token, readGrafana(t, "resolved.json"))
	if resp.Status != http.StatusNoContent {
		t.Fatalf("resolved: status = %d, body = %s", resp.Status, resp.Body)
	}
	a = getAlert(t, srv, viewerToken(t), a.ID)
	if a.Status != "resolved" || a.ResolvedBy == nil || a.ResolvedBy.Kind != "origin" {
		t.Fatalf("alert after the resolve = %+v", a)
	}
	// A second resolved request changes nothing.
	if resp := grafana(t, srv, src.Token, readGrafana(t, "resolved.json")); resp.Status != http.StatusNoContent {
		t.Fatalf("second resolved: status = %d", resp.Status)
	}

	entries := auditWith(t, audits.WaitEvents(2), "", "success")
	if len(entries) != 2 || entries[0].Entry.Action != "pager:alert:trigger" || entries[1].Entry.Action != "pager:alert:resolve" {
		t.Fatalf("audit entries = %+v", entries)
	}
	for _, e := range entries {
		if e.Actor != "system" || e.ActorType != "service" || e.Entry.Details["sourceId"] != src.Source.ID || e.Entry.Details["token"] != "current" {
			t.Errorf("entry %s: actor = %s/%s, details = %v", e.Entry.Action, e.Actor, e.ActorType, e.Entry.Details)
		}
		if e.Entry.Target == nil || e.Entry.Target.ID != a.ID {
			t.Errorf("entry %s: target = %+v", e.Entry.Action, e.Entry.Target)
		}
	}
	if got := metricSum(t, "constellation.pager.intake.requests", map[string]string{"kind": "grafana", "result": "accepted"}) - accepted; got != 5 {
		t.Errorf("accepted requests = %d, want 5", got)
	}
}

// A Grafana request with a status that is not firing and not resolved gives 400
// and changes no alert, also for the alerts before it in the same request. The
// severity label and the source default give the severity.
func TestI2_GrafanaSeverityAndBadStatus(t *testing.T) {
	srv := started(t)
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	if resp := srv.Do(t, http.MethodPatch, sourcesPath+"/"+src.Source.ID, adminToken(t), jsonBody(t, map[string]any{"defaultSeverity": "info"})); resp.Status != http.StatusOK {
		t.Fatalf("update: %d", resp.Status)
	}
	body := jsonBody(t, map[string]any{"version": "1", "alerts": []map[string]any{
		{"status": "firing", "fingerprint": "aa", "labels": map[string]string{"alertname": "NoSeverity"}},
		{"status": "firing", "fingerprint": "bb", "labels": map[string]string{"alertname": "Warn", "severity": "WARNING"}},
	}})
	if resp := grafana(t, srv, src.Token, body); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	got := map[string]string{}
	for _, a := range alertsOf(t, srv, "grafana") {
		got[a.DedupKey] = a.Severity
	}
	if got["aa"] != "info" || got["bb"] != "warning" {
		t.Fatalf("severities = %v, want info and warning", got)
	}
	bad := jsonBody(t, map[string]any{"version": "1", "alerts": []map[string]any{
		{"status": "firing", "fingerprint": "cc", "labels": map[string]string{"alertname": "New"}},
		{"status": "pending", "fingerprint": "dd"},
	}})
	resp := grafana(t, srv, src.Token, bad)
	if resp.Status != http.StatusBadRequest || resp.Code(t) != "invalid_alert_payload" {
		t.Fatalf("bad status: status = %d, body = %s", resp.Status, resp.Body)
	}
	if n := count(t, srv, `SELECT count(*) FROM alerts`); n != 2 {
		t.Fatalf("%d alerts, want 2 (the refused request kept no change)", n)
	}
}

type testClock struct{ v atomic.Int64 }

func newTestClock() *testClock {
	c := &testClock{}
	c.v.Store(time.Now().UnixNano())
	return c
}
func (c *testClock) Now() time.Time          { return time.Unix(0, c.v.Load()).UTC() }
func (c *testClock) Advance(d time.Duration) { c.v.Add(int64(d)) }

// I3 (plan 002): after a rotation the old token and the new token work. After the
// end of the grace period (a test clock), the old token gives 401.
func TestI3_RotationGracePeriod(t *testing.T) {
	clock := newTestClock()
	srv := started(t, testserver.WithClock(clock.Now))
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	audits := env.NewStreamReader(t, testserver.AuditStream)
	payload := readGrafana(t, "firing.json")

	resp := srv.Do(t, http.MethodPost, sourcesPath+"/"+src.Source.ID+"/rotate-token", adminToken(t), nil)
	var rotated sourceWithToken
	resp.JSON(t, &rotated)
	if resp.Status != http.StatusOK {
		t.Fatalf("rotate: status = %d, body = %s", resp.Status, resp.Body)
	}
	if r := grafana(t, srv, src.Token, withFingerprint(t, payload, "a1")); r.Status != http.StatusNoContent {
		t.Fatalf("old token inside the grace period: status = %d, body = %s", r.Status, r.Body)
	}
	if r := grafana(t, srv, rotated.Token, withFingerprint(t, payload, "a2")); r.Status != http.StatusNoContent {
		t.Fatalf("new token: status = %d, body = %s", r.Status, r.Body)
	}
	clock.Advance(25 * time.Hour)
	if r := grafana(t, srv, src.Token, withFingerprint(t, payload, "a3")); r.Status != http.StatusUnauthorized || r.Code(t) != "invalid_intake_token" {
		t.Fatalf("old token after the grace period: status = %d, body = %s", r.Status, r.Body)
	}
	if r := grafana(t, srv, rotated.Token, withFingerprint(t, payload, "a4")); r.Status != http.StatusNoContent {
		t.Fatalf("new token after the grace period: status = %d", r.Status)
	}
	// The audit entry of the first alert says that the token was the previous one.
	tokens := map[string]string{}
	for _, e := range auditWith(t, audits.WaitEvents(4), "pager:alert:trigger", "success") {
		tokens[e.Entry.Details["dedupKey"].(string)] = e.Entry.Details["token"].(string)
	}
	if tokens["a1"] != "previous" || tokens["a2"] != "current" || tokens["a4"] != "current" {
		t.Fatalf("tokens in the audit entries = %v", tokens)
	}
}

// I4 (plan 002): no header, a Basic scheme, an unknown token, and the token of a
// deleted source give 401 invalid_intake_token. No audit entry exists. The metric
// of the refusals grows by 4, and the security log has 4 records with a reason
// and no token.
func TestI4_RefusedTokens(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	gone := createSource(t, srv, "gone")
	if resp := srv.Do(t, http.MethodDelete, sourcesPath+"/"+gone.Source.ID, adminToken(t), nil); resp.Status != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.Status)
	}
	time.Sleep(2 * time.Second)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	refused := metricSum(t, "constellation.pager.intake.refused", nil)
	unknown, _ := domain.NewToken()
	payload := readGrafana(t, "firing.json")

	for name, tc := range map[string]struct{ header string }{
		"no header":      {""},
		"Basic scheme":   {"Basic " + base64.StdEncoding.EncodeToString([]byte("a:"+src.Token))},
		"unknown token":  {"Bearer " + unknown},
		"deleted source": {"Bearer " + gone.Token},
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.PublicURL+grafanaPath, strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: status = %d, WWW-Authenticate = %q", name, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
	if got := metricSum(t, "constellation.pager.intake.refused", nil) - refused; got != 4 {
		t.Errorf("refused metric grew by %d, want 4", got)
	}
	if n := strings.Count(capture.Text(), "an intake request was refused"); n != 4 {
		t.Errorf("%d security log records, want 4", n)
	}
	for _, secret := range []string{src.Token, unknown, gone.Token, src.Token[4:]} {
		if strings.Contains(capture.Text(), secret) {
			t.Errorf("the log has a token")
		}
	}
	if !strings.Contains(capture.Text(), `"reason":"unknown"`) {
		t.Error("the log records have no reason")
	}
	if evs := audits.Settle(2 * time.Second); len(evs) != 0 {
		t.Errorf("%d audit entries after the refused requests, want 0: %+v", len(evs), evs)
	}
	if n := count(t, srv, `SELECT count(*) FROM alerts`); n != 0 {
		t.Errorf("%d alerts, want 0", n)
	}
}

// I5 (plan 002): a payload version 2, 101 alerts, invalid JSON, and a body of 2 MiB.
func TestI5_RefusedPayloads(t *testing.T) {
	srv := started(t)
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	refused := metricSum(t, "constellation.pager.intake.refused", nil)

	alerts := make([]map[string]any, 101)
	for i := range alerts {
		alerts[i] = map[string]any{"status": "firing", "fingerprint": strconv.Itoa(i)}
	}
	for _, tc := range []struct {
		name string
		body []byte
		ct   string
		want int
		code string
	}{
		{"version 2", jsonBody(t, map[string]any{"version": "2", "alerts": []any{}}), "application/json", 422, "unsupported_payload_version"},
		{"101 alerts", jsonBody(t, map[string]any{"version": "1", "alerts": alerts}), "application/json", 422, "too_many_alerts"},
		{"invalid JSON", []byte("{not json"), "application/json", 400, "invalid_alert_payload"},
		{"2 MiB", []byte(strings.Repeat("x", 2<<20)), "application/json", 413, "content_too_large"},
		{"text/plain", jsonBody(t, map[string]any{"version": "1", "alerts": []any{}}), "text/plain", 415, "unsupported_media_type"},
	} {
		resp := grafanaWith(t, srv, src.Token, tc.ct, tc.body)
		if resp.Status != tc.want || resp.Code(t) != tc.code {
			t.Errorf("%s: status = %d, body = %.200s, want %d %s", tc.name, resp.Status, resp.Body, tc.want, tc.code)
		}
	}
	if n := count(t, srv, `SELECT count(*) FROM alerts`); n != 0 {
		t.Errorf("%d alerts, want 0", n)
	}
	if got := metricSum(t, "constellation.pager.intake.refused", nil) - refused; got != 5 {
		t.Errorf("refused metric grew by %d, want 5", got)
	}
}

// I6 (plan 002): with a source limit of 3, 4 valid requests give 3 times 204 and
// then 429. With an IP limit of 3, 4 requests with a bad token give 3 times 401
// and then 429. Each 429 has Retry-After, the code rate_limited, the no-store
// headers, and no limit value in the body.
func TestI6_IntakeRateLimits(t *testing.T) {
	check429 := func(resp testserver.Response) {
		t.Helper()
		secs, err := strconv.Atoi(resp.Header.Get("Retry-After"))
		if resp.Status != http.StatusTooManyRequests || resp.Code(t) != "rate_limited" || err != nil || secs < 1 || secs > 60 {
			t.Fatalf("429: status = %d, Retry-After = %q, body = %s", resp.Status, resp.Header.Get("Retry-After"), resp.Body)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Pragma") != "no-cache" {
			t.Errorf("429 has no no-store headers")
		}
		if bad := contains(string(resp.Body), "intake-ip", "intake-source", "127.0.0.1", "::1", `"3"`, "limit"); bad != "" {
			t.Errorf("the 429 body has %q: %s", bad, resp.Body)
		}
	}
	payload := readGrafana(t, "firing.json")

	srv := started(t, testserver.WithConfigure(func(c *config.Config) { c.Intake.SourceRateLimitPerMinute = 3 }))
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	for i := range 3 {
		if resp := grafana(t, srv, src.Token, payload); resp.Status != http.StatusNoContent {
			t.Fatalf("request %d: status = %d, body = %s", i, resp.Status, resp.Body)
		}
	}
	check429(grafana(t, srv, src.Token, payload))

	ipSrv := started(t, testserver.WithConfigure(func(c *config.Config) { c.Intake.IPRateLimitPerMinute = 3 }))
	resetIntakeLimits(t)
	for i := range 3 {
		if resp := grafana(t, ipSrv, "pgi_bad", payload); resp.Status != http.StatusUnauthorized {
			t.Fatalf("bad token %d: status = %d, body = %s", i, resp.Status, resp.Body)
		}
	}
	check429(grafana(t, ipSrv, "pgi_bad", payload))
	resetIntakeLimits(t)
}

// I10 (plan 002): the no-store headers on the intake responses 204, 400, 401, 413,
// 415, 422, and 429, and on the source responses. No response is 501.
func TestI10_NoStoreOnIntakeAndSources(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) { c.Intake.SourceRateLimitPerMinute = 5 }))
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	valid := readGrafana(t, "firing.json")
	v2 := jsonBody(t, map[string]any{"version": "2", "alerts": []any{}})
	cases := []struct {
		name string
		resp testserver.Response
		want int
	}{
		{"204", grafana(t, srv, src.Token, valid), 204},
		{"400", grafana(t, srv, src.Token, []byte("{")), 400},
		{"401", grafana(t, srv, "pgi_bad", valid), 401},
		{"413", grafana(t, srv, src.Token, []byte(strings.Repeat("x", 2<<20))), 413},
		{"415", grafanaWith(t, srv, src.Token, "text/plain", valid), 415},
		{"422", grafana(t, srv, src.Token, v2), 422},
		{"204 again", grafana(t, srv, src.Token, valid), 204},
		{"429", grafana(t, srv, src.Token, valid), 429},
		{"source 200", srv.Do(t, http.MethodGet, sourcesPath, viewerToken(t), nil), 200},
		{"source 404", srv.Do(t, http.MethodGet, sourcesPath+"/00000000-0000-7000-8000-000000000000", viewerToken(t), nil), 404},
		{"source 401", srv.Do(t, http.MethodGet, sourcesPath, "", nil), 401},
		{"source 403", srv.Do(t, http.MethodPost, sourcesPath, viewerToken(t), jsonBody(t, map[string]any{"name": "x", "kind": "grafana"})), 403},
		{"source 409", srv.Do(t, http.MethodPost, sourcesPath, adminToken(t), jsonBody(t, map[string]any{"name": "grafana", "kind": "grafana"})), 409},
		{"source 422", srv.Do(t, http.MethodPost, sourcesPath, adminToken(t), jsonBody(t, map[string]any{"name": "X", "kind": "grafana"})), 422},
		{"source 204", srv.Do(t, http.MethodDelete, sourcesPath+"/"+src.Source.ID, adminToken(t), nil), 204},
	}
	for _, tc := range cases {
		if tc.resp.Status != tc.want {
			t.Errorf("%s: status = %d, want %d, body = %.200s", tc.name, tc.resp.Status, tc.want, tc.resp.Body)
		}
		if tc.resp.Header.Get("Cache-Control") != "no-store" || tc.resp.Header.Get("Pragma") != "no-cache" {
			t.Errorf("%s: Cache-Control = %q, Pragma = %q", tc.name, tc.resp.Header.Get("Cache-Control"), tc.resp.Header.Get("Pragma"))
		}
		if tc.resp.Status == http.StatusNotImplemented {
			t.Errorf("%s: the response is 501", tc.name)
		}
	}
}

// I11 (plan 002): the logs and the spans of the source operations and of the intake
// have no token, no hash of a token, no summary, and no label value.
func TestI11_NoSecretsInIntakeLogsAndSpans(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	resetIntakeLimits(t)
	src := createSource(t, srv, "grafana")
	rotated := srv.Do(t, http.MethodPost, sourcesPath+"/"+src.Source.ID+"/rotate-token", adminToken(t), nil)
	var rot sourceWithToken
	rotated.JSON(t, &rot)

	const summary, labelValue, description = "summary-i11-3f9a1c", "label-value-i11-7b2d41", "description-i11-8e5c20"
	body := jsonBody(t, map[string]any{"version": "1", "alerts": []map[string]any{{
		"status": "firing", "fingerprint": "ab12",
		"labels":      map[string]string{"alertname": "X", "host": labelValue},
		"annotations": map[string]string{"summary": summary, "description": description},
	}}})
	grafana(t, srv, src.Token, body)
	grafana(t, srv, rot.Token, body)
	grafana(t, srv, "pgi_unknown_token_i11_abcdefghijklmnopqrstuvwxyz0", body)
	grafana(t, srv, rot.Token, []byte("{"))
	time.Sleep(time.Second)

	needles := []string{src.Token, rot.Token, src.Token[4:], rot.Token[4:], summary, labelValue, description}
	for _, tok := range []string{src.Token, rot.Token} {
		sum := sha256.Sum256([]byte(tok))
		needles = append(needles, hex.EncodeToString(sum[:]), base64.StdEncoding.EncodeToString(sum[:]), base64.RawURLEncoding.EncodeToString(sum[:]))
	}
	for name, text := range map[string]string{"logs": capture.Text(), "spans": spans.Text()} {
		if n := contains(text, needles...); n != "" {
			t.Errorf("the %s have %q", name, n)
		}
	}
}

// I9 (plan 002): the import runs 2 times with the same token, and then with a new
// token. One source exists with the default severity critical. The audit has one
// create entry and one rotate_token entry with the actor operator. The first token
// gives 401 after the change, and the new token gives 204. After an API rotation,
// an import of a third token stops the previous token at once.
func TestI9_ImportAlertSource(t *testing.T) {
	srv := started(t)
	resetIntakeLimits(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	ctx := context.Background()
	payload := readGrafana(t, "firing.json")
	t1, _ := domain.NewToken()
	t2, _ := domain.NewToken()
	t3, _ := domain.NewToken()
	imp := func(token string) string {
		t.Helper()
		got, err := services.ImportAlertSource(ctx, srv.Config, "grafana", domain.SourceGrafana, token)
		if err != nil {
			t.Fatalf("import: %v", err)
		}
		return got
	}

	if got := imp(t1); got != "created" {
		t.Fatalf("first import = %s", got)
	}
	if r := grafana(t, srv, t1, withFingerprint(t, payload, "i1")); r.Status != http.StatusNoContent {
		t.Fatalf("the imported token: status = %d, body = %s", r.Status, r.Body)
	}
	if got := imp(t1); got != "unchanged" {
		t.Fatalf("second import = %s", got)
	}
	if got := imp(t2); got != "rotated" {
		t.Fatalf("third import = %s", got)
	}
	if n := count(t, srv, `SELECT count(*) FROM alert_sources WHERE default_severity = 'critical' AND description IS NULL`); n != 1 {
		t.Fatalf("%d sources, want 1 with the default severity critical", n)
	}
	if n := count(t, srv, `SELECT count(*) FROM alert_sources`); n != 1 {
		t.Fatalf("%d sources, want 1", n)
	}
	if r := grafana(t, srv, t1, withFingerprint(t, payload, "i2")); r.Status != http.StatusUnauthorized {
		t.Fatalf("the first token after the change: status = %d", r.Status)
	}
	if r := grafana(t, srv, t2, withFingerprint(t, payload, "i3")); r.Status != http.StatusNoContent {
		t.Fatalf("the new token: status = %d, body = %s", r.Status, r.Body)
	}

	// 2 audit entries of the import, with the actor operator. The intake wrote 2
	// more entries (alerts i1 and i3).
	entries := audits.WaitEvents(4)
	var create, rotate int
	for _, e := range auditWith(t, entries, "", "success") {
		switch e.Entry.Action {
		case "pager:alert_source:create":
			create++
		case "pager:alert_source:rotate_token":
			rotate++
		default:
			continue
		}
		if e.Actor != "operator" || e.ActorType != "service" {
			t.Errorf("entry %s has the actor %s/%s, want operator", e.Entry.Action, e.Actor, e.ActorType)
		}
		if b, _ := json.Marshal(e); strings.Contains(string(b), t1[4:]) || strings.Contains(string(b), t2[4:]) {
			t.Errorf("entry %s has a token", e.Entry.Action)
		}
	}
	if create != 1 || rotate != 1 {
		t.Fatalf("create entries = %d, rotate entries = %d, want 1 and 1", create, rotate)
	}

	// An API rotation keeps t2 as the previous token. The import of t3 clears it.
	var id string
	if err := srv.Pool(t).QueryRow(ctx, `SELECT id::text FROM alert_sources WHERE name = 'grafana'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	resp := srv.Do(t, http.MethodPost, sourcesPath+"/"+id+"/rotate-token", adminToken(t), nil)
	var api sourceWithToken
	resp.JSON(t, &api)
	if resp.Status != http.StatusOK {
		t.Fatalf("rotate: status = %d, body = %s", resp.Status, resp.Body)
	}
	if r := grafana(t, srv, t2, withFingerprint(t, payload, "i4")); r.Status != http.StatusNoContent {
		t.Fatalf("the previous token after the API rotation: status = %d", r.Status)
	}
	if got := imp(t3); got != "rotated" {
		t.Fatalf("import of the third token = %s", got)
	}
	for name, tok := range map[string]string{"t2": t2, "api": api.Token} {
		if r := grafana(t, srv, tok, withFingerprint(t, payload, "i5")); r.Status != http.StatusUnauthorized {
			t.Errorf("token %s after the import: status = %d, want 401", name, r.Status)
		}
	}
	if r := grafana(t, srv, t3, withFingerprint(t, payload, "i6")); r.Status != http.StatusNoContent {
		t.Fatalf("the third token: status = %d", r.Status)
	}
}
