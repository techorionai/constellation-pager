package commands_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/eventstore"
	"github.com/techorionai/constellation-pager/internal/ports/sourcestore"
)

// memSources is a source store in memory.
type memSources struct {
	byID   map[string]domain.AlertSource
	hash   map[string][]byte
	prev   map[string][]byte
	nameOf map[string]string
	// tokenInUse makes Create and SetToken return ErrTokenInUse.
	tokenInUse bool
}

func newMemSources() *memSources {
	return &memSources{byID: map[string]domain.AlertSource{}, hash: map[string][]byte{}, prev: map[string][]byte{}, nameOf: map[string]string{}}
}

func (m *memSources) Create(_ context.Context, s domain.AlertSource, h []byte) error {
	if m.tokenInUse {
		return sourcestore.ErrTokenInUse
	}
	if _, ok := m.nameOf[s.Name]; ok {
		return sourcestore.ErrNameTaken
	}
	m.byID[s.ID], m.hash[s.ID], m.nameOf[s.Name] = s, h, s.ID
	return nil
}
func (m *memSources) Get(_ context.Context, id string) (domain.AlertSource, error) {
	s, ok := m.byID[id]
	if !ok {
		return domain.AlertSource{}, sourcestore.ErrNotFound
	}
	return s, nil
}
func (m *memSources) GetForUpdate(ctx context.Context, id string) (domain.AlertSource, error) {
	return m.Get(ctx, id)
}
func (m *memSources) GetByNameForUpdate(ctx context.Context, name string) (sourcestore.Record, error) {
	id, ok := m.nameOf[name]
	if !ok {
		return sourcestore.Record{}, sourcestore.ErrNotFound
	}
	s, _ := m.Get(ctx, id)
	return sourcestore.Record{Source: s, TokenHash: m.hash[id]}, nil
}
func (m *memSources) List(context.Context, *sourcestore.Cursor, int) ([]domain.AlertSource, error) {
	return nil, nil
}
func (m *memSources) Update(_ context.Context, s domain.AlertSource) error {
	if id, ok := m.nameOf[s.Name]; ok && id != s.ID {
		return sourcestore.ErrNameTaken
	}
	old := m.byID[s.ID]
	delete(m.nameOf, old.Name)
	m.nameOf[s.Name], m.byID[s.ID] = s.ID, s
	return nil
}
func (m *memSources) Delete(_ context.Context, id string) error {
	s, ok := m.byID[id]
	if !ok {
		return sourcestore.ErrNotFound
	}
	delete(m.byID, id)
	delete(m.nameOf, s.Name)
	return nil
}
func (m *memSources) SetToken(_ context.Context, id string, h []byte, hint string, until *time.Time, now time.Time) (domain.AlertSource, error) {
	if m.tokenInUse {
		return domain.AlertSource{}, sourcestore.ErrTokenInUse
	}
	s, ok := m.byID[id]
	if !ok {
		return domain.AlertSource{}, sourcestore.ErrNotFound
	}
	if until != nil {
		m.prev[id] = m.hash[id]
	} else {
		delete(m.prev, id)
	}
	s.PreviousTokenExpiresAt, s.TokenHint, s.UpdatedAt = until, hint, now
	m.hash[id], m.byID[id] = h, s
	return s, nil
}
func (m *memSources) FindByToken(_ context.Context, h []byte) (sourcestore.TokenMatch, error) {
	for id, s := range m.byID {
		if bytes.Equal(m.hash[id], h) {
			return sourcestore.TokenMatch{SourceID: id, Kind: s.Kind, DefaultSeverity: s.DefaultSeverity, Which: sourcestore.TokenCurrent}, nil
		}
		if p, ok := m.prev[id]; ok && bytes.Equal(p, h) {
			return sourcestore.TokenMatch{SourceID: id, Kind: s.Kind, DefaultSeverity: s.DefaultSeverity,
				Which: sourcestore.TokenPrevious, PreviousExpiresAt: s.PreviousTokenExpiresAt}, nil
		}
	}
	return sourcestore.TokenMatch{}, sourcestore.ErrNotFound
}
func (m *memSources) Unavailable(error) bool { return false }

func sourceFixture(t *testing.T) (*fixture, commands.SourceDeps, *memSources) {
	t.Helper()
	f := newFixture(t)
	ms := newMemSources()
	return f, commands.SourceDeps{Base: f.deps.Base, Store: ms}, ms
}

// The source commands write an audit entry with no token, give the token one
// time, and rotate with a grace period.
func TestSourceCommands(t *testing.T) {
	f, deps, ms := sourceFixture(t)
	admin := auth.Principal{ID: "admin-1", Type: auth.PrincipalUser}
	ctx := auth.ContextWithPrincipal(context.Background(), admin)
	create, _ := commands.NewCreateSource(deps)
	update, _ := commands.NewUpdateSource(deps)
	del, _ := commands.NewDeleteSource(deps)
	rotate, _ := commands.NewRotateSourceToken(deps)

	res, err := create.Execute(ctx, commands.CreateSource{Principal: admin, Input: domain.SourceInput{Name: "grafana", Kind: domain.SourceGrafana}})
	if err != nil {
		t.Fatal(err)
	}
	if !domain.ValidToken(res.Token) || res.Source.DefaultSeverity != domain.SeverityCritical || res.Source.TokenHint != res.Token[len(res.Token)-4:] {
		t.Fatalf("create result = %+v", res)
	}
	if _, err := create.Execute(ctx, commands.CreateSource{Principal: admin, Input: domain.SourceInput{Name: "grafana", Kind: domain.SourceGrafana}}); !isProblem(err, "alert_source_name_taken", 409) {
		t.Fatalf("second create: %v", err)
	}
	if _, err := create.Execute(ctx, commands.CreateSource{Principal: admin, Input: domain.SourceInput{Name: "Bad", Kind: domain.SourceGrafana}}); err == nil {
		t.Fatal("create with a bad name: no error")
	} else if _, ok := apperrors.AsValidationError(err); !ok {
		t.Fatalf("create with a bad name: %v", err)
	}
	if _, err := update.Execute(ctx, commands.UpdateSource{Principal: admin, ID: res.Source.ID}); !isProblem(err, "empty_update", 400) {
		t.Fatalf("empty update: %v", err)
	}
	name := "grafana-2"
	if s, err := update.Execute(ctx, commands.UpdateSource{Principal: admin, ID: res.Source.ID, Update: domain.SourceUpdate{Name: &name}}); err != nil || s.Name != name {
		t.Fatalf("update: %+v, %v", s, err)
	}
	if _, err := update.Execute(ctx, commands.UpdateSource{Principal: admin, ID: "22222222-2222-7222-8222-222222222222", Update: domain.SourceUpdate{Name: &name}}); !isProblem(err, "alert_source_not_found", 404) {
		t.Fatalf("update of an unknown source: %v", err)
	}
	grace := 3600 * time.Second
	rot, err := rotate.Execute(ctx, commands.RotateSourceToken{Principal: admin, ID: res.Source.ID, GracePeriod: &grace})
	if err != nil || rot.Token == res.Token || rot.Source.PreviousTokenExpiresAt == nil {
		t.Fatalf("rotate: %+v, %v", rot, err)
	}
	if !bytes.Equal(ms.prev[res.Source.ID], domain.HashToken(res.Token)) {
		t.Fatal("the old token is not the previous token")
	}
	zero := time.Duration(0)
	rot2, err := rotate.Execute(ctx, commands.RotateSourceToken{Principal: admin, ID: res.Source.ID, GracePeriod: &zero})
	if err != nil || rot2.Source.PreviousTokenExpiresAt != nil || len(ms.prev) != 0 {
		t.Fatalf("rotate with 0: %+v, %v", rot2, err)
	}
	tooLong := 25 * time.Hour
	if _, err := rotate.Execute(ctx, commands.RotateSourceToken{Principal: admin, ID: res.Source.ID, GracePeriod: &tooLong}); err == nil {
		t.Fatal("rotate with 25 hours: no error")
	}
	if _, err := del.Execute(ctx, commands.DeleteSource{ID: res.Source.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := del.Execute(ctx, commands.DeleteSource{ID: res.Source.ID}); !isProblem(err, "alert_source_not_found", 404) {
		t.Fatalf("second delete: %v", err)
	}

	// 4 changes and a delete: create, update, rotate, rotate, delete.
	for _, rec := range f.audit.entries {
		if !rec.principal {
			t.Errorf("entry %s has no principal", rec.entry.Action)
		}
		for _, v := range rec.entry.Details {
			if s, ok := v.(string); ok && (strings.Contains(s, res.Token) || strings.Contains(s, rot.Token)) {
				t.Errorf("entry %s has a token", rec.entry.Action)
			}
		}
	}
	want := "pager:alert_source:create,pager:alert_source:update,pager:alert_source:rotate_token,pager:alert_source:rotate_token,pager:alert_source:delete"
	// The refused requests write entries too: 2 invalid (bad name, 25 hours).
	var success []string
	for _, rec := range f.audit.entries {
		if rec.entry.Result == "success" {
			success = append(success, rec.entry.Action)
		}
	}
	if got := strings.Join(success, ","); got != want {
		t.Errorf("audit actions = %s, want %s", got, want)
	}
}

func isProblem(err error, code string, status int) bool {
	pe, ok := apperrors.AsProblem(err)
	return ok && pe.Code == code && pe.Status == status
}

// The token check: unknown, wrong kind, previous token before and after its end.
func TestVerifyIntakeToken(t *testing.T) {
	_, deps, _ := sourceFixture(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := now
	deps.Now = func() time.Time { return clock }
	admin := auth.Principal{ID: "admin-1", Type: auth.PrincipalUser}
	ctx := context.Background()
	create, _ := commands.NewCreateSource(deps)
	rotate, _ := commands.NewRotateSourceToken(deps)
	verify := queries.NewVerifyIntakeToken(deps.Store, func() time.Time { return clock })

	res, err := create.Execute(ctx, commands.CreateSource{Principal: admin, Input: domain.SourceInput{Name: "grafana", Kind: domain.SourceGrafana}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(token string) (string, string) {
		src, err := verify.Execute(ctx, queries.VerifyIntakeToken{Token: token, Kind: domain.SourceGrafana})
		if te, ok := queries.AsIntakeTokenError(err); ok {
			return "", te.Reason
		}
		if err != nil {
			t.Fatal(err)
		}
		return src.Token, ""
	}
	if which, _ := check(res.Token); which != "current" {
		t.Fatalf("current token: %q", which)
	}
	other, _ := domain.NewToken()
	if _, reason := check(other); reason != queries.ReasonUnknown {
		t.Fatalf("unknown token: %q", reason)
	}
	if _, reason := check("pgi_short"); reason != queries.ReasonUnknown {
		t.Fatalf("bad form: %q", reason)
	}
	if _, err := verify.Execute(ctx, queries.VerifyIntakeToken{Token: res.Token, Kind: "alertmanager"}); err == nil {
		t.Fatal("wrong kind: no error")
	} else if te, ok := queries.AsIntakeTokenError(err); !ok || te.Reason != queries.ReasonWrongKind || te.SourceID != res.Source.ID {
		t.Fatalf("wrong kind: %v", err)
	}
	grace := time.Hour
	rot, err := rotate.Execute(ctx, commands.RotateSourceToken{Principal: admin, ID: res.Source.ID, GracePeriod: &grace})
	if err != nil {
		t.Fatal(err)
	}
	if which, _ := check(rot.Token); which != "current" {
		t.Fatalf("new token: %q", which)
	}
	if which, _ := check(res.Token); which != "previous" {
		t.Fatalf("old token inside the grace period: %q", which)
	}
	clock = now.Add(time.Hour + time.Second)
	if _, reason := check(res.Token); reason != queries.ReasonExpired {
		t.Fatalf("old token after the grace period: %q", reason)
	}
	if _, err := verify.Execute(ctx, queries.VerifyIntakeToken{Token: res.Token, Kind: domain.SourceGrafana}); err == nil {
		t.Fatal("expired token: no error")
	} else if te, _ := queries.AsIntakeTokenError(err); te == nil || te.SourceID != res.Source.ID {
		t.Fatalf("expired token: the error has no source ID: %v", err)
	}
}

// The import command creates, does not change for the same token, and rotates
// for a new token without a grace period.
func TestImportSource(t *testing.T) {
	f := newFixture(t)
	ms := newMemSources()
	h, err := commands.NewImport(commands.ImportDeps{Tx: fakeTx{}, Audit: f.audit, Store: ms})
	if err != nil {
		t.Fatal(err)
	}
	t1, _ := domain.NewToken()
	t2, _ := domain.NewToken()
	run := func(token string) string {
		t.Helper()
		r, err := h.Execute(context.Background(), commands.ImportSource{Name: "grafana", Kind: domain.SourceGrafana, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := run(t1); r != commands.ImportCreated {
		t.Fatalf("first run = %s", r)
	}
	if r := run(t1); r != commands.ImportUnchanged {
		t.Fatalf("same token = %s", r)
	}
	id := ms.nameOf["grafana"]
	// A previous token from an API rotation is cleared by the import.
	ms.prev[id] = []byte("old")
	if r := run(t2); r != commands.ImportRotated {
		t.Fatalf("new token = %s", r)
	}
	if len(ms.prev) != 0 || !bytes.Equal(ms.hash[id], domain.HashToken(t2)) {
		t.Fatal("the import kept the previous token or did not set the new token")
	}
	if len(f.audit.entries) != 2 || f.audit.entries[0].entry.Action != commands.ActionSourceCreate ||
		f.audit.entries[1].entry.Action != commands.ActionSourceRotateToken {
		t.Fatalf("audit entries = %+v", f.audit.entries)
	}
	if _, err := h.Execute(context.Background(), commands.ImportSource{Name: "Bad", Kind: domain.SourceGrafana, Token: t1}); err == nil {
		t.Fatal("bad name: no error")
	}
	if _, err := h.Execute(context.Background(), commands.ImportSource{Name: "x", Kind: domain.SourceGrafana, Token: "pgi_x"}); err == nil {
		t.Fatal("bad token: no error")
	}
}

// memEvents is an event store in memory.
type memEvents struct {
	seen  map[string]bool
	state map[string]time.Time
}

func newMemEvents() *memEvents {
	return &memEvents{seen: map[string]bool{}, state: map[string]time.Time{}}
}

func (m *memEvents) MarkProcessed(_ context.Context, source, id string, _ time.Time) (bool, error) {
	k := source + "|" + id
	if m.seen[k] {
		return false, nil
	}
	m.seen[k] = true
	return true, nil
}
func (m *memEvents) AdvanceEndpoint(_ context.Context, id, _ string, at, _ time.Time) (bool, error) {
	if last, ok := m.state[id]; ok && at.Before(last) {
		return false, nil
	}
	m.state[id] = at
	return true, nil
}
func (m *memEvents) Unavailable(error) bool { return false }

var _ eventstore.Store = (*memEvents)(nil)

// The event command: a trigger, a duplicate, an admin disable, an order change,
// and a resolve.
func TestEventCommand(t *testing.T) {
	f := newFixture(t)
	h, err := commands.NewEvent(commands.EventDeps{AlertDeps: f.deps, Events: newMemEvents()})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ev := func(id, typ, endpoint, reason string, at time.Time) string {
		t.Helper()
		out, err := h.Execute(context.Background(), commands.ConsumeEvent{
			Source: "/events", ID: id, Type: typ, Time: at, EndpointID: endpoint, Reason: reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := ev("e1", domain.EventWebhookEndpointDisabled, "A", "failing", t0); got != commands.OutcomeCreated {
		t.Fatalf("disabled failing: %s", got)
	}
	if got := ev("e1", domain.EventWebhookEndpointDisabled, "A", "failing", t0); got != commands.EventOutcomeDuplicate {
		t.Fatalf("same event: %s", got)
	}
	if got := ev("e2", domain.EventWebhookEndpointDisabled, "B", "admin", t0); got != commands.EventOutcomeIgnored {
		t.Fatalf("disabled admin: %s", got)
	}
	if got := ev("e3", "events.webhook_endpoint.created", "A", "", t0); got != commands.EventOutcomeSkipped {
		t.Fatalf("created: %s", got)
	}
	if got := ev("e4", domain.EventWebhookEndpointDisabled, "bad id", "failing", t0); got != commands.EventOutcomeInvalid {
		t.Fatalf("bad endpoint ID: %s", got)
	}
	// Endpoint C: enabled at T2 comes before disabled at T1.
	if got := ev("e5", domain.EventWebhookEndpointEnabled, "C", "", t0.Add(time.Minute)); got != commands.EventOutcomeIgnored {
		t.Fatalf("enabled C: %s", got)
	}
	if got := ev("e6", domain.EventWebhookEndpointDisabled, "C", "failing", t0); got != commands.EventOutcomeStale {
		t.Fatalf("old disabled C: %s", got)
	}
	if got := ev("e7", domain.EventWebhookEndpointEnabled, "A", "", t0.Add(time.Minute)); got != commands.OutcomeResolved {
		t.Fatalf("enabled A: %s", got)
	}
	open := 0
	for _, a := range f.store.alerts {
		if a.Status != domain.StatusResolved {
			open++
		}
		if a.Origin.Kind != domain.OriginPlatformEvent || a.Origin.App != "events" {
			t.Errorf("origin = %+v", a.Origin)
		}
	}
	if open != 0 || len(f.store.alerts) != 1 {
		t.Fatalf("%d alerts, %d open, want 1 and 0", len(f.store.alerts), open)
	}
	for _, rec := range f.audit.entries {
		if rec.entry.Details["eventSource"] != "/events" || rec.entry.Details["eventId"] == nil {
			t.Errorf("entry details = %v", rec.entry.Details)
		}
	}
}

// R8 (review 005): an event with no time changes no state. An event with the same
// time as the last event is applied.
func TestEventCommandTime(t *testing.T) {
	f := newFixture(t)
	me := newMemEvents()
	h, err := commands.NewEvent(commands.EventDeps{AlertDeps: f.deps, Events: me})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	run := func(id, typ string, at time.Time) string {
		t.Helper()
		out, err := h.Execute(context.Background(), commands.ConsumeEvent{
			Source: "/events", ID: id, Type: typ, Time: at, EndpointID: "A", Reason: "failing",
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := run("n1", domain.EventWebhookEndpointDisabled, time.Time{}); got != commands.EventOutcomeInvalid {
		t.Fatalf("no time: %s", got)
	}
	if len(me.state) != 0 || len(f.store.alerts) != 0 {
		t.Fatal("an event with no time changed the state or an alert")
	}
	if got := run("n2", domain.EventWebhookEndpointDisabled, t0); got != commands.OutcomeCreated {
		t.Fatalf("disabled: %s", got)
	}
	if got := run("n3", domain.EventWebhookEndpointEnabled, t0); got != commands.OutcomeResolved {
		t.Fatalf("enabled with the same time: %s", got)
	}
}

// R6 and R7 (review 005): the import refuses another kind and a token of another
// source. The API maps a token in use to 409.
func TestImportSourceRefusals(t *testing.T) {
	f := newFixture(t)
	ms := newMemSources()
	h, err := commands.NewImport(commands.ImportDeps{Tx: fakeTx{}, Audit: f.audit, Store: ms})
	if err != nil {
		t.Fatal(err)
	}
	t1, _ := domain.NewToken()
	if _, err := h.Execute(context.Background(), commands.ImportSource{Name: "grafana", Kind: domain.SourceGrafana, Token: t1}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Execute(context.Background(), commands.ImportSource{Name: "grafana", Kind: "alertmanager", Token: t1}); err == nil {
		t.Fatal("another kind: no error")
	}
	if ms.byID[ms.nameOf["grafana"]].Kind != domain.SourceGrafana {
		t.Fatal("the import changed the kind")
	}
	ms.tokenInUse = true
	t2, _ := domain.NewToken()
	_, err = h.Execute(context.Background(), commands.ImportSource{Name: "other", Kind: domain.SourceGrafana, Token: t2})
	if err == nil || !strings.Contains(err.Error(), "another alert source has this token") {
		t.Fatalf("token in use: %v", err)
	}
	_, deps, ms2 := sourceFixture(t)
	create, _ := commands.NewCreateSource(deps)
	ms2.tokenInUse = true
	_, err = create.Execute(context.Background(), commands.CreateSource{
		Principal: auth.Principal{ID: "admin-1", Type: auth.PrincipalUser},
		Input:     domain.SourceInput{Name: "grafana", Kind: domain.SourceGrafana},
	})
	pe, ok := apperrors.AsProblem(err)
	if !ok || pe.Status != http.StatusConflict {
		t.Fatalf("create with a token in use: %v", err)
	}
}
