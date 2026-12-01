//go:build integration

package services_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// env is the shared containers of the package.
var env *testserver.Env

// spans keeps the finished spans of all services of the tests. TestMain installs
// it before the first service starts.
var spans *testserver.SpanCapture

// metricReader reads the metrics of all services of the tests.
var metricReader = sdkmetric.NewManualReader()

func TestMain(m *testing.M) {
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader)))
	spans = testserver.InstallSpanCapture()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	e, err := testserver.NewEnv(ctx)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "the test environment does not start: %v\n", err)
		os.Exit(1)
	}
	env = e
	code := m.Run()
	env.Close()
	os.Exit(code)
}

// Scopes of the contract.
const (
	alertCreate  = "pager:alert:create"
	alertRead    = "pager:alert:read"
	alertManage  = "pager:alert:manage"
	sourceRead   = "pager:source:read"
	sourceWrite  = "pager:source:write"
	channelRead  = "pager:channel:read"
	channelWrite = "pager:channel:write"
	apiAudience  = "pager"
	alertsPath   = "/v1/alerts"
	triggerError = "the trigger gives status %d, body = %s"
)

// started starts a service and waits until it is ready.
func started(t *testing.T, opts ...testserver.Option) *testserver.Server {
	t.Helper()
	srv := env.Start(t, opts...)
	srv.WaitReady(t)
	return srv
}

// reporterToken is a token of the client reporter-svc (app reporter, role
// pager:reporter).
func reporterToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "reporter-svc", apiAudience, alertCreate)
}

// reporter2Token is a token of the client reporter2-svc (app reporter2).
func reporter2Token(t *testing.T) string {
	t.Helper()
	return env.Token(t, "reporter2-svc", apiAudience, alertCreate)
}

// responderToken is a token of the client responder-svc (role pager:responder).
func responderToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "responder-svc", apiAudience, alertRead, alertManage)
}

// viewerToken is a token of the client viewer-svc (role pager:viewer).
func viewerToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "viewer-svc", apiAudience, alertRead, sourceRead, channelRead)
}

// adminToken is a token of the client admin-svc (role pager:admin).
func adminToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "admin-svc", apiAudience, alertCreate, alertRead, alertManage, sourceRead, sourceWrite, channelRead, channelWrite)
}

func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type principalJSON struct {
	PrincipalID   string `json:"principalId"`
	PrincipalType string `json:"principalType"`
}

type alertJSON struct {
	ID              string `json:"id"`
	Status          string `json:"status"`
	Severity        string `json:"severity"`
	Summary         string `json:"summary"`
	DedupKey        string `json:"dedupKey"`
	OccurrenceCount int    `json:"occurrenceCount"`
	Origin          struct {
		Kind     string `json:"kind"`
		App      string `json:"app"`
		SourceID string `json:"sourceId"`
	} `json:"origin"`
	Details *string           `json:"details"`
	Labels  map[string]string `json:"labels"`
	Links   []struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	} `json:"links"`
	Resource *struct {
		App  string `json:"app"`
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"resource"`
	AcknowledgedBy *principalJSON `json:"acknowledgedBy"`
	ResolvedBy     *struct {
		Kind          string `json:"kind"`
		PrincipalID   string `json:"principalId"`
		PrincipalType string `json:"principalType"`
	} `json:"resolvedBy"`
}

type alertPage struct {
	Items         []alertJSON `json:"items"`
	NextPageToken string      `json:"nextPageToken"`
}

type activityJSON struct {
	ID              string         `json:"id"`
	AlertID         string         `json:"alertId"`
	Kind            string         `json:"kind"`
	Actor           *principalJSON `json:"actor"`
	OccurrenceCount int            `json:"occurrenceCount"`
}

type activityPage struct {
	Items         []activityJSON `json:"items"`
	NextPageToken string         `json:"nextPageToken"`
}

type intakeResult struct {
	Outcome string `json:"outcome"`
	AlertID string `json:"alertId"`
}

type problem struct {
	Code   string `json:"code"`
	Status int    `json:"status"`
	Errors []struct {
		Field string `json:"field"`
		Code  string `json:"code"`
	} `json:"errors"`
}

func problemOf(t *testing.T, resp testserver.Response) problem {
	t.Helper()
	var p problem
	resp.JSON(t, &p)
	return p
}

// triggerBody is a valid body of a trigger.
func triggerBody(dedupKey string) map[string]any {
	return map[string]any{
		"action": "trigger", "dedupKey": dedupKey, "severity": "critical", "summary": "Summary of " + dedupKey,
		"labels": map[string]string{"host": "host-1"},
	}
}

func resolveBody(dedupKey string) map[string]any {
	return map[string]any{"action": "resolve", "dedupKey": dedupKey}
}

// intake sends an intake request and returns the response.
func intake(t *testing.T, srv *testserver.Server, token string, body map[string]any) testserver.Response {
	t.Helper()
	return srv.Do(t, http.MethodPost, alertsPath, token, jsonBody(t, body))
}

// mustIntake sends an intake request and checks the outcome and the status.
func mustIntake(t *testing.T, srv *testserver.Server, token string, body map[string]any, outcome string) intakeResult {
	t.Helper()
	resp := intake(t, srv, token, body)
	want := http.StatusOK
	if outcome == "created" {
		want = http.StatusCreated
	}
	if resp.Status != want {
		t.Fatalf("intake %v: status = %d, want %d, body = %s", body["action"], resp.Status, want, resp.Body)
	}
	var res intakeResult
	resp.JSON(t, &res)
	if res.Outcome != outcome {
		t.Fatalf("intake %v: outcome = %q, want %q", body["action"], res.Outcome, outcome)
	}
	return res
}

func getAlert(t *testing.T, srv *testserver.Server, token, id string) alertJSON {
	t.Helper()
	resp := srv.Do(t, http.MethodGet, alertsPath+"/"+id, token, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get alert: status = %d, body = %s", resp.Status, resp.Body)
	}
	var a alertJSON
	resp.JSON(t, &a)
	return a
}

func listActivities(t *testing.T, srv *testserver.Server, token, id string) []activityJSON {
	t.Helper()
	resp := srv.Do(t, http.MethodGet, alertsPath+"/"+id+"/activities", token, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list activities: status = %d, body = %s", resp.Status, resp.Body)
	}
	var page activityPage
	resp.JSON(t, &page)
	return page.Items
}

func listAlerts(t *testing.T, srv *testserver.Server, token string, query url.Values) alertPage {
	t.Helper()
	path := alertsPath
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	resp := srv.Do(t, http.MethodGet, path, token, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list alerts %s: status = %d, body = %s", path, resp.Status, resp.Body)
	}
	var page alertPage
	resp.JSON(t, &page)
	return page
}

// count returns the result of a query that selects one number in the database
// of the service.
func count(t *testing.T, srv *testserver.Server, query string, args ...any) int {
	t.Helper()
	var n int
	if err := srv.Pool(t).QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

// auditActions returns the audit entries of the stream that have the result.
func auditWith(t *testing.T, evs []testserver.CloudEvent, action, result string) []testserver.AuditEntry {
	t.Helper()
	var out []testserver.AuditEntry
	for _, e := range testserver.Audit(t, evs) {
		if (action == "" || e.Entry.Action == action) && (result == "" || e.Entry.Result == result) {
			out = append(out, e)
		}
	}
	return out
}

// eventsOfType returns the events of one type.
func eventsOfType(evs []testserver.CloudEvent, typ string) []testserver.CloudEvent {
	var out []testserver.CloudEvent
	for _, e := range evs {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func contains(s string, parts ...string) string {
	for _, p := range parts {
		if p != "" && strings.Contains(s, p) {
			return p
		}
	}
	return ""
}

// resetRateLimit deletes the intake counters of the apps. The tests of one
// package share one Valkey container and one key prefix, so a counter of an
// earlier test can be in its window.
func resetRateLimit(t *testing.T, apps ...string) {
	t.Helper()
	c := env.ValkeyAdmin(t)
	for _, app := range apps {
		if err := c.Do(context.Background(), c.B().Del().Key("pager:rl:intake:"+app).Build()).Error(); err != nil {
			t.Fatalf("delete the counter of %s: %v", app, err)
		}
	}
}

// metricSum returns the sum of the counter with the name and the attributes. The
// attributes of a data point must include all attributes in want. The metrics
// are for the whole process, so a test compares the value before and after.
func metricSum(t *testing.T, name string, want map[string]string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := metricReader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect the metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("the metric %s is not an integer sum", name)
			}
		points:
			for _, dp := range sum.DataPoints {
				for k, v := range want {
					if got, ok := dp.Attributes.Value(attribute.Key(k)); !ok || got.AsString() != v {
						continue points
					}
				}
				total += dp.Value
			}
		}
	}
	return total
}

// grafanaPath is the path of the Grafana intake.
const grafanaPath = "/v1/intake/grafana"

// sourcesPath is the path of the alert sources.
const sourcesPath = "/v1/alert-sources"

// readGrafana reads a payload file of resources/test/grafana.
func readGrafana(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../resources/test/grafana/" + name) //nolint:gosec // The name is a constant of a test.
	if err != nil {
		t.Fatalf("read the Grafana payload %s: %v", name, err)
	}
	return b
}

// withFingerprint returns the payload with the fingerprint of its first alert
// changed, so that a test makes its own alert.
func withFingerprint(t *testing.T, payload []byte, fingerprint string) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatal(err)
	}
	for _, a := range doc["alerts"].([]any) {
		a.(map[string]any)["fingerprint"] = fingerprint
	}
	return jsonBody(t, doc)
}

// sourceJSON is an alert source in an answer.
type sourceJSON struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	Kind                   string `json:"kind"`
	Description            string `json:"description"`
	DefaultSeverity        string `json:"defaultSeverity"`
	TokenHint              string `json:"tokenHint"`
	PreviousTokenExpiresAt string `json:"previousTokenExpiresAt"`
}

type sourceWithToken struct {
	Source sourceJSON `json:"source"`
	Token  string     `json:"token"`
}

// createSource creates an alert source with the admin token and returns it with
// its token.
func createSource(t *testing.T, srv *testserver.Server, name string) sourceWithToken {
	t.Helper()
	resp := srv.Do(t, http.MethodPost, sourcesPath, adminToken(t), jsonBody(t, map[string]any{"name": name, "kind": "grafana"}))
	if resp.Status != http.StatusCreated {
		t.Fatalf("create the source %s: status = %d, body = %s", name, resp.Status, resp.Body)
	}
	var out sourceWithToken
	resp.JSON(t, &out)
	return out
}

// grafana sends a Grafana request with the token. A token "" sends no header.
func grafana(t *testing.T, srv *testserver.Server, token string, body []byte) testserver.Response {
	t.Helper()
	return grafanaWith(t, srv, token, "application/json", body)
}

func grafanaWith(t *testing.T, srv *testserver.Server, token, contentType string, body []byte) testserver.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.PublicURL+grafanaPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("send the Grafana request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return testserver.Response{Status: resp.StatusCode, Header: resp.Header, Body: data}
}

// alertsOf lists the alerts of the origin kind with the viewer token.
func alertsOf(t *testing.T, srv *testserver.Server, kind string) []alertJSON {
	t.Helper()
	return listAlerts(t, srv, viewerToken(t), url.Values{"originKind": {kind}, "pageSize": {"200"}}).Items
}

// resetIntakeLimits deletes the counters of the Grafana intake limits, because
// all tests share one Valkey container and one key prefix.
func resetIntakeLimits(t *testing.T) {
	t.Helper()
	c := env.ValkeyAdmin(t)
	keys, err := c.Do(context.Background(), c.B().Keys().Pattern("pager:rl:intake-*").Build()).AsStrSlice()
	if err != nil {
		t.Fatalf("list the intake counters: %v", err)
	}
	for _, k := range keys {
		if err := c.Do(context.Background(), c.B().Del().Key(k).Build()).Error(); err != nil {
			t.Fatalf("delete the counter %s: %v", k, err)
		}
	}
}
