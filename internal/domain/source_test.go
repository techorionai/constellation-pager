package domain_test

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// U1 (plan 002): a new token has 47 characters with the prefix pgi_. The hash is
// 32 bytes and the hint is the last 4 characters. A token of 46 characters and a
// token with a plus character are not valid.
func TestU1_SourceToken(t *testing.T) {
	tok, err := domain.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 47 || !strings.HasPrefix(tok, "pgi_") || !domain.ValidToken(tok) {
		t.Fatalf("token = %q, want 47 characters with the prefix pgi_", tok)
	}
	if h := domain.TokenHint(tok); h != tok[len(tok)-4:] || len(h) != 4 {
		t.Fatalf("hint = %q", h)
	}
	if len(domain.HashToken(tok)) != 32 {
		t.Fatal("the hash is not 32 bytes")
	}
	other, _ := domain.NewToken()
	if other == tok {
		t.Fatal("two tokens are the same")
	}
	if domain.ValidToken(tok[:46]) {
		t.Error("a token of 46 characters is valid")
	}
	if domain.ValidToken(tok[:46] + "+") {
		t.Error("a token with + is valid")
	}
}

// U11 (plan 002): the checks of the alert source fields.
func TestU11_SourceChecks(t *testing.T) {
	str := func(n int) *string { s := strings.Repeat("a", n); return &s }
	sev := func(s string) domain.Severity { return domain.Severity(s) }
	name63 := "a" + strings.Repeat("b", 62)
	valid := func(mod func(*domain.SourceInput)) domain.SourceInput {
		in := domain.SourceInput{Name: "grafana", Kind: domain.SourceGrafana, DefaultSeverity: domain.SeverityCritical}
		mod(&in)
		return in
	}
	lf := "a\nb"
	for _, tc := range []struct {
		name  string
		in    domain.SourceInput
		field string
	}{
		{"name 63", valid(func(i *domain.SourceInput) { i.Name = name63 }), ""},
		{"name 64", valid(func(i *domain.SourceInput) { i.Name = name63 + "b" }), "/name"},
		{"name Bad", valid(func(i *domain.SourceInput) { i.Name = "Bad" }), "/name"},
		{"description 1024", valid(func(i *domain.SourceInput) { i.Description = str(1024) }), ""},
		{"description 1025", valid(func(i *domain.SourceInput) { i.Description = str(1025) }), "/description"},
		{"description LF", valid(func(i *domain.SourceInput) { i.Description = &lf }), "/description"},
		{"severity high", valid(func(i *domain.SourceInput) { i.DefaultSeverity = sev("high") }), "/defaultSeverity"},
		{"kind alertmanager", valid(func(i *domain.SourceInput) { i.Kind = "alertmanager" }), "/kind"},
	} {
		v := tc.in.Validate()
		switch {
		case tc.field == "" && v != nil:
			t.Errorf("%s: violation %+v, want valid", tc.name, v)
		case tc.field != "" && (v == nil || v.Code != domain.CodeValidationFailed || v.Fields[0].Field != tc.field):
			t.Errorf("%s: violation %+v, want field %s", tc.name, v, tc.field)
		}
	}

	if got := (domain.SourceInput{Name: "x", Kind: domain.SourceGrafana}).WithDefaults().DefaultSeverity; got != domain.SeverityCritical {
		t.Errorf("default severity = %q, want critical", got)
	}
	if !(domain.SourceUpdate{}).Empty() {
		t.Error("an update with no field is not empty")
	}
	name := "x"
	if u := (domain.SourceUpdate{Name: &name}); u.Empty() || len(u.Fields()) != 1 || u.Fields()[0] != "name" {
		t.Errorf("update fields = %v", u.Fields())
	}
	bad := "Bad"
	if v := (domain.SourceUpdate{Name: &bad}).Validate(); v == nil || v.Fields[0].Field != "/name" {
		t.Errorf("update with a bad name: %+v", v)
	}
}
