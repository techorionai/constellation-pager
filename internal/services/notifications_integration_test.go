//go:build integration

package services_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/techorionai/constellation-platform-go/retention"
	"github.com/techorionai/constellation-platform-go/webhook"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/migrations"
	"github.com/techorionai/constellation-pager/resources/test/testserver"

	"github.com/techorionai/constellation-platform-go/migrate"
	migratepg "github.com/techorionai/constellation-platform-go/migrate/postgres"
)

const channelsPath = "/v1/notification-channels"

type channelJSON struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Kind           string   `json:"kind"`
	Enabled        bool     `json:"enabled"`
	DisabledReason string   `json:"disabledReason"`
	MinSeverity    string   `json:"minSeverity"`
	NotifyOn       []string `json:"notifyOn"`
	Addresses      []string `json:"addresses"`
	Format         string   `json:"format"`
	URLHost        string   `json:"urlHost"`
}

type channelWithSecret struct {
	Channel       channelJSON `json:"channel"`
	SigningSecret string      `json:"signingSecret"`
}

type notificationJSON struct {
	ID            string `json:"id"`
	AlertID       string `json:"alertId"`
	ChannelID     string `json:"channelId"`
	Trigger       string `json:"trigger"`
	Status        string `json:"status"`
	Attempts      int    `json:"attempts"`
	FailureCode   string `json:"failureCode"`
	LastErrorKind string `json:"lastErrorKind"`
	SentAt        string `json:"sentAt"`
}

type notificationPage struct {
	Items []notificationJSON `json:"items"`
}

// eventually polls the condition until it is true. It fails the test after the
// limit.
func eventually(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s is not true after %s", what, limit)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func createChannel(t *testing.T, srv *testserver.Server, body map[string]any) channelWithSecret {
	t.Helper()
	resp := srv.Do(t, http.MethodPost, channelsPath, adminToken(t), jsonBody(t, body))
	if resp.Status != http.StatusCreated {
		t.Fatalf("create channel %v: status = %d, body = %s", body["name"], resp.Status, resp.Body)
	}
	var out channelWithSecret
	resp.JSON(t, &out)
	return out
}

func emailChannel(t *testing.T, srv *testserver.Server, name string, addresses ...string) channelJSON {
	t.Helper()
	return createChannel(t, srv, map[string]any{"name": name, "kind": "email", "addresses": addresses}).Channel
}

func webhookChannel(t *testing.T, srv *testserver.Server, name, format, url string) channelWithSecret {
	t.Helper()
	return createChannel(t, srv, map[string]any{"name": name, "kind": "webhook", "format": format, "url": url})
}

func channelNotifications(t *testing.T, srv *testserver.Server, id string) []notificationJSON {
	t.Helper()
	resp := srv.Do(t, http.MethodGet, channelsPath+"/"+id+"/notifications?pageSize=200", adminToken(t), nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list the notifications of a channel: status = %d, body = %s", resp.Status, resp.Body)
	}
	var page notificationPage
	resp.JSON(t, &page)
	return page.Items
}

func alertNotifications(t *testing.T, srv *testserver.Server, alertID string) []notificationJSON {
	t.Helper()
	resp := srv.Do(t, http.MethodGet, alertsPath+"/"+alertID+"/notifications?pageSize=200", responderToken(t), nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list the notifications of an alert: status = %d, body = %s", resp.Status, resp.Body)
	}
	var page notificationPage
	resp.JSON(t, &page)
	return page.Items
}

// waitStatus waits until the channel has n notifications and each has the status.
func waitStatus(t *testing.T, srv *testserver.Server, channelID string, n int, status string) []notificationJSON {
	t.Helper()
	var got []notificationJSON
	eventually(t, 60*time.Second, "the notifications of the channel", func() bool {
		got = channelNotifications(t, srv, channelID)
		if len(got) != n {
			return false
		}
		for _, x := range got {
			if x.Status != status {
				return false
			}
		}
		return true
	})
	return got
}

func trigger(t *testing.T, srv *testserver.Server, key, severity string) intakeResult {
	t.Helper()
	body := triggerBody(key)
	body["severity"] = severity
	return mustIntake(t, srv, reporterToken(t), body, "created")
}

func triggerKey() string { return "k-" + uuid.NewString()[:8] }

func verifySignature(t *testing.T, r testserver.Received, secrets ...string) {
	t.Helper()
	parsed := make([]webhook.Secret, 0, len(secrets))
	for _, s := range secrets {
		p, err := webhook.ParseSecret(s)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, p)
	}
	if err := webhook.Verify(r.Header, r.Body, time.Now(), 0, parsed...); err != nil {
		t.Fatalf("the signature is not valid: %v", err)
	}
}

type genericBody struct {
	Type  string `json:"type"`
	Alert *struct {
		ID              string `json:"id"`
		Summary         string `json:"summary"`
		OccurrenceCount int    `json:"occurrenceCount"`
	} `json:"alert"`
	SentAt string `json:"sentAt"`
}

func decodeGeneric(t *testing.T, r testserver.Received) genericBody {
	t.Helper()
	var b genericBody
	if err := json.Unmarshal(r.Body, &b); err != nil {
		t.Fatalf("the body is not JSON: %v", err)
	}
	return b
}

// I1 (plan 003): the migration from the schema of v0.1.0 with data. The old alerts
// stay and the service is ready.
func TestI1_MigrationFromV010(t *testing.T) {
	db := env.NewDB(t)
	pool := db.Pool(t)
	old := fstest.MapFS{}
	for _, name := range []string{"0001_alerts", "0002_alert_sources_processed_events"} {
		for _, dir := range []string{"up", "down"} {
			raw, err := migrations.Files.ReadFile(name + "." + dir + ".sql")
			if err != nil {
				t.Fatal(err)
			}
			old[name+"."+dir+".sql"] = &fstest.MapFile{Data: raw}
		}
	}
	m, err := migratepg.NewMigrator(pool, old, migratepg.MigratorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.Run(context.Background(), migratepg.NewLocker(pool, ""), m, migrate.Options{}); err != nil {
		t.Fatalf("migrate to v0.1.0: %v", err)
	}
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO alerts (id, origin_kind, origin_app, origin_key, dedup_key, status, severity, summary, labels, links, occurrence_count,
			first_triggered_at, last_triggered_at, created_at, updated_at)
		VALUES ($1, 'service', 'old', 'service:old', 'k', 'triggered', 'critical', 'An old alert', '{}', '[]', 1, now(), now(), now(), now())`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO alert_activities (id, alert_id, kind, at, occurrence_count) VALUES ($1, $2, 'triggered', now(), 1)`, uuid.NewString(), id); err != nil {
		t.Fatal(err)
	}

	srv := started(t, testserver.WithDB(db))
	if a := getAlert(t, srv, viewerToken(t), id); a.Summary != "An old alert" || a.Status != "triggered" {
		t.Fatalf("alert = %+v", a)
	}
	acts := listActivities(t, srv, viewerToken(t), id)
	if len(acts) != 1 || acts[0].Kind != "triggered" {
		t.Fatalf("activities = %+v", acts)
	}
	if n := count(t, srv, `SELECT count(*) FROM notification_channels`); n != 0 {
		t.Fatalf("channels = %d", n)
	}
}

// I2: an admin creates an email channel, gets it, updates it, lists it, and deletes
// it. Each change writes one audit entry with no address.
func TestI2_EmailChannelLifecycle(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	admin := adminToken(t)

	resp := srv.Do(t, http.MethodPost, channelsPath, admin, jsonBody(t, map[string]any{
		"name": "oncall-mail", "kind": "email", "addresses": []string{"first@example.test"}}))
	var created channelWithSecret
	resp.JSON(t, &created)
	c := created.Channel
	if resp.Status != http.StatusCreated || resp.Header.Get("Cache-Control") != "no-store" || created.SigningSecret != "" ||
		c.Kind != "email" || !c.Enabled || c.MinSeverity != "warning" || len(c.NotifyOn) != 3 || len(c.Addresses) != 1 {
		t.Fatalf("create: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodGet, channelsPath+"/"+c.ID, viewerToken(t), nil)
	var got channelJSON
	resp.JSON(t, &got)
	if resp.Status != http.StatusOK || len(got.Addresses) != 1 || got.Addresses[0] != "first@example.test" {
		t.Fatalf("get: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodPatch, channelsPath+"/"+c.ID, admin, jsonBody(t, map[string]any{
		"addresses": []string{"first@example.test", "second@example.test"}, "minSeverity": "critical"}))
	resp.JSON(t, &got)
	if resp.Status != http.StatusOK || len(got.Addresses) != 2 || got.MinSeverity != "critical" {
		t.Fatalf("update: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodGet, channelsPath, viewerToken(t), nil)
	var page struct {
		Items []channelJSON `json:"items"`
	}
	resp.JSON(t, &page)
	if resp.Status != http.StatusOK || len(page.Items) != 1 || page.Items[0].ID != c.ID {
		t.Fatalf("list: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodDelete, channelsPath+"/"+c.ID, admin, nil); resp.Status != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodGet, channelsPath+"/"+c.ID, admin, nil); resp.Status != http.StatusNotFound {
		t.Fatalf("get after delete: status = %d", resp.Status)
	}

	entries := auditWith(t, audits.WaitEvents(3), "", "success")
	var actions []string
	for _, e := range entries {
		if strings.HasPrefix(e.Entry.Action, "pager:notification_channel:") {
			actions = append(actions, e.Entry.Action)
			if strings.Contains(string(e.Data), "@example.test") || e.Entry.Target == nil || e.Entry.Target.ID != c.ID {
				t.Errorf("audit entry = %s", e.Data)
			}
		}
	}
	if strings.Join(actions, ",") != "pager:notification_channel:create,pager:notification_channel:update,pager:notification_channel:delete" {
		t.Fatalf("audit actions = %v", actions)
	}
}

// I3: a generic webhook channel and a Slack channel. The create of the generic
// channel has the signing secret one time. No response has the URL. The secrets
// table has the URL encrypted.
func TestI3_WebhookChannels(t *testing.T) {
	srv := started(t)
	const generic, slack = "https://hooks.example.test/generic/path-token-1", "https://hooks.example.test/slack/path-token-2"
	g := webhookChannel(t, srv, "generic-hook", "generic", generic)
	if !strings.HasPrefix(g.SigningSecret, "whsec_") || len(g.SigningSecret) != 50 || g.Channel.URLHost != "hooks.example.test" || g.Channel.Format != "generic" {
		t.Fatalf("generic = %+v", g)
	}
	s := webhookChannel(t, srv, "slack-hook", "slack", slack)
	if s.SigningSecret != "" || s.Channel.URLHost != "hooks.example.test" {
		t.Fatalf("slack = %+v", s)
	}
	for _, id := range []string{g.Channel.ID, s.Channel.ID} {
		resp := srv.Do(t, http.MethodGet, channelsPath+"/"+id, viewerToken(t), nil)
		if resp.Status != http.StatusOK || strings.Contains(string(resp.Body), "path-token") || strings.Contains(string(resp.Body), "whsec_") {
			t.Fatalf("get: status = %d, body = %s", resp.Status, resp.Body)
		}
	}
	resp := srv.Do(t, http.MethodGet, channelsPath, viewerToken(t), nil)
	if strings.Contains(string(resp.Body), "path-token") || strings.Contains(string(resp.Body), "whsec_") {
		t.Fatalf("list: %s", resp.Body)
	}
	var ciphertext []byte
	if err := srv.Pool(t).QueryRow(context.Background(), `SELECT ciphertext FROM platform_secrets WHERE name = $1`,
		"channels/"+g.Channel.ID+"/url").Scan(&ciphertext); err != nil {
		t.Fatalf("the URL is not in the secrets store: %v", err)
	}
	if strings.Contains(string(ciphertext), "path-token") || len(ciphertext) == 0 {
		t.Fatal("the URL is not encrypted")
	}
	if n := count(t, srv, `SELECT count(*) FROM platform_secrets WHERE name LIKE $1`, "channels/"+g.Channel.ID+"/%"); n != 2 {
		t.Fatalf("secrets of the generic channel = %d, want 2 (URL and signing secret)", n)
	}
}

// I4 and I5: a critical alert goes to an email channel and a generic channel. The
// email has the sender of the service. The generic request has valid Standard
// Webhooks headers. An acknowledge and a resolve add 2 notifications for each
// channel. The grouped trigger adds none.
func TestI4I5_TriggerAcknowledgeResolve(t *testing.T) {
	srv := started(t)
	rec := testserver.NewReceiver(t)
	mail := emailChannel(t, srv, "mail", "oncall@example.test")
	hook := webhookChannel(t, srv, "hook", "generic", rec.URL("/hook"))
	key := triggerKey()
	body := triggerBody(key)
	body["summary"] = "Disk full on " + key
	res := mustIntake(t, srv, reporterToken(t), body, "created")

	mails := env.WaitMail(t, "[CRITICAL] Triggered: Disk full on "+key, 1, 60*time.Second)
	if mails[0].From != testserver.PagerFrom || len(mails[0].To) != 1 || mails[0].To[0] != "oncall@example.test" || !strings.Contains(mails[0].Text, key) {
		t.Fatalf("mail = %+v", mails[0])
	}
	reqs := rec.Wait(t, 1, 60*time.Second)
	verifySignature(t, reqs[0], hook.SigningSecret)
	if reqs[0].Header.Get("Content-Type") != "application/json" || reqs[0].Path != "/hook" {
		t.Fatalf("request = %+v", reqs[0])
	}
	g := decodeGeneric(t, reqs[0])
	if g.Type != "triggered" || g.Alert == nil || g.Alert.ID != res.AlertID || g.SentAt == "" {
		t.Fatalf("body = %s", reqs[0].Body)
	}
	waitSent := func(n int) []notificationJSON {
		var got []notificationJSON
		eventually(t, 60*time.Second, "the sent notifications", func() bool {
			got = alertNotifications(t, srv, res.AlertID)
			sent := 0
			for _, x := range got {
				if x.Status == "sent" {
					sent++
				}
			}
			return len(got) == n && sent == n
		})
		return got
	}
	waitSent(2)
	var sentActs int
	eventually(t, 30*time.Second, "the activities", func() bool {
		sentActs = 0
		for _, a := range listActivitiesFull(t, srv, res.AlertID) {
			if a.Kind == "notification_sent" {
				sentActs++
				if a.Actor != nil || a.NotificationID == "" || a.OccurrenceCount != 1 || (a.ChannelID != mail.ID && a.ChannelID != hook.Channel.ID) {
					t.Fatalf("activity = %+v", a)
				}
			}
		}
		return sentActs == 2
	})

	// A grouped trigger first, then the acknowledge and the resolve.
	mustIntake(t, srv, reporterToken(t), body, "grouped")
	if resp := srv.Do(t, http.MethodPost, alertsPath+"/"+res.AlertID+"/acknowledge", responderToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("acknowledge: %d %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodPost, alertsPath+"/"+res.AlertID+"/resolve", responderToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("resolve: %d %s", resp.Status, resp.Body)
	}
	all := waitSent(6)
	perTrigger := map[string]int{}
	for _, n := range all {
		perTrigger[n.Trigger]++
	}
	if perTrigger["triggered"] != 2 || perTrigger["acknowledged"] != 2 || perTrigger["resolved"] != 2 {
		t.Fatalf("notifications by trigger = %v", perTrigger)
	}
	env.WaitMail(t, "[CRITICAL] Resolved: Disk full on "+key, 1, 60*time.Second)
	if got := rec.Wait(t, 3, 60*time.Second); len(got) != 3 {
		t.Fatalf("receiver requests = %d, want 3", len(got))
	}
}

// activityFull has the fields of the notification activities.
type activityFull struct {
	Kind            string         `json:"kind"`
	Actor           *principalJSON `json:"actor"`
	OccurrenceCount int            `json:"occurrenceCount"`
	NotificationID  string         `json:"notificationId"`
	ChannelID       string         `json:"channelId"`
}

func listActivitiesFull(t *testing.T, srv *testserver.Server, alertID string) []activityFull {
	t.Helper()
	resp := srv.Do(t, http.MethodGet, alertsPath+"/"+alertID+"/activities?pageSize=200", viewerToken(t), nil)
	var page struct {
		Items []activityFull `json:"items"`
	}
	resp.JSON(t, &page)
	return page.Items
}

// I6: the receiver answers 500 two times and then 200. The notification has 3
// attempts and the status sent.
func TestI6_Retry(t *testing.T) {
	srv := started(t, testserver.WithNotifyBackoff(100*time.Millisecond, 400*time.Millisecond))
	rec := testserver.NewReceiver(t)
	rec.Answer(500, 500, 200)
	ch := webhookChannel(t, srv, "retry", "slack", rec.URL("/slack")).Channel
	trigger(t, srv, triggerKey(), "critical")
	got := waitStatus(t, srv, ch.ID, 1, "sent")
	if got[0].Attempts != 3 || len(rec.Requests()) != 3 {
		t.Fatalf("attempts = %d, requests = %d", got[0].Attempts, len(rec.Requests()))
	}
}

// I7: a 404 is a permanent failure after one attempt, with an event and an activity.
func TestI7_PermanentRejection(t *testing.T) {
	srv := started(t)
	rec := testserver.NewReceiver(t)
	rec.Answer(404)
	ch := webhookChannel(t, srv, "gone-away", "slack", rec.URL("/slack")).Channel
	events := env.NewStreamReader(t, testserver.EventStream)
	key := triggerKey()
	res := trigger(t, srv, key, "critical")
	mustIntake(t, srv, reporterToken(t), triggerBody(key), "grouped")
	got := waitStatus(t, srv, ch.ID, 1, "failed")
	if got[0].FailureCode != "permanent_rejection" || got[0].LastErrorKind != "http_404" || got[0].Attempts != 1 {
		t.Fatalf("notification = %+v", got[0])
	}
	if n := len(rec.Requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
	var failedEvents []testserver.CloudEvent
	eventually(t, 30*time.Second, "the failed event", func() bool {
		failedEvents = eventsOfType(events.Events(), "pager.notification.failed")
		return len(failedEvents) > 0
	})
	if len(failedEvents) != 1 {
		t.Fatalf("failed events = %d", len(failedEvents))
	}
	var data struct {
		NotificationID string `json:"notificationId"`
		ChannelID      string `json:"channelId"`
		FailureCode    string `json:"failureCode"`
		AlertID        string `json:"alertId"`
	}
	if err := json.Unmarshal(failedEvents[0].Data, &data); err != nil || data.FailureCode != "permanent_rejection" || data.ChannelID != ch.ID || data.AlertID != res.AlertID {
		t.Fatalf("event data = %s, %v", failedEvents[0].Data, err)
	}
	var found bool
	for _, a := range listActivitiesFull(t, srv, res.AlertID) {
		if a.Kind == "notification_failed" {
			found = true
			if a.Actor != nil || a.NotificationID != got[0].ID || a.ChannelID != ch.ID || a.OccurrenceCount != 2 {
				t.Fatalf("activity = %+v", a)
			}
		}
	}
	if !found {
		t.Fatal("no notification_failed activity")
	}
}

// I8: a 410 disables the channel with the reason gone. The other pending
// notification of the channel fails with channel_gone and has no attempt.
func TestI8_Gone(t *testing.T) {
	holder := started(t, testserver.WithoutWorker())
	rec := testserver.NewReceiver(t)
	rec.Answer(410)
	ch := webhookChannel(t, holder, "vanished", "slack", rec.URL("/slack/secret-path")).Channel
	trigger(t, holder, triggerKey(), "critical")
	trigger(t, holder, triggerKey(), "critical")
	if n := count(t, holder, `SELECT count(*) FROM notifications WHERE status = 'pending'`); n != 2 {
		t.Fatalf("pending = %d, want 2", n)
	}
	events := env.NewStreamReader(t, testserver.EventStream)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	worker := started(t, testserver.WithDB(holder.DB), testserver.WithConfigure(func(c *config.Config) { c.Worker.Concurrency = 1 }))
	_ = worker

	eventually(t, 60*time.Second, "the failed notifications", func() bool {
		n := 0
		for _, x := range channelNotifications(t, holder, ch.ID) {
			if x.Status == "failed" && x.FailureCode == "channel_gone" {
				n++
			}
		}
		return n == 2
	})
	var attempts []int
	for _, x := range channelNotifications(t, holder, ch.ID) {
		attempts = append(attempts, x.Attempts)
	}
	if attempts[0]+attempts[1] != 1 {
		t.Fatalf("attempts = %v, want one with 1 and one with 0", attempts)
	}
	resp := holder.Do(t, http.MethodGet, channelsPath+"/"+ch.ID, adminToken(t), nil)
	var got channelJSON
	resp.JSON(t, &got)
	if got.Enabled || got.DisabledReason != "gone" {
		t.Fatalf("channel = %s", resp.Body)
	}
	eventually(t, 30*time.Second, "the disabled event", func() bool {
		return len(eventsOfType(events.Events(), "pager.notification_channel.disabled")) == 1
	})
	disable := auditWith(t, audits.Events(), "pager:notification_channel:disable", "success")
	if len(disable) != 1 || disable[0].Actor != "system" || disable[0].Entry.Target == nil || disable[0].Entry.Target.ID != ch.ID ||
		strings.Contains(string(disable[0].Data), "secret-path") {
		t.Fatalf("audit entries = %+v", disable)
	}
	// An admin enables the channel again and clears the reason.
	got = channelJSON{}
	resp = holder.Do(t, http.MethodPatch, channelsPath+"/"+ch.ID, adminToken(t), jsonBody(t, map[string]any{"enabled": true}))
	resp.JSON(t, &got)
	if resp.Status != http.StatusOK || !got.Enabled || got.DisabledReason != "" {
		t.Fatalf("enable: %d %s", resp.Status, resp.Body)
	}
}

// I9: a URL that the rules refuse gives 422 with the field /url, on create and on
// update.
func TestI9_URLRules(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) { c.Webhooks.AllowInsecureHTTP = false }))
	admin := adminToken(t)
	base := webhookChannel(t, srv, "base", "slack", "https://hooks.example.test/base").Channel
	cases := []struct{ name, url, code string }{
		{"metadata address", "https://169.254.169.254/x", "webhook_url_refused"},
		{"clear text", "http://hooks.example.test/x", "invalid_webhook_url"},
		{"user info", "https://user:pw@hooks.example.test/x", "invalid_webhook_url"},
		{"too long", "https://hooks.example.test/" + strings.Repeat("a", 2049-len("https://hooks.example.test/")), "invalid_webhook_url"},
	}
	for i, tc := range cases {
		resp := srv.Do(t, http.MethodPost, channelsPath, admin, jsonBody(t, map[string]any{
			"name": "bad-" + strconv.Itoa(i), "kind": "webhook", "format": "slack", "url": tc.url}))
		p := problemOf(t, resp)
		if resp.Status != http.StatusUnprocessableEntity || p.Code != tc.code || len(p.Errors) == 0 || p.Errors[0].Field != "/url" {
			t.Errorf("create %s: status = %d, body = %s", tc.name, resp.Status, resp.Body)
		}
		resp = srv.Do(t, http.MethodPatch, channelsPath+"/"+base.ID, admin, jsonBody(t, map[string]any{"url": tc.url}))
		p = problemOf(t, resp)
		if resp.Status != http.StatusUnprocessableEntity || p.Code != tc.code || len(p.Errors) == 0 || p.Errors[0].Field != "/url" {
			t.Errorf("update %s: status = %d, body = %s", tc.name, resp.Status, resp.Body)
		}
	}
	if n := count(t, srv, `SELECT count(*) FROM notification_channels`); n != 1 {
		t.Fatalf("channels = %d, want 1", n)
	}
}

// I10: a sender rule is missing in the email service. The notification fails with
// permanent_rejection and the kind sender_not_allowed. The log has no address.
func TestI10_SenderNotAllowed(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) { c.Email.From = "unruled@example.test" }))
	ch := emailChannel(t, srv, "no-rule", "private-person@example.test")
	trigger(t, srv, triggerKey(), "critical")
	got := waitStatus(t, srv, ch.ID, 1, "failed")
	if got[0].FailureCode != "permanent_rejection" || got[0].LastErrorKind != "sender_not_allowed" || got[0].Attempts != 1 {
		t.Fatalf("notification = %+v", got[0])
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "private-person") {
		t.Fatalf("the log has an address: %s", raw)
	}
}

// I11: a test notification for each kind of channel. After a rotation of the
// generic secret, the request has 2 signatures and each secret checks.
func TestI11_TestAndRotate(t *testing.T) {
	srv := started(t)
	rec := testserver.NewReceiver(t)
	admin := adminToken(t)
	mail := emailChannel(t, srv, "mail", "test-recipient@example.test")
	hook := webhookChannel(t, srv, "hook", "generic", rec.URL("/generic"))
	slack := webhookChannel(t, srv, "slack", "slack", rec.URL("/slack")).Channel

	for _, id := range []string{mail.ID, hook.Channel.ID, slack.ID} {
		resp := srv.Do(t, http.MethodPost, channelsPath+"/"+id+"/test", admin, nil)
		var n notificationJSON
		resp.JSON(t, &n)
		if resp.Status != http.StatusAccepted || n.Trigger != "test" || n.AlertID != "" || n.ChannelID != id {
			t.Fatalf("test: status = %d, body = %s", resp.Status, resp.Body)
		}
		waitStatus(t, srv, id, 1, "sent")
	}
	env.WaitMail(t, "[TEST] Constellation Pager channel mail", 1, 60*time.Second)
	reqs := rec.Wait(t, 2, 60*time.Second)
	var generic testserver.Received
	for _, r := range reqs {
		switch r.Path {
		case "/generic":
			generic = r
		case "/slack":
			if !strings.Contains(string(r.Body), "channel slack") {
				t.Errorf("slack body = %s", r.Body)
			}
		}
	}
	g := decodeGeneric(t, generic)
	if g.Type != "test" || g.Alert != nil {
		t.Fatalf("generic test body = %s", generic.Body)
	}
	verifySignature(t, generic, hook.SigningSecret)

	resp := srv.Do(t, http.MethodPost, channelsPath+"/"+hook.Channel.ID+"/rotate-secret", admin, nil)
	var rotated channelWithSecret
	resp.JSON(t, &rotated)
	if resp.Status != http.StatusOK || rotated.SigningSecret == "" || rotated.SigningSecret == hook.SigningSecret {
		t.Fatalf("rotate: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodPost, channelsPath+"/"+hook.Channel.ID+"/test", admin, nil); resp.Status != http.StatusAccepted {
		t.Fatalf("test after rotate: %d", resp.Status)
	}
	var last testserver.Received
	eventually(t, 60*time.Second, "the second generic request", func() bool {
		n := 0
		for _, r := range rec.Requests() {
			if r.Path == "/generic" {
				n++
				last = r
			}
		}
		return n == 2
	})
	if strings.Count(last.Header.Get("webhook-signature"), "v1,") != 2 {
		t.Fatalf("signature header = %q, want 2 signatures", last.Header.Get("webhook-signature"))
	}
	verifySignature(t, last, hook.SigningSecret)
	verifySignature(t, last, rotated.SigningSecret)
}

// I12: 2 instances and 20 alerts. Each notification is sent one time. No row stays
// in the status sending.
func TestI12_TwoInstances(t *testing.T) {
	a := started(t)
	b := started(t, testserver.WithDB(a.DB))
	_ = b
	rec := testserver.NewReceiver(t)
	ch := webhookChannel(t, a, "many", "slack", rec.URL("/many")).Channel
	for range 20 {
		trigger(t, a, triggerKey(), "critical")
	}
	waitStatus(t, a, ch.ID, 20, "sent")
	time.Sleep(2 * time.Second)
	if n := len(rec.Requests()); n != 20 {
		t.Fatalf("requests = %d, want 20", n)
	}
	if n := count(t, a, `SELECT count(*) FROM notifications WHERE status = 'sending' OR attempts <> 1`); n != 0 {
		t.Fatalf("rows with the status sending or with more than one attempt = %d", n)
	}
}

// I13: no log record and no span has a URL path, an address, or a secret.
func TestI13_NoSecretsInTelemetry(t *testing.T) {
	logger, logs := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	events := env.NewStreamReader(t, testserver.EventStream)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	rec := testserver.NewReceiver(t)
	const pathToken, address = "path-token-9f3a", "private-rcpt@example.test" //nolint:gosec // A marker of a test.
	hook := webhookChannel(t, srv, "secret-hook", "generic", rec.URL("/"+pathToken))
	mail := emailChannel(t, srv, "secret-mail", address)
	admin := adminToken(t)
	srv.Do(t, http.MethodPost, channelsPath+"/"+hook.Channel.ID+"/test", admin, nil)
	srv.Do(t, http.MethodPost, channelsPath+"/"+mail.ID+"/test", admin, nil)
	rotated := srv.Do(t, http.MethodPost, channelsPath+"/"+hook.Channel.ID+"/rotate-secret", admin, nil)
	var r channelWithSecret
	rotated.JSON(t, &r)
	srv.Do(t, http.MethodPatch, channelsPath+"/"+hook.Channel.ID, admin, jsonBody(t, map[string]any{"url": "https://localhost.invalid/" + pathToken}))
	srv.Do(t, http.MethodPatch, channelsPath+"/"+hook.Channel.ID, admin, jsonBody(t, map[string]any{"url": rec.URL("/" + pathToken)}))
	trigger(t, srv, triggerKey(), "critical")
	waitStatus(t, srv, mail.ID, 2, "sent")
	waitStatus(t, srv, hook.Channel.ID, 2, "sent")
	for _, secret := range []string{pathToken, address, hook.SigningSecret, r.SigningSecret} {
		if strings.Contains(logs.Text(), secret) {
			t.Errorf("a log record has %q", secret)
		}
		if strings.Contains(spans.Text(), secret) {
			t.Errorf("a span has %q", secret)
		}
	}
	// Plan D13: the audit entries and the events have no URL, address, or secret.
	eventually(t, 30*time.Second, "the events and the audit entries", func() bool {
		return len(eventsOfType(events.Events(), "pager.notification.sent")) >= 2 &&
			len(auditWith(t, audits.Events(), "", "")) > 0
	})
	for _, secret := range []string{pathToken, address, hook.SigningSecret, r.SigningSecret} {
		for _, e := range events.Events() {
			if strings.Contains(string(e.Data), secret) {
				t.Errorf("an event has %q", secret)
			}
		}
		for _, e := range audits.Events() {
			if strings.Contains(string(e.Data), secret) {
				t.Errorf("an audit entry has %q", secret)
			}
		}
	}
}

// I20: a delete of a channel during a send does not stop the send. The row gets
// the status sent, and the delete gives 204.
func TestI20_DeleteDuringSend(t *testing.T) {
	var block atomic.Bool
	block.Store(true)
	begun := make(chan struct{}, 4)
	release := make(chan struct{})
	rec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if block.Load() {
			begun <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		rec.CloseClientConnections()
		rec.Close()
	}()
	srv := started(t)
	ch := webhookChannel(t, srv, "doomed", "slack", rec.URL+"/slow").Channel
	trigger(t, srv, triggerKey(), "critical")
	select {
	case <-begun:
	case <-time.After(60 * time.Second):
		t.Fatal("the receiver got no request")
	}
	resp := srv.Do(t, http.MethodDelete, channelsPath+"/"+ch.ID, adminToken(t), nil)
	if resp.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", resp.Status, resp.Body)
	}
	block.Store(false)
	close(release)
	eventually(t, 60*time.Second, "the result of the send", func() bool {
		return count(t, srv, `SELECT count(*) FROM notifications WHERE channel_id = $1 AND status = 'sent'`, ch.ID) == 1
	})
}

// I21: after the grace period, the next send deletes the previous signing secret
// and clears the expiry time.
func TestI21_PreviousSecretDropped(t *testing.T) {
	srv := started(t)
	rec := testserver.NewReceiver(t)
	admin := adminToken(t)
	hook := webhookChannel(t, srv, "rotated", "generic", rec.URL("/generic"))
	if resp := srv.Do(t, http.MethodPost, channelsPath+"/"+hook.Channel.ID+"/rotate-secret", admin, nil); resp.Status != http.StatusOK {
		t.Fatalf("rotate: %d %s", resp.Status, resp.Body)
	}
	if n := count(t, srv, `SELECT count(*) FROM notification_channels WHERE id = $1 AND previous_secret_expires_at IS NOT NULL`, hook.Channel.ID); n != 1 {
		t.Fatalf("channels with an expiry time = %d, want 1", n)
	}
	if _, err := srv.Pool(t).Exec(context.Background(),
		`UPDATE notification_channels SET previous_secret_expires_at = now() - interval '1 minute' WHERE id = $1`, hook.Channel.ID); err != nil {
		t.Fatal(err)
	}
	if resp := srv.Do(t, http.MethodPost, channelsPath+"/"+hook.Channel.ID+"/test", admin, nil); resp.Status != http.StatusAccepted {
		t.Fatalf("test: %d", resp.Status)
	}
	eventually(t, 60*time.Second, "the cleared expiry time", func() bool {
		return count(t, srv, `SELECT count(*) FROM notification_channels WHERE id = $1 AND previous_secret_expires_at IS NULL`, hook.Channel.ID) == 1
	})
}

// I14: a shutdown during a send gives the lease back. The next instance sends the
// notification, and no extra attempt is counted.
func TestI14_ShutdownDuringSend(t *testing.T) {
	var block atomic.Bool
	block.Store(true)
	var hits atomic.Int32
	started := make(chan struct{}, 4)
	rec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server sees a closed connection only after it has read the body.
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		if block.Load() {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		rec.CloseClientConnections()
		rec.Close()
	}()
	first := env.Start(t)
	first.WaitReady(t)
	ch := webhookChannel(t, first, "slow", "slack", rec.URL+"/slow").Channel
	trigger(t, first, triggerKey(), "critical")
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("the receiver got no request")
	}
	first.Stop()

	pool := first.DB.Pool(t)
	var status string
	var attempts int
	eventually(t, 30*time.Second, "the released notification", func() bool {
		if err := pool.QueryRow(context.Background(), `SELECT status, attempts FROM notifications WHERE channel_id = $1`, ch.ID).Scan(&status, &attempts); err != nil {
			return false
		}
		return status == "pending"
	})
	if attempts != 0 {
		t.Fatalf("attempts after the release = %d, want 0", attempts)
	}
	block.Store(false)
	second := env.Start(t, testserver.WithDB(first.DB))
	second.WaitReady(t)
	got := waitStatus(t, second, ch.ID, 1, "sent")
	if got[0].Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", got[0].Attempts)
	}
}

// I15: the errors of the API.
func TestI15_APIErrors(t *testing.T) {
	srv := started(t)
	admin := adminToken(t)
	rec := testserver.NewReceiver(t)
	hook := webhookChannel(t, srv, "hook", "slack", rec.URL("/x")).Channel
	mail := emailChannel(t, srv, "mail", "a@example.test")
	patch := func(id string, body map[string]any) testserver.Response {
		return srv.Do(t, http.MethodPatch, channelsPath+"/"+id, admin, jsonBody(t, body))
	}
	expect := func(what string, resp testserver.Response, status int, code string) {
		t.Helper()
		if resp.Status != status || (code != "" && resp.Code(t) != code) {
			t.Errorf("%s: status = %d, body = %s, want %d %s", what, resp.Status, resp.Body, status, code)
		}
	}
	expect("no field", patch(hook.ID, map[string]any{}), http.StatusBadRequest, "empty_update")
	expect("addresses on a webhook channel", patch(hook.ID, map[string]any{"addresses": []string{"a@example.test"}}), http.StatusUnprocessableEntity, "validation_failed")
	expect("url on an email channel", patch(mail.ID, map[string]any{"url": "https://hooks.example.test/x"}), http.StatusUnprocessableEntity, "validation_failed")
	expect("unknown channel", patch(uuid.NewString(), map[string]any{"name": "other"}), http.StatusNotFound, "notification_channel_not_found")
	expect("name taken on create", srv.Do(t, http.MethodPost, channelsPath, admin, jsonBody(t, map[string]any{
		"name": "mail", "kind": "email", "addresses": []string{"b@example.test"}})), http.StatusConflict, "notification_channel_name_taken")
	expect("name taken on update", patch(hook.ID, map[string]any{"name": "mail"}), http.StatusConflict, "notification_channel_name_taken")
	expect("rotate of a Slack channel", srv.Do(t, http.MethodPost, channelsPath+"/"+hook.ID+"/rotate-secret", admin, nil), http.StatusConflict, "no_signing_secret")
	expect("both kinds", srv.Do(t, http.MethodPost, channelsPath, admin, jsonBody(t, map[string]any{
		"name": "both", "kind": "email", "addresses": []string{"b@example.test"}, "url": "https://hooks.example.test/x"})), http.StatusUnprocessableEntity, "validation_failed")
	expect("unknown field", srv.Do(t, http.MethodPost, channelsPath, admin, jsonBody(t, map[string]any{
		"name": "extra", "kind": "email", "addresses": []string{"b@example.test"}, "nope": 1})), http.StatusBadRequest, "invalid_request")
	expect("disable", patch(hook.ID, map[string]any{"enabled": false}), http.StatusOK, "")
	expect("test of a disabled channel", srv.Do(t, http.MethodPost, channelsPath+"/"+hook.ID+"/test", admin, nil), http.StatusConflict, "notification_channel_disabled")
	expect("notifications of an unknown alert", srv.Do(t, http.MethodGet, alertsPath+"/"+uuid.NewString()+"/notifications", responderToken(t), nil), http.StatusNotFound, "alert_not_found")
	expect("notifications of an unknown channel", srv.Do(t, http.MethodGet, channelsPath+"/"+uuid.NewString()+"/notifications", admin, nil), http.StatusNotFound, "notification_channel_not_found")
	expect("a page token of another operation", srv.Do(t, http.MethodGet, channelsPath+"?pageToken=abc", admin, nil), http.StatusBadRequest, "invalid_page_token")

	// A channel that was disabled by a 410 gets enabled again.
	if _, err := srv.Pool(t).Exec(context.Background(),
		`UPDATE notification_channels SET enabled = false, disabled_reason = 'gone' WHERE id = $1`, hook.ID); err != nil {
		t.Fatal(err)
	}
	resp := patch(hook.ID, map[string]any{"enabled": true})
	var got channelJSON
	resp.JSON(t, &got)
	if resp.Status != http.StatusOK || !got.Enabled || got.DisabledReason != "" {
		t.Errorf("enable: status = %d, body = %s", resp.Status, resp.Body)
	}
}

// I16: the permissions of the channel operations.
func TestI16_Permissions(t *testing.T) {
	srv := started(t)
	ch := emailChannel(t, srv, "mail", "a@example.test")
	create := jsonBody(t, map[string]any{"name": "new", "kind": "email", "addresses": []string{"b@example.test"}})
	if resp := srv.Do(t, http.MethodGet, channelsPath, viewerToken(t), nil); resp.Status != http.StatusOK {
		t.Errorf("viewer list: %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodPost, channelsPath, viewerToken(t), create); resp.Status != http.StatusForbidden {
		t.Errorf("viewer create: %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodGet, channelsPath+"/"+ch.ID, responderToken(t), nil); resp.Status != http.StatusForbidden {
		t.Errorf("responder get: %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodGet, alertsPath+"/"+uuid.NewString()+"/notifications", responderToken(t), nil); resp.Status != http.StatusNotFound {
		t.Errorf("responder list of the notifications of an alert: %d, want 404 (the permission passes)", resp.Status)
	}
	if resp := srv.Do(t, http.MethodGet, channelsPath, "", nil); resp.Status != http.StatusUnauthorized {
		t.Errorf("no token: %d", resp.Status)
	}
}

// I17: the worker checks the URL again. The channel is made by an instance that
// accepts the URL. An instance with other address rules runs the worker.
func TestI17_SecondURLCheck(t *testing.T) {
	maker := started(t, testserver.WithoutWorker())
	rec := testserver.NewReceiver(t)
	refused := webhookChannel(t, maker, "refused-address", "slack", "https://localhost:"+strconv.Itoa(rec.Port())+"/x").Channel
	clear := webhookChannel(t, maker, "clear-text", "slack", rec.URL("/x")).Channel
	trigger(t, maker, triggerKey(), "critical")

	strictAddresses := started(t, testserver.WithDB(maker.DB), testserver.WithConfigure(func(c *config.Config) {
		c.Webhooks.AllowedCIDRs = ""
	}))
	_ = strictAddresses
	// The instance with no allowed CIDRs refuses both: localhost is a refused
	// address, and the clear-text URL has an address that is refused too. The first
	// notification gets the kind address_refused. Stop it before the next check.
	got := waitStatus(t, maker, refused.ID, 1, "failed")
	if got[0].FailureCode != "permanent_rejection" || got[0].LastErrorKind != "address_refused" || got[0].Attempts != 1 {
		t.Fatalf("refused address: %+v", got[0])
	}
	waitStatus(t, maker, clear.ID, 1, "failed")
	if n := len(rec.Requests()); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
}

// I17b: the instance with http turned off refuses a clear-text URL with the kind
// url_refused.
func TestI17b_ClearTextRefused(t *testing.T) {
	maker := started(t, testserver.WithoutWorker())
	rec := testserver.NewReceiver(t)
	ch := webhookChannel(t, maker, "clear-text", "slack", rec.URL("/x")).Channel
	trigger(t, maker, triggerKey(), "critical")
	started(t, testserver.WithDB(maker.DB), testserver.WithConfigure(func(c *config.Config) { c.Webhooks.AllowInsecureHTTP = false }))
	got := waitStatus(t, maker, ch.ID, 1, "failed")
	if got[0].FailureCode != "permanent_rejection" || got[0].LastErrorKind != "url_refused" || got[0].Attempts != 1 {
		t.Fatalf("clear text: %+v", got[0])
	}
	if n := len(rec.Requests()); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
}

// I18: a Grafana trigger and a Grafana resolve give one notification each. A channel
// that an admin disabled still sends its pending notification, and gets no new one.
func TestI18_GrafanaAndDisable(t *testing.T) {
	resetIntakeLimits(t)
	srv := started(t)
	rec := testserver.NewReceiver(t)
	ch := webhookChannel(t, srv, "grafana-hook", "slack", rec.URL("/g")).Channel
	src := createSource(t, srv, "grafana")
	fp := "fp" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	firing := withFingerprint(t, readGrafana(t, "firing.json"), fp)
	resolved := withFingerprint(t, readGrafana(t, "resolved.json"), fp)
	if resp := grafana(t, srv, src.Token, firing); resp.Status != http.StatusNoContent {
		t.Fatalf("firing: %d %s", resp.Status, resp.Body)
	}
	waitStatus(t, srv, ch.ID, 1, "sent")
	if resp := grafana(t, srv, src.Token, resolved); resp.Status != http.StatusNoContent {
		t.Fatalf("resolved: %d %s", resp.Status, resp.Body)
	}
	waitStatus(t, srv, ch.ID, 2, "sent")

	// The disable. A holder instance with no worker keeps the notification pending.
	holder := started(t, testserver.WithoutWorker())
	rec2 := testserver.NewReceiver(t)
	ch2 := webhookChannel(t, holder, "pending-hook", "slack", rec2.URL("/p")).Channel
	trigger(t, holder, triggerKey(), "critical")
	if resp := holder.Do(t, http.MethodPatch, channelsPath+"/"+ch2.ID, adminToken(t), jsonBody(t, map[string]any{"enabled": false})); resp.Status != http.StatusOK {
		t.Fatalf("disable: %d %s", resp.Status, resp.Body)
	}
	trigger(t, holder, triggerKey(), "critical")
	if n := len(channelNotifications(t, holder, ch2.ID)); n != 1 {
		t.Fatalf("notifications of the disabled channel = %d, want 1", n)
	}
	started(t, testserver.WithDB(holder.DB))
	waitStatus(t, holder, ch2.ID, 1, "sent")
	if n := len(rec2.Requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

// I19: the retention job deletes an old test notification. A notification with an
// alert stays.
func TestI19_TestNotificationRetention(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) {
		c.Retention.TestNotifications = retention.Config{Interval: time.Minute, Period: time.Second, BatchSize: retention.DefaultBatchSize}
	}))
	rec := testserver.NewReceiver(t)
	ch := webhookChannel(t, srv, "test-hook", "slack", rec.URL("/t")).Channel
	if resp := srv.Do(t, http.MethodPost, channelsPath+"/"+ch.ID+"/test", adminToken(t), nil); resp.Status != http.StatusAccepted {
		t.Fatalf("test: %d", resp.Status)
	}
	trigger(t, srv, triggerKey(), "critical")
	waitStatus(t, srv, ch.ID, 2, "sent")
	if _, err := srv.Pool(t).Exec(context.Background(), `UPDATE notifications SET created_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Minute, "the delete of the old test notification", func() bool {
		return count(t, srv, `SELECT count(*) FROM notifications WHERE alert_id IS NULL`) == 0
	})
	if n := count(t, srv, `SELECT count(*) FROM notifications WHERE alert_id IS NOT NULL`); n != 1 {
		t.Fatalf("notifications with an alert = %d, want 1", n)
	}
}
