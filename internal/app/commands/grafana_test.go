package commands_test

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/transaction"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
)

// rollbackTx restores the alerts of the store when the function fails. It has the
// semantics of a database transaction for the tests.
type rollbackTx struct{ store *memStore }

func (r rollbackTx) WithinTx(ctx context.Context, fn func(context.Context) error, _ ...transaction.Option) error {
	alerts := maps.Clone(r.store.alerts)
	acts := append([]domain.Activity(nil), r.store.activities...)
	if err := fn(ctx); err != nil {
		r.store.alerts, r.store.activities = alerts, acts
		return err
	}
	return nil
}
func (rollbackTx) AfterCommit(ctx context.Context, fn func(context.Context)) { fn(ctx) }

// failSecondTrigger fails the second call of Trigger.
type failSecondTrigger struct {
	*memStore
	calls int
}

func (f *failSecondTrigger) Trigger(ctx context.Context, a domain.Alert) (alertstore.TriggerResult, error) {
	f.calls++
	if f.calls == 2 {
		return alertstore.TriggerResult{}, errors.New("the store failed")
	}
	return f.memStore.Trigger(ctx, a)
}

func grafanaAlert(key, status string) domain.GrafanaAlert {
	return domain.GrafanaAlert{Status: status, Fingerprint: key, Labels: map[string]string{"alertname": "Disk " + key}}
}

// U7 (plan 002): the intake command with 2 alerts and a store that fails on the
// second keeps no change.
func TestU7_GrafanaIntakeOneTransaction(t *testing.T) {
	f := newFixture(t)
	failing := &failSecondTrigger{memStore: f.store}
	f.deps.Store = failing
	f.deps.Tx = rollbackTx{store: f.store}
	h, err := commands.NewGrafanaIntake(f.deps)
	if err != nil {
		t.Fatal(err)
	}
	cmd := commands.GrafanaIntake{
		SourceID: "11111111-1111-7111-8111-111111111111", Token: "current", DefaultSeverity: domain.SeverityCritical,
		Version: "1", Alerts: []domain.GrafanaAlert{grafanaAlert("a1", "firing"), grafanaAlert("b2", "firing")},
	}
	if _, err := h.Execute(context.Background(), cmd); err == nil {
		t.Fatal("no error for the failed store")
	}
	if len(f.store.alerts) != 0 || len(f.store.activities) != 0 {
		t.Fatalf("the failed request kept %d alerts and %d activities", len(f.store.alerts), len(f.store.activities))
	}
}

// The command groups a repeat, resolves, and writes the audit entries with the
// ID of the source and the token.
func TestGrafanaIntakeGroupsAndResolves(t *testing.T) {
	f := newFixture(t)
	h, err := commands.NewGrafanaIntake(f.deps)
	if err != nil {
		t.Fatal(err)
	}
	src := "11111111-1111-7111-8111-111111111111"
	send := func(status string) {
		t.Helper()
		_, err := h.Execute(context.Background(), commands.GrafanaIntake{
			SourceID: src, Token: "previous", DefaultSeverity: domain.SeverityWarning, Version: "1",
			Alerts: []domain.GrafanaAlert{grafanaAlert("a1", status)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	send("firing")
	send("firing")
	send("firing")
	send("resolved")
	send("resolved")
	if len(f.store.alerts) != 1 {
		t.Fatalf("%d alerts, want 1", len(f.store.alerts))
	}
	for _, a := range f.store.alerts {
		if a.OccurrenceCount != 3 || a.Status != domain.StatusResolved || a.ResolvedBy.Kind != domain.ResolverOrigin ||
			a.Origin.Kind != domain.OriginGrafana || a.Origin.SourceID != src || a.Severity != domain.SeverityWarning {
			t.Errorf("alert = %+v", a)
		}
	}
	if len(f.audit.entries) != 2 {
		t.Fatalf("%d audit entries, want 2", len(f.audit.entries))
	}
	for _, rec := range f.audit.entries {
		if rec.entry.Details["sourceId"] != src || rec.entry.Details["token"] != "previous" {
			t.Errorf("entry details = %v", rec.entry.Details)
		}
		if rec.principal {
			t.Error("the intake entry has a principal in the context")
		}
	}
}

// The checks 7 and 8, and the status check, change no data.
func TestGrafanaIntakeRefusals(t *testing.T) {
	f := newFixture(t)
	h, err := commands.NewGrafanaIntake(f.deps)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]domain.GrafanaAlert, 101)
	for i := range many {
		many[i] = grafanaAlert("a1", "firing")
	}
	for _, tc := range []struct {
		name string
		cmd  commands.GrafanaIntake
		code string
	}{
		{"version 2", commands.GrafanaIntake{Version: "2"}, commands.CodeUnsupportedVersion},
		{"101 alerts", commands.GrafanaIntake{Version: "1", Alerts: many}, commands.CodeTooManyAlerts},
		{"status", commands.GrafanaIntake{Version: "1", Alerts: []domain.GrafanaAlert{grafanaAlert("a1", "firing"), grafanaAlert("b2", "pending")}}, commands.CodeInvalidAlertPayload},
	} {
		tc.cmd.DefaultSeverity = domain.SeverityCritical
		_, err := h.Execute(context.Background(), tc.cmd)
		pe, ok := apperrors.AsProblem(err)
		if !ok || pe.Code != tc.code {
			t.Errorf("%s: error = %v, want code %s", tc.name, err, tc.code)
		}
	}
	if len(f.store.alerts) != 0 {
		t.Errorf("a refused request made %d alerts", len(f.store.alerts))
	}
}

// The limits count the requests, and the memory counter limits when the counter
// of the store fails.
func TestIntakeLimits(t *testing.T) {
	lim, err := commands.NewIntakeLimits(failingLimiter{}, 2, 1, func() time.Time { return time.Unix(0, 0) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := lim.CheckIP(ctx, "192.0.2.1"); err != nil {
			t.Fatalf("request %d of the IP: %v", i, err)
		}
	}
	err = lim.CheckIP(ctx, "192.0.2.1")
	pe, ok := apperrors.AsProblem(err)
	if !ok || pe.Status != 429 || pe.Code != commands.CodeRateLimited || pe.RetryAfter < time.Second {
		t.Fatalf("third request of the IP: %v", err)
	}
	if err := lim.CheckIP(ctx, "192.0.2.2"); err != nil {
		t.Fatalf("another IP: %v", err)
	}
	if err := lim.CheckSource(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := lim.CheckSource(ctx, "s1"); err == nil {
		t.Fatal("the second request of the source has no error")
	}
}
