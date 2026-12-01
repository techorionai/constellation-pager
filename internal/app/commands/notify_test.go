package commands_test

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/channelsecrets"
	"github.com/techorionai/constellation-pager/internal/ports/channelstore"
	"github.com/techorionai/constellation-pager/internal/ports/notificationstore"
	"github.com/techorionai/constellation-pager/internal/ports/notifier"
	"github.com/techorionai/constellation-pager/internal/ports/urlcheck"
)

// memChannels is a channel store in memory.
type memChannels struct{ rows map[string]domain.Channel }

func newMemChannels() *memChannels { return &memChannels{rows: map[string]domain.Channel{}} }

func (m *memChannels) Create(_ context.Context, c domain.Channel) error {
	for _, o := range m.rows {
		if o.Name == c.Name {
			return channelstore.ErrNameTaken
		}
	}
	m.rows[c.ID] = c
	return nil
}

func (m *memChannels) Get(_ context.Context, id string) (domain.Channel, error) {
	c, ok := m.rows[id]
	if !ok {
		return domain.Channel{}, channelstore.ErrNotFound
	}
	return c, nil
}

func (m *memChannels) GetForUpdate(ctx context.Context, id string) (domain.Channel, error) {
	return m.Get(ctx, id)
}

func (m *memChannels) List(context.Context, *channelstore.Cursor, int) ([]domain.Channel, error) {
	return nil, nil
}

func (m *memChannels) ListEnabled(context.Context) ([]domain.Channel, error) {
	var out []domain.Channel
	for _, c := range m.rows {
		if c.Enabled {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memChannels) Update(_ context.Context, c domain.Channel) error {
	if _, ok := m.rows[c.ID]; !ok {
		return channelstore.ErrNotFound
	}
	m.rows[c.ID] = c
	return nil
}

func (m *memChannels) Disable(_ context.Context, id string, reason domain.DisabledReason, now time.Time) (bool, error) {
	c, ok := m.rows[id]
	if !ok || !c.Enabled {
		return false, nil
	}
	c.Enabled, c.DisabledReason, c.UpdatedAt = false, reason, now
	m.rows[id] = c
	return true, nil
}

func (m *memChannels) Delete(_ context.Context, id string) error {
	if _, ok := m.rows[id]; !ok {
		return channelstore.ErrNotFound
	}
	delete(m.rows, id)
	return nil
}

func (m *memChannels) Unavailable(error) bool { return false }

// memNotifications is a notification store in memory.
type memNotifications struct {
	rows     map[string]domain.Notification
	channels *memChannels
	alerts   *memStore
}

func newMemNotifications(c *memChannels, a *memStore) *memNotifications {
	return &memNotifications{rows: map[string]domain.Notification{}, channels: c, alerts: a}
}

func (m *memNotifications) Insert(_ context.Context, list []domain.Notification) error {
	for _, n := range list {
		n.Status = domain.NotificationPending
		m.rows[n.ID] = n
	}
	return nil
}

func (m *memNotifications) ListByAlert(context.Context, string, *notificationstore.Cursor, int) ([]domain.Notification, error) {
	return nil, nil
}

func (m *memNotifications) ListByChannel(context.Context, string, *notificationstore.Cursor, int) ([]domain.Notification, error) {
	return nil, nil
}

// Claim claims the pending rows that are due, oldest first.
func (m *memNotifications) Claim(_ context.Context, now time.Time, limit int, lease time.Duration) ([]domain.ClaimedNotification, error) {
	var ids []string
	for id, n := range m.rows {
		if n.Status == domain.NotificationPending && !n.NextAttemptAt.After(now) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var out []domain.ClaimedNotification
	for _, id := range ids {
		if len(out) == limit {
			break
		}
		n := m.rows[id]
		n.Status, n.Attempts = domain.NotificationSending, n.Attempts+1
		until := now.Add(lease)
		n.LeaseUntil = &until
		m.rows[id] = n
		c := domain.ClaimedNotification{Notification: n}
		if ch, ok := m.channels.rows[n.ChannelID]; ok {
			c.Channel = &ch
		}
		if a, ok := m.alerts.alerts[n.AlertID]; ok {
			c.Alert = &a
		}
		out = append(out, c)
	}
	return out, nil
}

func (m *memNotifications) held(c domain.ClaimedNotification) (domain.Notification, bool) {
	n, ok := m.rows[c.Notification.ID]
	return n, ok && n.Status == domain.NotificationSending && n.Attempts == c.Notification.Attempts
}

func (m *memNotifications) WriteSent(_ context.Context, c domain.ClaimedNotification, now time.Time) (bool, error) {
	n, ok := m.held(c)
	if !ok {
		return false, nil
	}
	n.Status, n.SentAt, n.LeaseUntil = domain.NotificationSent, &now, nil
	m.rows[n.ID] = n
	return true, nil
}

func (m *memNotifications) WriteRetry(_ context.Context, c domain.ClaimedNotification, next time.Time, kind string, _ time.Time) (bool, error) {
	n, ok := m.held(c)
	if !ok {
		return false, nil
	}
	n.Status, n.NextAttemptAt, n.LastErrorKind, n.LeaseUntil = domain.NotificationPending, next, kind, nil
	m.rows[n.ID] = n
	return true, nil
}

func (m *memNotifications) WriteFailed(_ context.Context, c domain.ClaimedNotification, code domain.FailureCode, kind string, _ time.Time) (bool, error) {
	n, ok := m.held(c)
	if !ok {
		return false, nil
	}
	n.Status, n.FailureCode, n.LastErrorKind, n.LeaseUntil = domain.NotificationFailed, code, kind, nil
	m.rows[n.ID] = n
	return true, nil
}

func (m *memNotifications) ReleaseLease(_ context.Context, c domain.ClaimedNotification, now time.Time) (bool, error) {
	n, ok := m.held(c)
	if !ok {
		return false, nil
	}
	n.Status, n.Attempts, n.NextAttemptAt, n.LeaseUntil = domain.NotificationPending, n.Attempts-1, now, nil
	m.rows[n.ID] = n
	return true, nil
}

func (m *memNotifications) FailPending(_ context.Context, channelID string, code domain.FailureCode, _ time.Time) ([]notificationstore.FailedRow, error) {
	var out []notificationstore.FailedRow
	for id, n := range m.rows {
		if n.ChannelID == channelID && n.Status == domain.NotificationPending {
			n.Status, n.FailureCode = domain.NotificationFailed, code
			m.rows[id] = n
			out = append(out, notificationstore.FailedRow{NotificationID: id, AlertID: n.AlertID, ChannelID: channelID})
		}
	}
	return out, nil
}

func (m *memNotifications) CountDue(context.Context, time.Time) (int64, error) { return 0, nil }
func (m *memNotifications) Unavailable(error) bool                             { return false }

// byTrigger returns the rows of a channel with the trigger, in no order.
func (m *memNotifications) count(channelID string, t domain.Trigger) int {
	n := 0
	for _, r := range m.rows {
		if r.ChannelID == channelID && r.Trigger == t {
			n++
		}
	}
	return n
}

// memSecrets is a secret store in memory.
type memSecrets struct{ values map[string]string }

func newMemSecrets() *memSecrets { return &memSecrets{values: map[string]string{}} }

func (m *memSecrets) Put(_ context.Context, id, slot, v string) error {
	m.values[id+"/"+slot] = v
	return nil
}
func (m *memSecrets) Get(_ context.Context, id, slot string) (string, error) {
	v, ok := m.values[id+"/"+slot]
	if !ok {
		return "", channelsecrets.ErrNotFound
	}
	return v, nil
}
func (m *memSecrets) Delete(_ context.Context, id, slot string) error {
	delete(m.values, id+"/"+slot)
	return nil
}

// urlRule is a URL checker with fixed rules.
type urlRule struct{}

func (urlRule) Check(u string) error {
	switch {
	case strings.Contains(u, "169.254.169.254"):
		return urlcheck.ErrAddressRefused
	case !strings.HasPrefix(u, "https://"):
		return urlcheck.ErrInvalidURL
	}
	return nil
}

// fakeSender answers with the queued results. The last result stays.
type fakeSender struct {
	results []domain.SendResult
	calls   []notifier.Request
}

func (f *fakeSender) Send(_ context.Context, r notifier.Request) domain.SendResult {
	f.calls = append(f.calls, r)
	res := f.results[0]
	if len(f.results) > 1 {
		f.results = f.results[1:]
	}
	return res
}

type notifyFixture struct {
	*fixture
	channels  *memChannels
	notifs    *memNotifications
	secrets   *memSecrets
	clock     time.Time
	secretSeq int
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	f := newFixture(t)
	nf := &notifyFixture{fixture: f, channels: newMemChannels(), secrets: newMemSecrets(), clock: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}
	nf.notifs = newMemNotifications(nf.channels, f.store)
	f.deps.Channels, f.deps.Notifications = nf.channels, nf.notifs
	f.deps.Now = func() time.Time { return nf.clock }
	return nf
}

func (nf *notifyFixture) notifyDeps() commands.NotifyDeps {
	return commands.NotifyDeps{
		Base: nf.deps.Base, Alerts: nf.store, Channels: nf.channels, Notifications: nf.notifs, Secrets: nf.secrets, Events: nf.events,
	}
}

func (nf *notifyFixture) channelDeps() commands.ChannelDeps {
	return commands.ChannelDeps{
		NotifyDeps: nf.notifyDeps(), URLs: urlRule{},
		NewSecret: func() string { nf.secretSeq++; return "whsec_secret" + strconv.Itoa(nf.secretSeq) },
	}
}

func admin() auth.Principal { return auth.Principal{ID: "admin-1", Type: auth.PrincipalUser} }

func (nf *notifyFixture) create(t *testing.T, in domain.ChannelInput) commands.ChannelWithSecret {
	t.Helper()
	h, err := commands.NewCreateChannel(nf.channelDeps())
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.Execute(context.Background(), commands.CreateChannel{Principal: admin(), Input: in})
	if err != nil {
		t.Fatalf("create %q: %v", in.Name, err)
	}
	return res
}

// U2 (plan 003) in the commands: each command that changes an alert adds one
// notification for each enabled channel that matches. A grouped trigger and a
// channel that is disabled or does not match get none (plan 003 D3).
func TestNotificationsEnqueue(t *testing.T) {
	nf := newNotifyFixture(t)
	all := nf.create(t, domain.ChannelInput{Name: "all", Kind: domain.ChannelEmail, Addresses: []string{"a@example.com"}, MinSeverity: domain.SeverityInfo})
	critOnly := nf.create(t, domain.ChannelInput{Name: "crit", Kind: domain.ChannelEmail, Addresses: []string{"b@example.com"}, MinSeverity: domain.SeverityCritical,
		NotifyOn: []domain.Trigger{domain.TriggerTriggered}})
	off := false
	disabled := nf.create(t, domain.ChannelInput{Name: "off", Kind: domain.ChannelEmail, Addresses: []string{"c@example.com"}, Enabled: &off})

	intake, err := commands.NewIntake(nf.deps, allowAll{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	ack, _ := commands.NewAcknowledge(nf.deps)
	resolve, _ := commands.NewResolve(nf.deps)
	user := auth.Principal{ID: "user-1", Type: auth.PrincipalUser}
	svc := service("billing")
	in := domain.Intake{Action: domain.ActionTrigger, DedupKey: "k", Severity: domain.SeverityWarning, Summary: "s"}
	res, err := intake.Execute(auth.ContextWithPrincipal(context.Background(), svc), commands.Intake{Principal: svc, Input: in})
	if err != nil {
		t.Fatal(err)
	}
	// The grouped trigger adds nothing.
	if _, err := intake.Execute(auth.ContextWithPrincipal(context.Background(), svc), commands.Intake{Principal: svc, Input: in}); err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithPrincipal(context.Background(), user)
	if _, err := ack.Execute(ctx, commands.AcknowledgeAlert{ID: res.AlertID, Principal: user}); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve.Execute(ctx, commands.ResolveAlert{ID: res.AlertID, Principal: user}); err != nil {
		t.Fatal(err)
	}
	for _, trig := range []domain.Trigger{domain.TriggerTriggered, domain.TriggerAcknowledged, domain.TriggerResolved} {
		if got := nf.notifs.count(all.Channel.ID, trig); got != 1 {
			t.Errorf("channel all, %s: %d notifications, want 1", trig, got)
		}
	}
	// The warning alert is below the minimum severity of the critical channel.
	if got := len(nf.notifs.rows); got != 3 {
		t.Errorf("rows = %d, want 3 (the critical channel and the disabled channel get none)", got)
	}
	if nf.notifs.count(critOnly.Channel.ID, domain.TriggerTriggered)+nf.notifs.count(disabled.Channel.ID, domain.TriggerTriggered) != 0 {
		t.Error("a channel that does not match got a notification")
	}
}

// Create, update, rotate, test, and delete of a channel (plan 003 D9a, D10, D14).
func TestChannelCommands(t *testing.T) {
	nf := newNotifyFixture(t)
	deps := nf.channelDeps()
	ctx := context.Background()

	// An address and a URL: each error names the field.
	create, _ := commands.NewCreateChannel(deps)
	for name, in := range map[string]domain.ChannelInput{
		"address":        {Name: "e1", Kind: domain.ChannelEmail, Addresses: []string{"no-at"}},
		"refused":        {Name: "w1", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://169.254.169.254/x"},
		"insecure":       {Name: "w2", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "http://example.com/x"},
		"too long url":   {Name: "w3", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://example.com/" + strings.Repeat("a", 2040)},
		"both kinds":     {Name: "e2", Kind: domain.ChannelEmail, Addresses: []string{"a@example.com"}, URL: "https://example.com/x"},
		"bad name":       {Name: "Bad", Kind: domain.ChannelEmail, Addresses: []string{"a@example.com"}},
		"no addresses":   {Name: "e3", Kind: domain.ChannelEmail},
		"webhook no url": {Name: "w4", Kind: domain.ChannelWebhook, Format: domain.FormatSlack},
	} {
		_, err := create.Execute(ctx, commands.CreateChannel{Principal: admin(), Input: in})
		ve, ok := apperrors.AsValidationError(err)
		if !ok || len(ve.Fields) == 0 {
			t.Errorf("%s: error = %v, want a validation error with a field", name, err)
			continue
		}
		wantCode := map[string]string{"refused": "webhook_url_refused", "insecure": "invalid_webhook_url", "too long url": "invalid_webhook_url"}[name]
		if wantCode != "" && ve.Code != wantCode {
			t.Errorf("%s: code = %q, want %q", name, ve.Code, wantCode)
		}
		if wantCode != "" && ve.Fields[0].Field != "/url" {
			t.Errorf("%s: field = %q, want /url", name, ve.Fields[0].Field)
		}
	}
	if len(nf.channels.rows) != 0 {
		t.Fatal("a channel that is not valid was stored")
	}

	// A generic channel gets a signing secret. The URL is in the secret store only.
	gen := nf.create(t, domain.ChannelInput{Name: "gen", Kind: domain.ChannelWebhook, Format: domain.FormatGeneric, URL: "https://hooks.example.com/abc?token=t"})
	if gen.Secret == "" || !gen.Channel.HasSigningSecret || gen.Channel.URLHost != "hooks.example.com" {
		t.Fatalf("generic channel = %+v", gen)
	}
	if v, _ := nf.secrets.Get(ctx, gen.Channel.ID, channelsecrets.SlotURL); v != "https://hooks.example.com/abc?token=t" {
		t.Fatal("the URL is not in the secret store")
	}
	slack := nf.create(t, domain.ChannelInput{Name: "slack", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://hooks.slack.example/x"})
	if slack.Secret != "" || slack.Channel.HasSigningSecret {
		t.Fatalf("a Slack channel has a signing secret: %+v", slack)
	}
	if _, err := create.Execute(ctx, commands.CreateChannel{Principal: admin(), Input: domain.ChannelInput{
		Name: "slack", Kind: domain.ChannelEmail, Addresses: []string{"a@example.com"}}}); err == nil || !strings.Contains(err.Error(), "name_taken") {
		t.Fatalf("a name that exists: error = %v", err)
	}
	for _, e := range nf.audit.entries {
		if strings.Contains(strings.ToLower(jsonOf(e.entry.Details)), "hooks.example.com") || strings.Contains(jsonOf(e.entry.Details), "whsec_") {
			t.Fatalf("an audit entry has a URL or a secret: %v", e.entry.Details)
		}
	}

	// Rotate: the old secret goes to the previous slot. A Slack channel gives a 409 error.
	rotate, _ := commands.NewRotateChannelSecret(deps)
	res, err := rotate.Execute(ctx, commands.RotateChannelSecret{ID: gen.Channel.ID})
	if err != nil || res.Secret == "" || res.Secret == gen.Secret || res.Channel.PreviousSecretExpiresAt == nil {
		t.Fatalf("rotate = %+v, %v", res, err)
	}
	if prev, _ := nf.secrets.Get(ctx, gen.Channel.ID, channelsecrets.SlotSigningPrevious); prev != gen.Secret {
		t.Fatal("the old secret is not in the previous slot")
	}
	if _, err := rotate.Execute(ctx, commands.RotateChannelSecret{ID: slack.Channel.ID}); !isStatus(err, 409, "no_signing_secret") {
		t.Fatalf("rotate of a Slack channel: %v", err)
	}

	// Update rules (U14).
	update, _ := commands.NewUpdateChannel(deps)
	if _, err := update.Execute(ctx, commands.UpdateChannel{Principal: admin(), ID: slack.Channel.ID}); !isStatus(err, 400, "empty_update") {
		t.Fatalf("empty update: %v", err)
	}
	addr := []string{"a@example.com"}
	if _, err := update.Execute(ctx, commands.UpdateChannel{Principal: admin(), ID: slack.Channel.ID, Update: domain.ChannelUpdate{Addresses: &addr}}); err == nil {
		t.Fatal("addresses on a webhook channel must fail")
	}
	off, on := false, true
	c, err := update.Execute(ctx, commands.UpdateChannel{Principal: admin(), ID: slack.Channel.ID, Update: domain.ChannelUpdate{Enabled: &off}})
	if err != nil || c.Enabled || c.DisabledReason != domain.DisabledReasonAdmin {
		t.Fatalf("disable: %+v, %v", c, err)
	}
	// A test of a disabled channel gives a 409 error.
	test, _ := commands.NewTestChannel(deps)
	if _, err := test.Execute(ctx, commands.TestChannel{ID: slack.Channel.ID}); !isStatus(err, 409, "notification_channel_disabled") {
		t.Fatalf("test of a disabled channel: %v", err)
	}
	// A channel that gone disabled gets enabled by an admin.
	nf.channels.rows[slack.Channel.ID] = func() domain.Channel {
		c := nf.channels.rows[slack.Channel.ID]
		c.DisabledReason = domain.DisabledReasonGone
		return c
	}()
	c, err = update.Execute(ctx, commands.UpdateChannel{Principal: admin(), ID: slack.Channel.ID, Update: domain.ChannelUpdate{Enabled: &on}})
	if err != nil || !c.Enabled || c.DisabledReason != "" {
		t.Fatalf("enable: %+v, %v", c, err)
	}
	n, err := test.Execute(ctx, commands.TestChannel{ID: slack.Channel.ID})
	if err != nil || n.Trigger != domain.TriggerTest || n.AlertID != "" {
		t.Fatalf("test: %+v, %v", n, err)
	}

	// Delete: the pending notification fails with channel_deleted, with an event.
	del, _ := commands.NewDeleteChannel(deps)
	events := len(nf.events.events)
	if _, err := del.Execute(ctx, commands.DeleteChannel{ID: slack.Channel.ID}); err != nil {
		t.Fatal(err)
	}
	if got := nf.notifs.rows[n.ID]; got.Status != domain.NotificationFailed || got.FailureCode != domain.FailChannelDeleted {
		t.Fatalf("the test notification after the delete: %+v", got)
	}
	if len(nf.events.events) != events+1 || nf.events.events[events].Type != commands.EventNotificationFailed {
		t.Fatalf("events after the delete: %+v", nf.events.events[events:])
	}
	if _, ok := nf.secrets.values[slack.Channel.ID+"/"+channelsecrets.SlotURL]; ok {
		t.Fatal("the URL stays in the secret store")
	}
}

func jsonOf(m map[string]any) string {
	var b strings.Builder
	for k, v := range m {
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(toText(v), "\n", " "), "\r", " ")))
		b.WriteString(";")
	}
	return b.String()
}

func toText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []string:
		return strings.Join(x, ",")
	}
	return ""
}

func isStatus(err error, status int, code string) bool {
	pe, ok := apperrors.AsProblem(err)
	return ok && pe.Status == status && pe.Code == code
}

// worker makes a notification worker with the fake senders.
func (nf *notifyFixture) worker(t *testing.T, email, webhook *fakeSender, maxAge time.Duration) *commands.NotifyWorker {
	t.Helper()
	d := nf.notifyDeps()
	d.Now = func() time.Time { return nf.clock }
	w, err := commands.NewNotifyWorker(commands.NotifyWorkerDeps{
		NotifyDeps: d, Email: email, Webhook: webhook, MaxAge: maxAge, Lease: time.Minute, Rand: func() float64 { return 0.5 },
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// triggerAlert adds an alert and one notification for the channel, and returns the
// ID of the notification.
func (nf *notifyFixture) pending(t *testing.T, ch domain.Channel, created time.Time) string {
	t.Helper()
	a := domain.Alert{ID: "alert-" + ch.ID, Origin: domain.Origin{Kind: domain.OriginService, App: "billing"}, DedupKey: "k",
		Status: domain.StatusTriggered, Severity: domain.SeverityCritical, Summary: "s", OccurrenceCount: 2, FirstTriggeredAt: created}
	nf.store.alerts[a.ID] = a
	id := "n-" + ch.ID
	nf.notifs.rows[id] = domain.Notification{ID: id, AlertID: a.ID, ChannelID: ch.ID, Trigger: domain.TriggerTriggered,
		Status: domain.NotificationPending, NextAttemptAt: created, CreatedAt: created}
	return id
}

// U10 (plan 003): the backoff waits from 5 seconds to 5 minutes. A notification
// that is older than the maximum age fails with attempts_exhausted. A retry that
// would end after the maximum age fails too.
func TestNotifyBackoffAndAge(t *testing.T) {
	nf := newNotifyFixture(t)
	ch := nf.create(t, domain.ChannelInput{Name: "slack", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://hooks.example.com/x"}).Channel
	webhook := &fakeSender{results: []domain.SendResult{{Outcome: domain.OutcomeRetry, ErrorKind: "http_500"}}}
	w := nf.worker(t, &fakeSender{results: []domain.SendResult{{Outcome: domain.OutcomeSent}}}, webhook, 2*time.Hour)
	ctx := context.Background()
	id := nf.pending(t, ch, nf.clock)

	var last time.Duration
	for attempt := 1; attempt <= 10; attempt++ {
		claimed, err := w.Claim(ctx, 4)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("attempt %d: claimed %d, %v", attempt, len(claimed), err)
		}
		w.Process(ctx, claimed[0])
		n := nf.notifs.rows[id]
		if n.Status != domain.NotificationPending || n.Attempts != attempt || n.LastErrorKind != "http_500" {
			t.Fatalf("attempt %d: %+v", attempt, n)
		}
		wait := n.NextAttemptAt.Sub(nf.clock)
		if wait < 2500*time.Millisecond || wait > commands.RetryMax {
			t.Fatalf("attempt %d: wait = %s", attempt, wait)
		}
		if wait < last && wait != commands.RetryMax*3/4 {
			t.Fatalf("attempt %d: the wait fell from %s to %s", attempt, last, wait)
		}
		last = wait
		nf.clock = n.NextAttemptAt
	}

	// A notification of 2 hours and 1 second: failed with attempts_exhausted, and no send.
	ch2 := nf.create(t, domain.ChannelInput{Name: "slack2", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://hooks.example.com/y"}).Channel
	old := nf.pending(t, ch2, nf.clock.Add(-2*time.Hour-time.Second))
	claimed, _ := w.Claim(ctx, 4)
	for _, c := range claimed {
		w.Process(ctx, c)
	}
	if n := nf.notifs.rows[old]; n.Status != domain.NotificationFailed || n.FailureCode != domain.FailAttemptsExhausted {
		t.Fatalf("old notification: %+v", n)
	}
	for _, c := range webhook.calls {
		if c.Channel.ID == ch2.ID {
			t.Fatal("the worker sent a notification that is older than the maximum age")
		}
	}
	// A failed notification has an activity and an event.
	if len(nf.store.activities) == 0 || nf.store.activities[len(nf.store.activities)-1].Kind != domain.ActivityNotificationFailed {
		t.Fatalf("activities = %+v", nf.store.activities)
	}
}

// A 410 disables the channel with the reason gone. The pending notifications of
// the channel fail with channel_gone. The service writes one event and one audit
// entry (plan 003 D6, D8).
func TestNotifyGone(t *testing.T) {
	nf := newNotifyFixture(t)
	ch := nf.create(t, domain.ChannelInput{Name: "slack", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://hooks.example.com/x"}).Channel
	w := nf.worker(t, &fakeSender{results: []domain.SendResult{{Outcome: domain.OutcomeSent}}},
		&fakeSender{results: []domain.SendResult{{Outcome: domain.OutcomeGone, ErrorKind: "http_410"}}}, 2*time.Hour)
	first := nf.pending(t, ch, nf.clock)
	nf.notifs.rows["other"] = domain.Notification{ID: "other", ChannelID: ch.ID, Trigger: domain.TriggerTest, Status: domain.NotificationPending,
		NextAttemptAt: nf.clock.Add(time.Hour), CreatedAt: nf.clock}
	events, audits := len(nf.events.events), len(nf.audit.entries)
	claimed, err := w.Claim(context.Background(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %d, %v", len(claimed), err)
	}
	w.Process(context.Background(), claimed[0])
	for _, id := range []string{first, "other"} {
		if n := nf.notifs.rows[id]; n.Status != domain.NotificationFailed || n.FailureCode != domain.FailChannelGone {
			t.Errorf("%s: %+v", id, n)
		}
	}
	if nf.notifs.rows["other"].Attempts != 0 {
		t.Error("the second notification has an attempt")
	}
	c := nf.channels.rows[ch.ID]
	if c.Enabled || c.DisabledReason != domain.DisabledReasonGone {
		t.Fatalf("channel = %+v", c)
	}
	var disabled int
	for _, e := range nf.events.events[events:] {
		if e.Type == commands.EventNotificationChannelDisabled {
			disabled++
		}
	}
	if disabled != 1 {
		t.Fatalf("disabled events = %d, want 1", disabled)
	}
	if got := nf.audit.entries[audits:]; len(got) != 1 || got[0].entry.Action != commands.ActionChannelDisable {
		t.Fatalf("audit entries = %+v", got)
	}
}

// A canceled send gives the notification back with no attempt counted. A sent
// result writes the activity with the occurrence count.
func TestNotifyReleaseAndSent(t *testing.T) {
	nf := newNotifyFixture(t)
	ch := nf.create(t, domain.ChannelInput{Name: "mail", Kind: domain.ChannelEmail, Addresses: []string{"a@example.com"}}).Channel
	email := &fakeSender{results: []domain.SendResult{{Outcome: domain.OutcomeCanceled}, {Outcome: domain.OutcomeSent}}}
	w := nf.worker(t, email, &fakeSender{results: []domain.SendResult{{Outcome: domain.OutcomeSent}}}, 2*time.Hour)
	id := nf.pending(t, ch, nf.clock)
	claimed, _ := w.Claim(context.Background(), 1)
	w.Process(context.Background(), claimed[0])
	if n := nf.notifs.rows[id]; n.Status != domain.NotificationPending || n.Attempts != 0 {
		t.Fatalf("after the cancel: %+v", n)
	}
	claimed, _ = w.Claim(context.Background(), 1)
	w.Process(context.Background(), claimed[0])
	if n := nf.notifs.rows[id]; n.Status != domain.NotificationSent || n.Attempts != 1 || n.SentAt == nil {
		t.Fatalf("after the send: %+v", n)
	}
	act := nf.store.activities[len(nf.store.activities)-1]
	if act.Kind != domain.ActivityNotificationSent || act.NotificationID != id || act.ChannelID != ch.ID || act.OccurrenceCount != 2 || act.Actor != nil {
		t.Fatalf("activity = %+v", act)
	}
	if got := email.calls[1].Message.NotificationID; got != id {
		t.Fatalf("message ID = %q", got)
	}
}

var _ = errors.New
