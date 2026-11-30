//go:build integration

package services_test

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// I2: the reporter triggers one dedupKey 3 times. The results are created,
// grouped, and grouped with one alertId. The alert has an occurrenceCount of 3,
// one activity with an occurrenceCount of 1, one audit entry, and one event
// pager.alert.triggered.
func TestI2_TriggerAndGroup(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	events := env.NewStreamReader(t, testserver.EventStream)
	token := reporterToken(t)

	first := mustIntake(t, srv, token, triggerBody("disk-full"), "created")
	second := mustIntake(t, srv, token, triggerBody("disk-full"), "grouped")
	third := mustIntake(t, srv, token, triggerBody("disk-full"), "grouped")
	if first.AlertID == "" || second.AlertID != first.AlertID || third.AlertID != first.AlertID {
		t.Fatalf("alert IDs = %q, %q, %q", first.AlertID, second.AlertID, third.AlertID)
	}

	viewer := viewerToken(t)
	a := getAlert(t, srv, viewer, first.AlertID)
	if a.OccurrenceCount != 3 || a.Status != "triggered" || a.Origin.Kind != "service" || a.Origin.App != "reporter" || a.Severity != "critical" {
		t.Fatalf("alert = %+v", a)
	}
	acts := listActivities(t, srv, viewer, first.AlertID)
	if len(acts) != 1 || acts[0].Kind != "triggered" || acts[0].OccurrenceCount != 1 {
		t.Fatalf("activities = %+v", acts)
	}

	evs := events.WaitEvents(1)
	triggered := eventsOfType(evs, "pager.alert.triggered")
	if len(triggered) != 1 || triggered[0].Subject != "alerts/"+first.AlertID {
		t.Fatalf("events = %+v", evs)
	}
	entries := auditWith(t, audits.WaitEvents(1), "pager:alert:trigger", "success")
	if len(entries) != 1 || entries[0].Entry.Target == nil || entries[0].Entry.Target.ID != first.AlertID {
		t.Fatalf("audit entries = %+v", entries)
	}
	// A grouped trigger writes no more entries and no more events.
	time.Sleep(time.Second)
	if n := len(auditWith(t, audits.Events(), "pager:alert:trigger", "")); n != 1 {
		t.Errorf("%d trigger audit entries, want 1", n)
	}
	if n := len(eventsOfType(events.Events(), "pager.alert.triggered")); n != 1 {
		t.Errorf("%d trigger events, want 1", n)
	}
}

// I3: 20 parallel triggers of a new key from 2 instances make one alert with
// an occurrenceCount of 20. One request gives created.
func TestI3_ParallelTriggers(t *testing.T) {
	db := env.NewDB(t)
	first := env.Start(t, testserver.WithDB(db))
	second := env.Start(t, testserver.WithDB(db))
	first.WaitReady(t)
	second.WaitReady(t)
	token := reporterToken(t)

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []string
		ids     = map[string]bool{}
	)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv := first
			if i%2 == 1 {
				srv = second
			}
			resp := intake(t, srv, token, triggerBody("parallel"))
			var res intakeResult
			resp.JSON(t, &res)
			mu.Lock()
			defer mu.Unlock()
			results = append(results, res.Outcome)
			ids[res.AlertID] = true
		}()
	}
	wg.Wait()
	created := 0
	for _, r := range results {
		if r == "created" {
			created++
		}
	}
	if created != 1 || len(results) != 20 || len(ids) != 1 {
		t.Fatalf("created = %d, results = %d, alert IDs = %v", created, len(results), ids)
	}
	if n := count(t, first, `SELECT count(*) FROM alerts`); n != 1 {
		t.Fatalf("%d alerts, want 1", n)
	}
	for id := range ids {
		if a := getAlert(t, first, viewerToken(t), id); a.OccurrenceCount != 20 {
			t.Fatalf("occurrenceCount = %d, want 20", a.OccurrenceCount)
		}
	}
}

// I4: a resolve, a second resolve, and a new trigger. The results are resolved,
// ignored, and created with a new alertId. The first alert has the resolver
// kind origin. Its resolved activity has an occurrenceCount of 3.
func TestI4_ResolveAndRetrigger(t *testing.T) {
	srv := started(t)
	token := reporterToken(t)
	first := mustIntake(t, srv, token, triggerBody("disk-full"), "created")
	mustIntake(t, srv, token, triggerBody("disk-full"), "grouped")
	mustIntake(t, srv, token, triggerBody("disk-full"), "grouped")

	resolved := mustIntake(t, srv, token, resolveBody("disk-full"), "resolved")
	if resolved.AlertID != first.AlertID {
		t.Fatalf("resolved alert = %q, want %q", resolved.AlertID, first.AlertID)
	}
	ignored := mustIntake(t, srv, token, resolveBody("disk-full"), "ignored")
	if ignored.AlertID != "" {
		t.Fatalf("an ignored resolve has the alertId %q", ignored.AlertID)
	}
	again := mustIntake(t, srv, token, triggerBody("disk-full"), "created")
	if again.AlertID == "" || again.AlertID == first.AlertID {
		t.Fatalf("the new alert ID = %q, first = %q", again.AlertID, first.AlertID)
	}

	viewer := viewerToken(t)
	a := getAlert(t, srv, viewer, first.AlertID)
	if a.Status != "resolved" || a.ResolvedBy == nil || a.ResolvedBy.Kind != "origin" || a.ResolvedBy.PrincipalID != "" {
		t.Fatalf("first alert = %+v", a)
	}
	acts := listActivities(t, srv, viewer, first.AlertID)
	if len(acts) != 2 || acts[1].Kind != "resolved" || acts[1].OccurrenceCount != 3 || acts[1].Actor != nil {
		t.Fatalf("activities = %+v", acts)
	}
}

// I7: a service token with no app claim, a summary with a line feed, 33 labels,
// and a body of 65 KiB. The answers are 422 app_claim_required, 422
// validation_failed 2 times, and 413. Each refusal writes one invalid audit
// entry.
func TestI7_RefusedIntake(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	token := reporterToken(t)

	// A personal API token has no app claim.
	api, _ := env.APIToken(t, "pager:reporter")
	resp := intake(t, srv, api, triggerBody("no-app"))
	if resp.Status != http.StatusUnprocessableEntity || resp.Code(t) != "app_claim_required" {
		t.Fatalf("no app claim: status = %d, body = %s", resp.Status, resp.Body)
	}

	body := triggerBody("bad-summary")
	body["summary"] = "line one\nline two"
	resp = intake(t, srv, token, body)
	p := problemOf(t, resp)
	if resp.Status != http.StatusUnprocessableEntity || p.Code != "validation_failed" || len(p.Errors) != 1 || p.Errors[0].Field != "/summary" {
		t.Fatalf("summary with LF: status = %d, body = %s", resp.Status, resp.Body)
	}

	body = triggerBody("many-labels")
	labels := map[string]string{}
	for i := range 33 {
		labels["key"+strconv.Itoa(i)] = "v"
	}
	body["labels"] = labels
	resp = intake(t, srv, token, body)
	p = problemOf(t, resp)
	if resp.Status != http.StatusUnprocessableEntity || p.Code != "validation_failed" || len(p.Errors) != 1 || p.Errors[0].Field != "/labels" {
		t.Fatalf("33 labels: status = %d, body = %s", resp.Status, resp.Body)
	}

	body = triggerBody("large")
	body["details"] = strings.Repeat("a", 65<<10)
	resp = intake(t, srv, token, body)
	if resp.Status != http.StatusRequestEntityTooLarge || resp.Code(t) != "content_too_large" {
		t.Fatalf("65 KiB body: status = %d, body = %.200s", resp.Status, resp.Body)
	}

	invalid := auditWith(t, audits.WaitEvents(4), "", "invalid")
	if len(invalid) != 4 {
		t.Fatalf("%d invalid audit entries, want 4: %+v", len(invalid), invalid)
	}
	if n := count(t, srv, `SELECT count(*) FROM alerts`); n != 0 {
		t.Fatalf("%d alerts after the refused requests, want 0", n)
	}
}

// I8: with a limit of 5 requests each minute, the reporter sends 6 triggers. 5
// are accepted. The sixth gives 429 with Retry-After from 1 to 60 and the code
// rate_limited. The body has no limit key and no limit value.
func TestI8_RateLimit(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) { c.Intake.ServiceRateLimitPerMinute = 5 }))
	resetRateLimit(t, "reporter", "reporter2")
	token := reporterToken(t)
	other := reporter2Token(t)
	for i := range 5 {
		mustIntake(t, srv, token, triggerBody("limit-"+strconv.Itoa(i)), "created")
	}
	resp := intake(t, srv, token, triggerBody("limit-6"))
	if resp.Status != http.StatusTooManyRequests || resp.Code(t) != "rate_limited" {
		t.Fatalf("sixth request: status = %d, body = %s", resp.Status, resp.Body)
	}
	secs, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || secs < 1 || secs > 60 {
		t.Fatalf("Retry-After = %q", resp.Header.Get("Retry-After"))
	}
	if bad := contains(string(resp.Body), "reporter", "intake", "limit-6", `"5"`); bad != "" {
		t.Fatalf("the body has %q: %s", bad, resp.Body)
	}
	// The limit is for each app. Another app is not limited.
	mustIntake(t, srv, other, triggerBody("other-app"), "created")
	if n := count(t, srv, `SELECT count(*) FROM alerts`); n != 6 {
		t.Fatalf("%d alerts, want 6", n)
	}
}
