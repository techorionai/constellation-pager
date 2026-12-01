//go:build integration

package services_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/techorionai/constellation-platform-go/eventtypes"
	"github.com/techorionai/constellation-platform-go/retention"

	"github.com/techorionai/constellation-pager/api/openapi"
	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// I1: startup. /readyz is 503 while the events service is not available, and
// 200 after the manifest and the event types are published. Identity has the
// manifest of the app pager. The events catalog has the 5 types of the pager
// service.
func TestI1_Startup(t *testing.T) {
	// A proxy that is stopped makes the events service not available.
	proxy := env.NewTCPProxy(t, env.EventsAddr)
	proxy.Stop()
	srv := env.Start(t, testserver.WithConfigure(func(c *config.Config) { c.Events.URL = "http://" + proxy.Addr() }))
	if got := srv.Ready(); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz before the registration = %d, want 503", got)
	}
	if resp, err := http.Get(srv.AdminURL + "/livez"); err != nil || resp.StatusCode != http.StatusOK { //nolint:gosec,noctx // A test.
		t.Fatalf("/livez: %v", err)
	} else {
		_ = resp.Body.Close()
	}

	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	srv.WaitReady(t)

	// Identity knows the manifest: a token for the audience pager with the
	// scopes of the roles exists, and the API answers.
	if resp := srv.Do(t, http.MethodGet, alertsPath, viewerToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("the API answers %d after the start", resp.Status)
	}
	reg, err := eventtypes.Load(openapi.Files, openapi.PagerEventTypesPath)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, name := range reg.Types() {
		want[name] = true
	}
	catalog := env.DoEvents(t, "/v1/event-types?app=pager")
	var page struct {
		Items []struct {
			Type string `json:"type"`
			App  string `json:"app"`
		} `json:"items"`
	}
	catalog.JSON(t, &page)
	if len(page.Items) != 5 || len(want) != 5 {
		t.Fatalf("catalog = %+v, want 5 types", page.Items)
	}
	for _, it := range page.Items {
		if !want[it.Type] || it.App != "pager" {
			t.Errorf("unexpected catalog item %+v", it)
		}
	}
}

// I12: two instances start at the same time on one database. Each set of
// migrations runs one time. Both are ready.
func TestI12_ConcurrentStart(t *testing.T) {
	db := env.NewDB(t)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
		srvs []*testserver.Server
	)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv, err := env.StartE(t, testserver.WithDB(db))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			srvs = append(srvs, srv)
		}()
	}
	wg.Wait()
	for _, srv := range srvs {
		t.Cleanup(srv.Stop)
	}
	if len(errs) > 0 || len(srvs) != 2 {
		t.Fatalf("start errors: %v", errs)
	}
	for _, srv := range srvs {
		srv.WaitReady(t)
	}
	pool := db.Pool(t)
	for _, table := range []string{"platform_outbox_schema_migrations", "platform_audit_outbox_schema_migrations", "platform_secrets_schema_migrations", "schema_migrations"} {
		assertOneMigration(t, pool, table)
	}
	token := viewerToken(t)
	for _, srv := range srvs {
		if resp := srv.Do(t, http.MethodGet, alertsPath, token, nil); resp.Status != http.StatusOK {
			t.Fatalf("status = %d", resp.Status)
		}
	}
}

// assertOneMigration checks that the migrations table has one row for the
// current version, and that the version is not dirty.
func assertOneMigration(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	var n int
	var dirty bool
	err := pool.QueryRow(context.Background(), `SELECT count(*), coalesce(bool_or(dirty), false) FROM `+table).Scan(&n, &dirty)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	if n != 1 || dirty {
		t.Fatalf("%s has %d rows, dirty = %v", table, n, dirty)
	}
}

// I13: the retention job of the alerts deletes a resolved alert that is older
// than the period, and its activities. An open alert stays.
func TestI13_Retention(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) {
		c.Retention.Alerts = retention.Config{Interval: time.Minute, Period: time.Second, BatchSize: retention.DefaultBatchSize}
	}))
	token := reporterToken(t)
	resolved := mustIntake(t, srv, token, triggerBody("old"), "created")
	open := mustIntake(t, srv, token, triggerBody("open"), "created")
	mustIntake(t, srv, token, resolveBody("old"), "resolved")
	if _, err := srv.Pool(t).Exec(context.Background(),
		`UPDATE alerts SET resolved_at = now() - interval '1 hour' WHERE id = $1`, resolved.AlertID); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Pool(t).Exec(context.Background(),
		`UPDATE alerts SET first_triggered_at = now() - interval '1 hour' WHERE id = $1`, open.AlertID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for count(t, srv, `SELECT count(*) FROM alerts WHERE id = $1`, resolved.AlertID) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the resolved alert is not deleted after 3 minutes")
		}
		time.Sleep(time.Second)
	}
	if n := count(t, srv, `SELECT count(*) FROM alert_activities WHERE alert_id = $1`, resolved.AlertID); n != 0 {
		t.Errorf("the activities of the deleted alert = %d, want 0", n)
	}
	if n := count(t, srv, `SELECT count(*) FROM alerts WHERE id = $1`, open.AlertID); n != 1 {
		t.Errorf("the open alert is deleted")
	}
	if n := count(t, srv, `SELECT count(*) FROM alert_activities WHERE alert_id = $1`, open.AlertID); n != 1 {
		t.Errorf("the activities of the open alert = %d, want 1", n)
	}
}
