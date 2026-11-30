package commands_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/outbox"
	"github.com/techorionai/constellation-platform-go/transaction"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
	"github.com/techorionai/constellation-pager/internal/ports/ratelimit"
)

// fakeTx runs the function at once. A commit hook runs after the function.
type fakeTx struct{}

func (fakeTx) WithinTx(ctx context.Context, fn func(context.Context) error, _ ...transaction.Option) error {
	return fn(ctx)
}
func (fakeTx) AfterCommit(ctx context.Context, fn func(context.Context)) { fn(ctx) }

// recordedAudit is an audit entry with the principal that the context had.
type recordedAudit struct {
	entry     audit.Entry
	principal bool
}

type fakeAudit struct{ entries []recordedAudit }

func (f *fakeAudit) Write(ctx context.Context, entries ...audit.Entry) error {
	_, ok := auth.PrincipalFromContext(ctx)
	for _, e := range entries {
		f.entries = append(f.entries, recordedAudit{entry: e, principal: ok})
	}
	return nil
}

type fakeEvents struct{ events []outbox.Event }

func (f *fakeEvents) Write(_ context.Context, events ...outbox.Event) error {
	f.events = append(f.events, events...)
	return nil
}

type allowAll struct{}

func (allowAll) Allow(context.Context, string, int, time.Duration) (ratelimit.Decision, error) {
	return ratelimit.Decision{Allowed: true}, nil
}

// memStore is a store in memory with the semantics of the PostgreSQL store.
type memStore struct {
	alerts     map[string]domain.Alert
	activities []domain.Activity
}

func newMemStore() *memStore { return &memStore{alerts: map[string]domain.Alert{}} }

func (m *memStore) Trigger(_ context.Context, a domain.Alert) (alertstore.TriggerResult, error) {
	for id, open := range m.alerts {
		if open.Origin.Key() == a.Origin.Key() && open.DedupKey == a.DedupKey && open.Status != domain.StatusResolved {
			open.OccurrenceCount++
			m.alerts[id] = open
			return alertstore.TriggerResult{Alert: open}, nil
		}
	}
	m.alerts[a.ID] = a
	return alertstore.TriggerResult{Alert: a, Created: true}, nil
}

func (m *memStore) ResolveOpen(_ context.Context, key, dedup string, now time.Time, by domain.Resolver) (domain.Alert, bool, error) {
	for id, a := range m.alerts {
		if a.Origin.Key() == key && a.DedupKey == dedup && a.Status != domain.StatusResolved {
			a.Resolve(now, by)
			m.alerts[id] = a
			return a, true, nil
		}
	}
	return domain.Alert{}, false, nil
}

func (m *memStore) GetForUpdate(_ context.Context, id string) (domain.Alert, error) { return m.get(id) }
func (m *memStore) Get(_ context.Context, id string) (domain.Alert, error)          { return m.get(id) }

func (m *memStore) get(id string) (domain.Alert, error) {
	a, ok := m.alerts[id]
	if !ok {
		return domain.Alert{}, alertstore.ErrNotFound
	}
	return a, nil
}

func (m *memStore) Update(_ context.Context, a domain.Alert) error { m.alerts[a.ID] = a; return nil }
func (m *memStore) AddActivity(_ context.Context, a domain.Activity) error {
	m.activities = append(m.activities, a)
	return nil
}
func (m *memStore) List(context.Context, alertstore.Filter, *alertstore.Cursor, int) ([]domain.Alert, error) {
	return nil, nil
}
func (m *memStore) ListActivities(context.Context, string, *alertstore.Cursor, int) ([]domain.Activity, error) {
	return nil, nil
}
func (m *memStore) CountOpen(context.Context) ([]alertstore.OpenCount, error) { return nil, nil }
func (m *memStore) Unavailable(error) bool                                    { return false }

type fixture struct {
	store  *memStore
	audit  *fakeAudit
	events *fakeEvents
	deps   commands.AlertDeps
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fa, fe, store := &fakeAudit{}, &fakeEvents{}, newMemStore()
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{Tx: fakeTx{}, Writer: fa, Limiter: commands.NewRefusedLimiter(10, nil)})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{store: store, audit: fa, events: fe, deps: commands.AlertDeps{
		Base:  commands.Base{Tx: fakeTx{}, Audit: fa, Refusals: refusals, ClientID: "pager"},
		Store: store, Events: fe,
	}}
}

func service(app string) auth.Principal {
	return auth.Principal{ID: "svc-" + app, Type: auth.PrincipalService, App: app}
}

// U10: the audit entries and the events of a trigger, an acknowledge, and a
// resolve have the alert ID, the origin kind, the dedup key, and the severity.
// No entry has the summary, the details, or a label value. A change with no
// principal in the context has the actor of the service (the actor system).
func TestU10_AuditEntries(t *testing.T) {
	const summary, details, labelValue = "Disk of host-17 is full", "private details text", "secret-label-value"
	f := newFixture(t)
	intake, err := commands.NewIntake(f.deps, allowAll{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := commands.NewAcknowledge(f.deps)
	if err != nil {
		t.Fatal(err)
	}
	resolve, err := commands.NewResolve(f.deps)
	if err != nil {
		t.Fatal(err)
	}
	user := auth.Principal{ID: "user-1", Type: auth.PrincipalUser}
	in := domain.Intake{
		Action: domain.ActionTrigger, DedupKey: "disk-full", Severity: domain.SeverityCritical, Summary: summary,
		Details: ptr(details), Labels: map[string]string{"host": labelValue},
	}

	ctx := auth.ContextWithPrincipal(context.Background(), service("billing"))
	res, err := intake.Execute(ctx, commands.Intake{Principal: service("billing"), Input: in})
	if err != nil || res.Outcome != commands.OutcomeCreated {
		t.Fatalf("trigger: %+v, %v", res, err)
	}
	// A grouped trigger writes no entry and no event.
	if res2, err := intake.Execute(ctx, commands.Intake{Principal: service("billing"), Input: in}); err != nil || res2.Outcome != commands.OutcomeGrouped {
		t.Fatalf("grouped trigger: %+v, %v", res2, err)
	}
	if _, err := ack.Execute(auth.ContextWithPrincipal(context.Background(), user), commands.AcknowledgeAlert{ID: res.AlertID, Principal: user}); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve.Execute(auth.ContextWithPrincipal(context.Background(), user), commands.ResolveAlert{ID: res.AlertID, Principal: user}); err != nil {
		t.Fatal(err)
	}
	// A repeated acknowledge and resolve write nothing.
	if _, err := resolve.Execute(context.Background(), commands.ResolveAlert{ID: res.AlertID, Principal: user}); err != nil {
		t.Fatal(err)
	}

	wantActions := []string{commands.ActionAlertTrigger, commands.ActionAlertAcknowledge, commands.ActionAlertResolve}
	if len(f.audit.entries) != len(wantActions) {
		t.Fatalf("%d audit entries, want %d", len(f.audit.entries), len(wantActions))
	}
	for i, rec := range f.audit.entries {
		e := rec.entry
		if e.Action != wantActions[i] || e.Target == nil || e.Target.Type != "alert" || e.Target.ID != res.AlertID {
			t.Errorf("entry %d = %+v", i, e)
		}
		if e.Details["originKind"] != "service" || e.Details["dedupKey"] != "disk-full" || e.Details["severity"] != "critical" {
			t.Errorf("entry %d details = %v", i, e.Details)
		}
		raw, _ := json.Marshal(e)
		for _, secret := range []string{summary, details, labelValue} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("entry %d has the text %q", i, secret)
			}
		}
	}
	if len(f.events.events) != 3 {
		t.Fatalf("%d events, want 3", len(f.events.events))
	}
	for _, ev := range f.events.events {
		raw, _ := json.Marshal(ev.Data)
		for _, secret := range []string{summary, details, labelValue} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("event %s has the text %q", ev.Type, secret)
			}
		}
	}
	// The activity count is the count of the row at the time of the activity.
	var counts []int
	for _, a := range f.store.activities {
		counts = append(counts, a.OccurrenceCount)
	}
	if len(counts) != 3 || counts[0] != 1 || counts[1] != 2 || counts[2] != 2 {
		t.Errorf("activity counts = %v, want [1 2 2]", counts)
	}

	// A trigger with no principal in the context: the audit writer takes the
	// actor of the service. The command writes the entry with no principal.
	system := newFixture(t)
	sysIntake, err := commands.NewIntake(system.deps, allowAll{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sysIntake.Execute(context.Background(), commands.Intake{Principal: service("events"), Input: in}); err != nil {
		t.Fatal(err)
	}
	last := system.audit.entries[len(system.audit.entries)-1]
	if last.principal {
		t.Error("the entry of an intake with no principal has a principal")
	}
	if got := system.events.events[0].Actor; got.ID != "pager" || got.Type != auth.PrincipalService {
		t.Errorf("event actor = %+v, want the service actor", got)
	}
}

func ptr(s string) *string { return &s }
