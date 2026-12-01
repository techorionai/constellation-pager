package domain_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// U2 (plan 003): the match rule. minSeverity warning gets critical and warning but
// not info. A channel without resolved gets no resolve.
func TestU2_Match(t *testing.T) {
	c := domain.Channel{MinSeverity: domain.SeverityWarning, NotifyOn: domain.AllNotifyOn()}
	for sev, want := range map[domain.Severity]bool{domain.SeverityCritical: true, domain.SeverityWarning: true, domain.SeverityInfo: false} {
		if got := c.Matches(sev, domain.TriggerTriggered); got != want {
			t.Errorf("severity %s: match = %v, want %v", sev, got, want)
		}
	}
	c.NotifyOn = []domain.Trigger{domain.TriggerTriggered, domain.TriggerAcknowledged}
	if c.Matches(domain.SeverityCritical, domain.TriggerResolved) {
		t.Error("a resolve matches a channel without resolved")
	}
	if c.Matches(domain.SeverityCritical, domain.TriggerTest) {
		t.Error("a test trigger matches by notifyOn")
	}
}

func emailInput(name string, addrs ...string) domain.ChannelInput {
	return domain.ChannelInput{Name: name, Kind: domain.ChannelEmail, Addresses: addrs}.WithDefaults()
}

func hasField(v *domain.Violation, field string) bool {
	if v == nil {
		return false
	}
	for _, f := range v.Fields {
		if f.Field == field {
			return true
		}
	}
	return false
}

// U13: the field rules. Each error names the field.
func TestU13_FieldRules(t *testing.T) {
	name := func(n int) string { return "a" + strings.Repeat("b", n-1) }
	addr := func(n int) string { return strings.Repeat("a", n-len("@e.co")) + "@e.co" }
	list := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "a@example.com"
		}
		return out
	}
	cases := []struct {
		name  string
		in    domain.ChannelInput
		valid bool
		field string
	}{
		{"name 63", emailInput(name(63), "a@example.com"), true, ""},
		{"name 64", emailInput(name(64), "a@example.com"), false, "/name"},
		{"name Bad", emailInput("Bad", "a@example.com"), false, "/name"},
		{"20 addresses", emailInput("x", list(20)...), true, ""},
		{"21 addresses", emailInput("x", list(21)...), false, "/addresses"},
		{"address 254", emailInput("x", addr(254)), true, ""},
		{"address 255", emailInput("x", addr(255)), false, "/addresses"},
		{"address 2", emailInput("x", "a@"), false, "/addresses"},
		{"url 2048", domain.ChannelInput{Name: "x", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://e.co/" + strings.Repeat("a", 2048-13)}, true, ""},
		{"url 2049", domain.ChannelInput{Name: "x", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://e.co/" + strings.Repeat("a", 2049-13)}, false, "/url"},
		{"addresses on webhook", domain.ChannelInput{Name: "x", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: "https://e.co/", Addresses: []string{"a@e.co"}}, false, "/addresses"},
		{"url on email", func() domain.ChannelInput {
			in := emailInput("x", "a@example.com")
			in.URL = "https://e.co/"
			return in
		}(), false, "/url"},
		{"duplicate notifyOn", func() domain.ChannelInput {
			in := emailInput("x", "a@example.com")
			in.NotifyOn = []domain.Trigger{domain.TriggerResolved, domain.TriggerResolved}
			return in
		}(), false, "/notifyOn"},
	}
	for _, tc := range cases {
		v := tc.in.Validate()
		if tc.valid != (v == nil) {
			t.Errorf("%s: violation = %+v, want valid = %v", tc.name, v, tc.valid)
			continue
		}
		if !tc.valid && !hasField(v, tc.field) {
			t.Errorf("%s: violation = %+v, want the field %s", tc.name, v, tc.field)
		}
	}
	if v := (domain.ChannelInput{Name: "x", Kind: domain.ChannelWebhook, Format: domain.FormatSlack, URL: strings.Repeat("a", 2049)}).Validate(); v == nil || v.Code != domain.CodeInvalidWebhookURL {
		t.Errorf("long URL: violation = %+v, want the code invalid_webhook_url", v)
	}
}

// U14: the update rules.
func TestU14_UpdateRules(t *testing.T) {
	if !(domain.ChannelUpdate{}).Empty() {
		t.Error("an update with no field is not empty")
	}
	addrs, url := []string{"a@example.com"}, "https://e.co/x"
	if v := (domain.ChannelUpdate{Addresses: &addrs}).Validate(domain.ChannelWebhook); !hasField(v, "/addresses") {
		t.Errorf("addresses on a webhook channel: %+v", v)
	}
	if v := (domain.ChannelUpdate{URL: &url}).Validate(domain.ChannelEmail); !hasField(v, "/url") {
		t.Errorf("url on an email channel: %+v", v)
	}
	if v := (domain.ChannelUpdate{Addresses: &addrs}).Validate(domain.ChannelEmail); v != nil {
		t.Errorf("addresses on an email channel: %+v", v)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	off, on := false, true
	c := domain.Channel{Enabled: true}
	c = domain.ChannelUpdate{Enabled: &off}.Apply(c, now)
	if c.Enabled || c.DisabledReason != domain.DisabledReasonAdmin {
		t.Errorf("disable: %+v", c)
	}
	c.DisabledReason = domain.DisabledReasonGone
	c = domain.ChannelUpdate{Enabled: &on}.Apply(c, now)
	if !c.Enabled || c.DisabledReason != "" {
		t.Errorf("enable: %+v", c)
	}
	if got := strings.Join((domain.ChannelUpdate{Enabled: &on, URL: &url}).Fields(), ","); got != "enabled,url" {
		t.Errorf("fields = %s", got)
	}
}

func TestURLHost(t *testing.T) {
	if got := domain.URLHost("https://hooks.example.com:8443/services/T0/B0/secret?x=1"); got != "hooks.example.com:8443" {
		t.Errorf("host = %q", got)
	}
}

func alertFixture() domain.Alert {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	return domain.Alert{
		ID: "11111111-1111-4111-8111-111111111111", Origin: domain.Origin{Kind: domain.OriginService, App: "billing"}, DedupKey: "k",
		Status: domain.StatusTriggered, Severity: domain.SeverityCritical, Summary: "Disk full", Labels: map[string]string{"host": "h1"},
		Links:           []domain.Link{{Kind: "runbook", URL: "https://wiki.example.com/disk"}},
		OccurrenceCount: 3, FirstTriggeredAt: at, LastTriggeredAt: at, CreatedAt: at, UpdatedAt: at,
	}
}

func messageOf(a domain.Alert) domain.Message {
	return domain.Message{NotificationID: "n-1", Trigger: domain.TriggerTriggered, Alert: &a, ChannelName: "chan", SentAt: a.CreatedAt}
}

// U3: control characters in the summary become spaces.
func TestU3_ControlCharacters(t *testing.T) {
	a := alertFixture()
	a.Summary = "line1\nline2\tend"
	text := messageOf(a).PlainText()
	if !strings.Contains(text, "line1 line2 end") {
		t.Errorf("text = %q", text)
	}
}

// U4: the subject of an email has one line of 200 characters or less.
func TestU4_EmailSubject(t *testing.T) {
	a := alertFixture()
	a.Summary = strings.Repeat("x", 300) + "\r\nBcc: x@y.example"
	s := messageOf(a).EmailSubject()
	if len([]rune(s)) > domain.MaxEmailSubjectLength || strings.ContainsAny(s, "\r\n") {
		t.Errorf("subject = %q", s)
	}
	a.Summary = "short\r\nBcc: x@y.example"
	s = messageOf(a).EmailSubject()
	if strings.ContainsAny(s, "\r\n") || !strings.HasPrefix(s, "[CRITICAL] Triggered: short") {
		t.Errorf("subject = %q", s)
	}
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("body %q: %v", raw, err)
	}
	return m
}

// U5: the Slack body escapes the 3 characters.
func TestU5_Slack(t *testing.T) {
	a := alertFixture()
	a.Summary = "<!channel> & <https://evil.example|click>"
	raw, err := messageOf(a).SlackBody()
	if err != nil {
		t.Fatal(err)
	}
	text, _ := decode(t, raw)["text"].(string)
	if !strings.Contains(text, "&lt;!channel&gt; &amp; &lt;https://evil.example|click&gt;") {
		t.Errorf("text = %q", text)
	}
	if strings.Contains(text, "<!channel>") {
		t.Error("the text has an unescaped mention")
	}
}

// U6: the Discord body sets allowed_mentions to an empty parse and cuts the text.
func TestU6_Discord(t *testing.T) {
	a := alertFixture()
	a.Summary = "@everyone " + strings.Repeat("y", 400)
	a.Links = nil
	for range 20 {
		a.Links = append(a.Links, domain.Link{Kind: "runbook", URL: "https://wiki.example.com/" + strings.Repeat("z", 200)})
	}
	raw, err := messageOf(a).DiscordBody()
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, raw)
	parse := m["allowed_mentions"].(map[string]any)["parse"].([]any)
	if len(parse) != 0 {
		t.Errorf("parse = %v", parse)
	}
	if n := len([]rune(m["content"].(string))); n > domain.MaxDiscordContent || n < 1900 {
		t.Errorf("content length = %d", n)
	}
	if !strings.Contains(string(raw), `"parse":[]`) {
		t.Errorf("the body has no empty parse list: %s", raw)
	}
}

// U6b: the Discord cut never leaves a trailing backslash or splits an escape
// pair, and a link URL has no backslash.
func TestU6b_DiscordCutAndLinks(t *testing.T) {
	a := alertFixture()
	a.Summary = strings.Repeat("*", 3000)
	a.Links = nil
	raw, err := messageOf(a).DiscordBody()
	if err != nil {
		t.Fatal(err)
	}
	content := decode(t, raw)["content"].(string)
	if n := len([]rune(content)); n > domain.MaxDiscordContent {
		t.Errorf("content length = %d", n)
	}
	if strings.Count(content, `\*`) != strings.Count(content, "*") {
		t.Errorf("the cut split an escape pair")
	}
	a = alertFixture()
	a.Links = []domain.Link{{Kind: "runbook", URL: "https://wiki.example.com/a_b(c)"}}
	raw, err = messageOf(a).DiscordBody()
	if err != nil {
		t.Fatal(err)
	}
	if c := decode(t, raw)["content"].(string); !strings.Contains(c, "https://wiki.example.com/a_b(c)") {
		t.Errorf("the link URL is changed: %q", c)
	}
}

// U7: the Teams body is a message with one Adaptive Card. The summary is in a
// TextBlock.
func TestU7_Teams(t *testing.T) {
	raw, err := messageOf(alertFixture()).TeamsBody()
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, raw)
	att := m["attachments"].([]any)
	if m["type"] != "message" || len(att) != 1 {
		t.Fatalf("body = %s", raw)
	}
	a := att[0].(map[string]any)
	if a["contentType"] != "application/vnd.microsoft.card.adaptive" {
		t.Errorf("contentType = %v", a["contentType"])
	}
	card := a["content"].(map[string]any)
	body := card["body"].([]any)
	first := body[0].(map[string]any)
	if card["type"] != "AdaptiveCard" || first["type"] != "TextBlock" || !strings.Contains(first["text"].(string), "Disk full") {
		t.Errorf("card = %v", card)
	}
}

// The text of a test notification has the channel name and no alert data.
func TestTestTexts(t *testing.T) {
	m := domain.Message{NotificationID: "n-1", Trigger: domain.TriggerTest, ChannelName: "chan", SentAt: time.Now()}
	want := "Test notification from Constellation Pager for channel chan."
	if got := m.PlainText(); got != want {
		t.Errorf("text = %q", got)
	}
	if got := m.EmailSubject(); got != "[TEST] Constellation Pager channel chan" {
		t.Errorf("subject = %q", got)
	}
	for f, body := range map[domain.WebhookFormat]func() ([]byte, error){
		domain.FormatSlack: m.SlackBody, domain.FormatDiscord: m.DiscordBody, domain.FormatTeams: m.TeamsBody,
	} {
		raw, err := body()
		if err != nil || !strings.Contains(string(raw), "channel chan") || strings.Contains(string(raw), "Disk") {
			t.Errorf("%s: %s, %v", f, raw, err)
		}
	}
	raw, err := m.GenericBody()
	if err != nil {
		t.Fatal(err)
	}
	g := decode(t, raw)
	if _, has := g["alert"]; has || g["type"] != "test" || g["sentAt"] == nil {
		t.Errorf("generic test body = %s", raw)
	}
}

// The email text has the details. The chat text has none.
func TestDetailsOnlyInEmail(t *testing.T) {
	a := alertFixture()
	d := "private details"
	a.Details = &d
	m := messageOf(a)
	if !strings.Contains(m.EmailText(), d) {
		t.Error("the email has no details")
	}
	if strings.Contains(m.PlainText(), d) {
		t.Error("the chat text has the details")
	}
}
