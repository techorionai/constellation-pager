package domain_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

func openAlert(status domain.Status) domain.Alert {
	return domain.Alert{ID: "id", Status: status, OccurrenceCount: 3}
}

// U6: the transitions of acknowledge and resolve.
func TestU6_Transitions(t *testing.T) {
	now := time.Now()
	by := domain.PrincipalRef{ID: "u1", Type: "user"}
	res := domain.Resolver{Kind: domain.ResolverPrincipal, Principal: &by}

	for _, tc := range []struct {
		from    domain.Status
		want    domain.Status
		changed bool
		err     error
	}{
		{domain.StatusTriggered, domain.StatusAcknowledged, true, nil},
		{domain.StatusAcknowledged, domain.StatusAcknowledged, false, nil},
		{domain.StatusResolved, domain.StatusResolved, false, domain.ErrAlertResolved},
	} {
		a := openAlert(tc.from)
		changed, err := a.Acknowledge(now, by)
		if changed != tc.changed || !errors.Is(err, tc.err) || a.Status != tc.want {
			t.Errorf("acknowledge from %s: changed = %v, err = %v, status = %s", tc.from, changed, err, a.Status)
		}
		if tc.changed && (a.AcknowledgedBy == nil || a.AcknowledgedAt == nil) {
			t.Errorf("acknowledge from %s: the alert has no acknowledgedBy", tc.from)
		}
	}
	for _, tc := range []struct {
		from    domain.Status
		changed bool
	}{
		{domain.StatusTriggered, true},
		{domain.StatusAcknowledged, true},
		{domain.StatusResolved, false},
	} {
		a := openAlert(tc.from)
		if changed := a.Resolve(now, res); changed != tc.changed || a.Status != domain.StatusResolved {
			t.Errorf("resolve from %s: changed = %v, status = %s", tc.from, changed, a.Status)
		}
	}
}

// U7: CheckText refuses each character from U+0000 to U+001F and U+007F to
// U+009F, U+2028, U+2029, and the bidirectional controls.
func TestU7_CheckText(t *testing.T) {
	for _, tc := range []struct {
		name, s string
		ok      bool
	}{
		{"letter", "a", true},
		{"tab", "a\tb", false},
		{"LF", "a\nb", false},
		{"CR", "a\rb", false},
		{"NUL", "a\x00b", false},
		{"U+001F", "a\x1fb", false},
		{"U+007F", "a\x7fb", false},
		{"U+0080", "a\u0080b", false},
		{"U+009F", "a\u009fb", false},
		{"U+00A0", "a\u00a0b", true},
		{"U+2028", "a\u2028b", false},
		{"U+2029", "a\u2029b", false},
		{"bidi override", "Disk OK \u202Eecitpircsbus", false},
		{"U+2066", "a\u2066b", false},
		{"U+200F", "a\u200fb", false},
		{"U+061C", "a\u061cb", false},
		{"accent", "é", true},
	} {
		if got := len(domain.CheckText("/summary", tc.s)) == 0; got != tc.ok {
			t.Errorf("%s: valid = %v, want %v", tc.name, got, tc.ok)
		}
	}
}

func labels(n int) map[string]string {
	m := make(map[string]string, n)
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("key%d", i)] = "v"
	}
	return m
}

// U8: the label checks.
func TestU8_Labels(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   map[string]string
		ok   bool
	}{
		{"32 labels", labels(32), true},
		{"33 labels", labels(33), false},
		{"key 1x", map[string]string{"1x": "v"}, false},
		{"key a.b-c_d", map[string]string{"a.b-c_d": "v"}, true},
		{"value 512", map[string]string{"k": strings.Repeat("é", 512)}, true},
		{"value 513", map[string]string{"k": strings.Repeat("é", 513)}, false},
		{"key 128", map[string]string{strings.Repeat("a", 128): "v"}, true},
		{"key 129", map[string]string{strings.Repeat("a", 129): "v"}, false},
		{"empty key", map[string]string{"": "v"}, false},
		{"NUL in value", map[string]string{"k": "a\x00"}, false},
	} {
		if got := len(domain.CheckLabels("/labels", tc.in)) == 0; got != tc.ok {
			t.Errorf("%s: valid = %v, want %v", tc.name, got, tc.ok)
		}
	}
}

// U9: the origin key of each origin kind.
func TestU9_OriginKey(t *testing.T) {
	const id = "0192f3a0-0000-7000-8000-000000000001"
	for _, tc := range []struct {
		o    domain.Origin
		want string
	}{
		{domain.Origin{Kind: domain.OriginService, App: "billing"}, "service:billing"},
		{domain.Origin{Kind: domain.OriginGrafana, SourceID: id}, "grafana:" + id},
		{domain.Origin{Kind: domain.OriginPlatformEvent, App: "events"}, "platform_event:events"},
	} {
		if got := tc.o.Key(); got != tc.want {
			t.Errorf("Key() = %q, want %q", got, tc.want)
		}
	}
}

func trigger() domain.Intake {
	return domain.Intake{Action: domain.ActionTrigger, DedupKey: "k", Severity: domain.SeverityCritical, Summary: "s"}
}

// U12: the intake limits, at the limit and at the limit plus 1.
func TestU12_IntakeLimits(t *testing.T) {
	str := func(n int) string { return strings.Repeat("a", n) }
	res := func(app, typ, id string) func(*domain.Intake) {
		return func(i *domain.Intake) { i.Resource = &domain.Resource{App: app, Type: typ, ID: id} }
	}
	details := func(d string) func(*domain.Intake) {
		return func(i *domain.Intake) { i.Details = &d }
	}
	for _, tc := range []struct {
		name   string
		change func(*domain.Intake)
		field  string
		ok     bool
	}{
		{"valid", func(*domain.Intake) {}, "", true},
		{"dedupKey 255", func(i *domain.Intake) { i.DedupKey = str(255) }, "", true},
		{"dedupKey 256", func(i *domain.Intake) { i.DedupKey = str(256) }, "/dedupKey", false},
		{"dedupKey space", func(i *domain.Intake) { i.DedupKey = "a b" }, "/dedupKey", false},
		{"dedupKey empty", func(i *domain.Intake) { i.DedupKey = "" }, "/dedupKey", false},
		{"dedupKey chars", func(i *domain.Intake) { i.DedupKey = "a.b_c:d/e-f" }, "", true},
		{"summary 500", func(i *domain.Intake) { i.Summary = str(500) }, "", true},
		{"summary 501", func(i *domain.Intake) { i.Summary = str(501) }, "/summary", false},
		{"summary empty", func(i *domain.Intake) { i.Summary = "" }, "/summary", false},
		{"summary LF", func(i *domain.Intake) { i.Summary = "a\nb" }, "/summary", false},
		{"details 4096", details(str(4096)), "", true},
		{"details 4097", details(str(4097)), "/details", false},
		{"details newline", details("a\nb"), "", true},
		{"details NUL", details("a\x00"), "/details", false},
		{"label key 128", func(i *domain.Intake) { i.Labels = map[string]string{str(128): "v"} }, "", true},
		{"label key 129", func(i *domain.Intake) { i.Labels = map[string]string{str(129): "v"} }, "/labels", false},
		{"resource.app 32", res(str(32), "t", "1"), "", true},
		{"resource.app 33", res(str(33), "t", "1"), "/resource/app", false},
		{"resource.app Bad", res("Bad", "t", "1"), "/resource/app", false},
		{"resource.type 64", res("a", str(64), "1"), "", true},
		{"resource.type 65", res("a", str(65), "1"), "/resource/type", false},
		{"resource.id 128", res("a", "t", str(128)), "", true},
		{"resource.id 129", res("a", "t", str(129)), "/resource/id", false},
		{"resource.id space", res("a", "t", "a b"), "/resource/id", false},
		{"no severity", func(i *domain.Intake) { i.Severity = "" }, "/severity", false},
		{"bad severity", func(i *domain.Intake) { i.Severity = "high" }, "/severity", false},
		{"bad action", func(i *domain.Intake) { i.Action = "page" }, "/action", false},
	} {
		in := trigger()
		tc.change(&in)
		v := in.Validate()
		if (v == nil) != tc.ok {
			t.Errorf("%s: violation = %+v, want ok = %v", tc.name, v, tc.ok)
			continue
		}
		if v != nil {
			if v.Code != domain.CodeValidationFailed {
				t.Errorf("%s: code = %q", tc.name, v.Code)
			}
			found := false
			for _, f := range v.Fields {
				found = found || f.Field == tc.field
			}
			if !found {
				t.Errorf("%s: fields = %+v, want the field %s", tc.name, v.Fields, tc.field)
			}
		}
	}
	// A resolve needs the action and the dedup key only.
	if v := (domain.Intake{Action: domain.ActionResolve, DedupKey: "k"}).Validate(); v != nil {
		t.Errorf("resolve: violation = %+v", v)
	}
	if v := (domain.Intake{Action: domain.ActionResolve}).Validate(); v == nil {
		t.Error("resolve with no dedupKey is valid")
	}
}

// U13: the app key check of the app claim and of the app filter.
func TestU13_AppKey(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"billing", true}, {"billing_v2", true}, {strings.Repeat("a", 32), true},
		{strings.Repeat("a", 33), false}, {"Billing", false}, {"2fa", false}, {"", false},
	} {
		if got := domain.ValidAppKey(tc.in); got != tc.ok {
			t.Errorf("ValidAppKey(%q) = %v, want %v", tc.in, got, tc.ok)
		}
	}
}
