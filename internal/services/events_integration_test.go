//go:build integration

package services_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/techorionai/constellation-platform-go/retention"
	"github.com/techorionai/constellation-platform-go/streams"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

const (
	evDisabled = "events.webhook_endpoint.disabled"
	evEnabled  = "events.webhook_endpoint.enabled"
	evDeleted  = "events.webhook_endpoint.deleted"
	consumed   = "constellation.pager.events.consumed"
)

// platformAlerts returns the alerts of the origin kind platform_event.
func platformAlerts(t *testing.T, srv *testserver.Server) map[string]alertJSON {
	t.Helper()
	out := map[string]alertJSON{}
	for _, a := range alertsOf(t, srv, "platform_event") {
		out[a.DedupKey] = a
	}
	return out
}

// waitFor runs the check until it is true. It fails the test after 30 seconds.
func waitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not true after 30 seconds", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// I7 (plan 002): a failing endpoint gives an alert. The same event again changes
// nothing. An admin disable gives no alert. An enabled event resolves the alert.
func TestI7_EndpointEvents(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	endpointA, endpointB := uuid.NewString(), uuid.NewString()
	before := func(typ, outcome string) int64 {
		return metricSum(t, consumed, map[string]string{"type": typ, "outcome": outcome})
	}
	created, duplicate, ignored, resolved := before(evDisabled, "created"), before(evDisabled, "duplicate"),
		before(evDisabled, "ignored"), before(evEnabled, "resolved")

	now := time.Now()
	idA := uuid.NewString()
	env.PublishEvent(t, evDisabled, idA, now.Add(-30*time.Second), map[string]any{"endpointId": endpointA, "reason": "failing"})
	waitFor(t, "the alert of endpoint A", func() bool { return len(platformAlerts(t, srv)) == 1 })
	env.PublishEvent(t, evDisabled, idA, now.Add(-30*time.Second), map[string]any{"endpointId": endpointA, "reason": "failing"})
	env.PublishEvent(t, evDisabled, uuid.NewString(), now.Add(-20*time.Second), map[string]any{"endpointId": endpointB, "reason": "admin"})
	waitFor(t, "the duplicate and the admin event", func() bool {
		return before(evDisabled, "duplicate") == duplicate+1 && before(evDisabled, "ignored") == ignored+1
	})

	alerts := platformAlerts(t, srv)
	a, ok := alerts["webhook_endpoint:"+endpointA]
	if !ok || len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want one alert for endpoint A", alerts)
	}
	if a.Status != "triggered" || a.OccurrenceCount != 1 || a.Severity != "warning" || a.Origin.Kind != "platform_event" ||
		a.Origin.App != "events" || a.Resource == nil || a.Resource.App != "events" || a.Resource.Type != "webhook_endpoint" ||
		a.Resource.ID != endpointA || a.Summary != "A webhook endpoint was disabled after repeated delivery failures." {
		t.Fatalf("alert = %+v", a)
	}

	env.PublishEvent(t, evEnabled, uuid.NewString(), now.Add(-10*time.Second), map[string]any{"endpointId": endpointA})
	waitFor(t, "the resolve of endpoint A", func() bool {
		return platformAlerts(t, srv)["webhook_endpoint:"+endpointA].Status == "resolved"
	})
	a = platformAlerts(t, srv)["webhook_endpoint:"+endpointA]
	if a.ResolvedBy == nil || a.ResolvedBy.Kind != "origin" {
		t.Fatalf("alert after the resolve = %+v", a)
	}

	entries := auditWith(t, audits.WaitEvents(2), "", "success")
	if len(entries) != 2 || entries[0].Entry.Action != "pager:alert:trigger" || entries[1].Entry.Action != "pager:alert:resolve" {
		t.Fatalf("audit entries = %+v", entries)
	}
	for _, e := range entries {
		if e.Actor != "system" || e.Entry.Details["eventSource"] != "/events" || e.Entry.Details["eventId"] == nil {
			t.Errorf("entry %s: actor = %s, details = %v", e.Entry.Action, e.Actor, e.Entry.Details)
		}
	}
	for _, c := range []struct {
		typ, outcome string
		was          int64
	}{{evDisabled, "created", created}, {evDisabled, "duplicate", duplicate}, {evDisabled, "ignored", ignored}, {evEnabled, "resolved", resolved}} {
		if got := before(c.typ, c.outcome); got != c.was+1 {
			t.Errorf("the metric of %s %s grew by %d, want 1", c.typ, c.outcome, got-c.was)
		}
	}
	if n := count(t, srv, `SELECT count(*) FROM processed_events`); n != 3 {
		t.Errorf("%d processed events, want 3", n)
	}
}

// A deleted endpoint resolves its alert too. A failing endpoint with the reason
// gone gives its own text.
func TestI7_DeletedAndGone(t *testing.T) {
	srv := started(t)
	endpoint := uuid.NewString()
	now := time.Now()
	env.PublishEvent(t, evDisabled, uuid.NewString(), now.Add(-30*time.Second), map[string]any{"endpointId": endpoint, "reason": "gone"})
	waitFor(t, "the alert", func() bool { return len(platformAlerts(t, srv)) == 1 })
	a := platformAlerts(t, srv)["webhook_endpoint:"+endpoint]
	if a.Summary != "A webhook endpoint was disabled because the receiver answered 410 Gone." {
		t.Fatalf("summary = %q", a.Summary)
	}
	env.PublishEvent(t, evDeleted, uuid.NewString(), now.Add(-10*time.Second), map[string]any{"endpointId": endpoint})
	waitFor(t, "the resolve", func() bool { return platformAlerts(t, srv)["webhook_endpoint:"+endpoint].Status == "resolved" })
}

// I8 (plan 002): a disabled event while PostgreSQL is not available stays pending.
// After PostgreSQL is back, the alert exists.
func TestI8_EventWhileDatabaseIsDown(t *testing.T) {
	const group = "pager.i8"
	db := env.NewDB(t)
	proxy, proxied := env.NewProxy(t, db)
	srv := started(t, testserver.WithDB(proxied), testserver.WithEventGroup(group, "$"),
		testserver.WithConsumerOptions(func(o *streams.ConsumerOptions) {
			o.ClaimIdle = 500 * time.Millisecond
			o.Block = 200 * time.Millisecond
		}))
	// A second pool to the real database reads the result while the proxy is down.
	direct := db.Pool(t)
	endpoint := uuid.NewString()

	proxy.Stop()
	env.PublishEvent(t, evDisabled, uuid.NewString(), time.Now().Add(-time.Minute), map[string]any{"endpointId": endpoint, "reason": "failing"})
	admin := env.ValkeyAdmin(t)
	waitFor(t, "a pending message", func() bool {
		res, err := admin.Do(context.Background(), admin.B().Xpending().Key(testserver.InboundStream).Group(group).Build()).ToArray()
		if err != nil || len(res) == 0 {
			return false
		}
		n, _ := res[0].AsInt64()
		return n >= 1
	})
	time.Sleep(time.Second)
	var n int
	if err := direct.QueryRow(context.Background(), `SELECT count(*) FROM alerts`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("alerts while the database is down: %d, %v", n, err)
	}

	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the alert after the start of the database", func() bool {
		return len(platformAlerts(t, srv)) == 1
	})
	waitFor(t, "no pending message", func() bool {
		res, err := admin.Do(context.Background(), admin.B().Xpending().Key(testserver.InboundStream).Group(group).Build()).ToArray()
		if err != nil || len(res) == 0 {
			return false
		}
		n, _ := res[0].AsInt64()
		return n == 0
	})
	if resp := srv.Do(t, http.MethodGet, alertsPath, viewerToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("list: %d", resp.Status)
	}
}

// I12 (plan 002): 2 instances consume the same events. A duplicate gives no second
// alert and no second activity. Endpoint C gets its enabled event (time T2) before
// its disabled event (time T1, earlier than T2): no alert is open for C.
func TestI12_TwoInstancesAndOrder(t *testing.T) {
	const group = "pager.i12"
	db := env.NewDB(t)
	first := env.Start(t, testserver.WithDB(db), testserver.WithEventGroup(group, "$"))
	second := env.Start(t, testserver.WithDB(db), testserver.WithEventGroup(group, "$"))
	first.WaitReady(t)
	second.WaitReady(t)
	endpointA, endpointC := uuid.NewString(), uuid.NewString()
	now := time.Now()

	idA := uuid.NewString()
	for range 3 {
		env.PublishEvent(t, evDisabled, idA, now.Add(-2*time.Minute), map[string]any{"endpointId": endpointA, "reason": "failing"})
	}
	waitFor(t, "the alert of A", func() bool { return len(platformAlerts(t, first)) == 1 })

	t1, t2 := now.Add(-90*time.Second), now.Add(-60*time.Second)
	env.PublishEvent(t, evEnabled, uuid.NewString(), t2, map[string]any{"endpointId": endpointC})
	waitFor(t, "the enabled event of C", func() bool {
		return count(t, first, `SELECT count(*) FROM webhook_endpoint_states WHERE endpoint_id = $1`, endpointC) == 1
	})
	env.PublishEvent(t, evDisabled, uuid.NewString(), t1, map[string]any{"endpointId": endpointC, "reason": "failing"})
	waitFor(t, "the old disabled event of C", func() bool {
		return count(t, first, `SELECT count(*) FROM processed_events`) == 3
	})
	time.Sleep(2 * time.Second)

	alerts := platformAlerts(t, first)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want only the alert of A", alerts)
	}
	a := alerts["webhook_endpoint:"+endpointA]
	if a.OccurrenceCount != 1 || a.Status != "triggered" {
		t.Fatalf("alert A = %+v", a)
	}
	if acts := listActivities(t, first, viewerToken(t), a.ID); len(acts) != 1 {
		t.Errorf("%d activities of A, want 1", len(acts))
	}
	if n := count(t, first, `SELECT count(*) FROM alerts WHERE status <> 'resolved'`); n != 1 {
		t.Errorf("%d open alerts, want 1", n)
	}
}

// I13 (plan 002): the retention job deletes the old rows of the processed events
// and of the endpoint states. The new rows stay.
func TestI13_ProcessedEventsRetention(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) {
		c.Retention.ProcessedEvents = retention.Config{Interval: time.Minute, Period: time.Second, BatchSize: retention.DefaultBatchSize}
	}))
	ctx := context.Background()
	pool := srv.Pool(t)
	for _, sql := range []string{
		`INSERT INTO processed_events (event_source, event_id, processed_at) VALUES ('/events', 'old', now() - interval '1 hour')`,
		`INSERT INTO processed_events (event_source, event_id, processed_at) VALUES ('/events', 'new', now() + interval '1 hour')`,
		`INSERT INTO webhook_endpoint_states (endpoint_id, last_event_type, last_event_time, updated_at)
			VALUES ('old', 'events.webhook_endpoint.enabled', now(), now() - interval '1 hour')`,
		`INSERT INTO webhook_endpoint_states (endpoint_id, last_event_type, last_event_time, updated_at)
			VALUES ('new', 'events.webhook_endpoint.enabled', now(), now() + interval '1 hour')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(3 * time.Minute)
	for count(t, srv, `SELECT count(*) FROM processed_events`)+count(t, srv, `SELECT count(*) FROM webhook_endpoint_states`) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("the old rows are not deleted after 3 minutes")
		}
		time.Sleep(time.Second)
	}
	if n := count(t, srv, `SELECT count(*) FROM processed_events WHERE event_id = 'new'`); n != 1 {
		t.Errorf("the new processed event is deleted")
	}
	if n := count(t, srv, `SELECT count(*) FROM webhook_endpoint_states WHERE endpoint_id = 'new'`); n != 1 {
		t.Errorf("the new endpoint state is deleted")
	}
}
