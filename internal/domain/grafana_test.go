package domain_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/techorionai/constellation-pager/internal/domain"
)

func firing(mod func(*domain.GrafanaAlert)) domain.GrafanaAlert {
	a := domain.GrafanaAlert{Status: "firing", Labels: map[string]string{"alertname": "Disk"}}
	if mod != nil {
		mod(&a)
	}
	return a
}

func mustMap(t *testing.T, a domain.GrafanaAlert, def domain.Severity) domain.Intake {
	t.Helper()
	in, err := domain.MapGrafanaAlert(a, def)
	if err != nil {
		t.Fatal(err)
	}
	if v := in.Validate(); v != nil {
		t.Fatalf("the result of the mapping is not valid: %+v", v)
	}
	return in
}

// U2 (plan 002): the dedup key is the fingerprint if it is hex. Else it is a
// hash of the labels, and the label order does not change it.
func TestU2_GrafanaDedupKey(t *testing.T) {
	if got := mustMap(t, firing(func(a *domain.GrafanaAlert) { a.Fingerprint = "a1b2c3" }), "critical").DedupKey; got != "a1b2c3" {
		t.Errorf("fingerprint a1b2c3: key = %q", got)
	}
	bad := mustMap(t, firing(func(a *domain.GrafanaAlert) { a.Fingerprint = "ZZ" }), "critical").DedupKey
	if !strings.HasPrefix(bad, "labels:") || len(bad) != len("labels:")+32 {
		t.Errorf("fingerprint ZZ: key = %q, want labels: and 32 hex characters", bad)
	}
	one := firing(func(a *domain.GrafanaAlert) { a.Labels = map[string]string{"a": "1", "b": "2", "c": "3"} })
	two := firing(func(a *domain.GrafanaAlert) { a.Labels = map[string]string{"c": "3", "b": "2", "a": "1"} })
	if k1, k2 := mustMap(t, one, "critical").DedupKey, mustMap(t, two, "critical").DedupKey; k1 != k2 {
		t.Errorf("label order changes the key: %q and %q", k1, k2)
	}
	other := firing(func(a *domain.GrafanaAlert) { a.Labels = map[string]string{"a": "1", "b": "2", "c": "4"} })
	if mustMap(t, other, "critical").DedupKey == mustMap(t, one, "critical").DedupKey {
		t.Error("different labels give the same key")
	}
	// A resolve has the same key as the trigger.
	res := one
	res.Status = "resolved"
	in := mustMap(t, res, "critical")
	if in.Action != domain.ActionResolve || in.DedupKey != mustMap(t, one, "critical").DedupKey {
		t.Errorf("resolve = %+v", in)
	}
}

// R4 (review 005): a NUL character in a label does not make 2 label sets give
// the same key.
func TestGrafanaDedupKeyNUL(t *testing.T) {
	one := firing(func(a *domain.GrafanaAlert) { a.Labels = map[string]string{"a": "x\x00b\x00y"} })
	two := firing(func(a *domain.GrafanaAlert) { a.Labels = map[string]string{"a": "x", "b": "y"} })
	if mustMap(t, one, "critical").DedupKey == mustMap(t, two, "critical").DedupKey {
		t.Error("label sets with a NUL character give the same key")
	}
}

// U3 (plan 002): the severity comes from the label or from the source default.
func TestU3_GrafanaSeverity(t *testing.T) {
	for _, tc := range []struct {
		label string
		set   bool
		def   domain.Severity
		want  domain.Severity
	}{
		{"critical", true, "critical", "critical"},
		{"WARNING", true, "critical", "warning"},
		{"info", true, "critical", "info"},
		{"high", true, "warning", "warning"},
		{"", false, "warning", "warning"},
	} {
		a := firing(func(a *domain.GrafanaAlert) {
			if tc.set {
				a.Labels["severity"] = tc.label
			}
		})
		if got := mustMap(t, a, tc.def).Severity; got != tc.want {
			t.Errorf("label %q (set %v): severity = %q, want %q", tc.label, tc.set, got, tc.want)
		}
	}
}

// U4 (plan 002): the summary and the details.
func TestU4_GrafanaSummaryDetails(t *testing.T) {
	ann := func(k, v string) func(*domain.GrafanaAlert) {
		return func(a *domain.GrafanaAlert) { a.Annotations = map[string]string{k: v} }
	}
	for _, tc := range []struct {
		name string
		mod  func(*domain.GrafanaAlert)
		want string
	}{
		{"annotation", ann("summary", "Disk is full"), "Disk is full"},
		{"alertname only", nil, "Disk"},
		{"nothing", func(a *domain.GrafanaAlert) { a.Labels = nil }, "Grafana alert"},
		{"LF and 600 characters", ann("summary", "a\n"+strings.Repeat("b", 599)), "a " + strings.Repeat("b", 498)},
		{"empty summary with alertname", ann("summary", ""), "Disk"},
		{"3 tabs with no alertname", func(a *domain.GrafanaAlert) { ann("summary", "\t\t\t")(a); a.Labels = nil }, "Grafana alert"},
	} {
		if got := mustMap(t, firing(tc.mod), "critical").Summary; got != tc.want {
			t.Errorf("%s: summary = %q, want %q", tc.name, got, tc.want)
		}
	}
	long := mustMap(t, firing(ann("description", strings.Repeat("é", 5000))), "critical")
	if long.Details == nil || len([]rune(*long.Details)) != 4096 {
		t.Errorf("details of 5000 characters: %v", long.Details)
	}
	if none := mustMap(t, firing(nil), "critical"); none.Details != nil {
		t.Errorf("details with no description = %q, want nil", *none.Details)
	}
}

// U5 (plan 002): the labels and the links.
func TestU5_GrafanaLabelsLinks(t *testing.T) {
	labels := map[string]string{"__name__": "x", "1x": "y", strings.Repeat("k", 129): "z", "a_long": strings.Repeat("v", 600)}
	for i := 0; i < 40; i++ {
		labels[fmt.Sprintf("l%02d", i)] = "v"
	}
	in := mustMap(t, firing(func(a *domain.GrafanaAlert) { a.Labels = labels }), "critical")
	if len(in.Labels) != 32 {
		t.Errorf("labels = %d, want 32", len(in.Labels))
	}
	for k, v := range in.Labels {
		if k == "__name__" || k == "1x" || len(k) > 128 || len([]rune(v)) > 512 {
			t.Errorf("label %q has not the rule", k)
		}
	}
	// The key a_long is before the keys l00 and so on, so its value is cut.
	if got := len([]rune(in.Labels["a_long"])); got != 512 {
		t.Errorf("value of a_long = %d characters, want 512", got)
	}

	for _, tc := range []struct {
		url  string
		keep bool
	}{
		{"https://g.example/a", true},
		{"http://g.example/a", true},
		{"javascript:alert(1)", false},
		{"https://u:p@g.example/", false},
		{"https://g.example/" + strings.Repeat("a", 3000), false},
		{"/relative", false},
	} {
		in := mustMap(t, firing(func(a *domain.GrafanaAlert) { a.GeneratorURL = tc.url }), "critical")
		if kept := len(in.Links) == 1; kept != tc.keep {
			t.Errorf("link %.30q: kept = %v, want %v", tc.url, kept, tc.keep)
		}
	}
	all := mustMap(t, firing(func(a *domain.GrafanaAlert) {
		a.GeneratorURL, a.DashboardURL = "https://g.example/a", "https://g.example/d"
		a.PanelURL, a.SilenceURL = "https://g.example/p", "https://g.example/s"
	}), "critical")
	var kinds []string
	for _, l := range all.Links {
		kinds = append(kinds, l.Kind)
	}
	if strings.Join(kinds, ",") != "generator,dashboard,panel,silence" {
		t.Errorf("link kinds = %v", kinds)
	}
}

// U12 (plan 002): a payload with only bad values still passes the domain checks.
func TestU12_GrafanaBadValuesPass(t *testing.T) {
	labels := map[string]string{"__x": "1", "bad key": "2", "k": strings.Repeat("v\x00", 400)}
	for i := 0; i < 40; i++ {
		labels[fmt.Sprintf("%s%d", strings.Repeat("l", 120), i)] = strings.Repeat("v", 600)
	}
	a := domain.GrafanaAlert{
		Status: "firing", Labels: labels,
		Annotations: map[string]string{"summary": "   ", "description": "d\x00" + strings.Repeat("é", 9000)},
		Fingerprint: "ZZ", GeneratorURL: "javascript:1", DashboardURL: "ftp://x", PanelURL: "http://", SilenceURL: "://",
	}
	in := mustMap(t, a, "info")
	if in.Summary != "Grafana alert" || len(in.Links) != 0 || in.Severity != domain.SeverityInfo {
		t.Errorf("result = %+v", in)
	}
}

// A status that is not firing and not resolved is an error.
func TestGrafanaStatusError(t *testing.T) {
	if _, err := domain.MapGrafanaAlert(domain.GrafanaAlert{Status: "pending"}, "critical"); err == nil {
		t.Fatal("status pending: no error")
	}
}
