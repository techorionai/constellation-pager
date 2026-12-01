package domain

import (
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ChannelKind is the kind of a notification channel.
type ChannelKind string

// The channel kinds.
const (
	ChannelEmail   ChannelKind = "email"
	ChannelWebhook ChannelKind = "webhook"
)

// Valid tells whether k is a known channel kind.
func (k ChannelKind) Valid() bool { return k == ChannelEmail || k == ChannelWebhook }

// WebhookFormat is the format of the body of a webhook channel.
type WebhookFormat string

// The webhook formats.
const (
	FormatSlack   WebhookFormat = "slack"
	FormatTeams   WebhookFormat = "teams"
	FormatDiscord WebhookFormat = "discord"
	FormatGeneric WebhookFormat = "generic"
)

// Valid tells whether f is a known webhook format.
func (f WebhookFormat) Valid() bool {
	return f == FormatSlack || f == FormatTeams || f == FormatDiscord || f == FormatGeneric
}

// DisabledReason tells why a channel is disabled.
type DisabledReason string

// The reasons of a disabled channel.
const (
	DisabledReasonAdmin DisabledReason = "admin"
	DisabledReasonGone  DisabledReason = "gone"
)

// Trigger is what caused a notification. The first three values are also the
// values of the field notifyOn of a channel.
type Trigger string

// The triggers of a notification.
const (
	TriggerTriggered    Trigger = "triggered"
	TriggerAcknowledged Trigger = "acknowledged"
	TriggerResolved     Trigger = "resolved"
	TriggerTest         Trigger = "test"
)

// ValidNotifyOn tells whether t can be a value of notifyOn.
func (t Trigger) ValidNotifyOn() bool {
	return t == TriggerTriggered || t == TriggerAcknowledged || t == TriggerResolved
}

// AllNotifyOn returns the default value of notifyOn.
func AllNotifyOn() []Trigger {
	return []Trigger{TriggerTriggered, TriggerAcknowledged, TriggerResolved}
}

// Limits of a channel (plan 003 D9a).
const (
	MaxChannelAddresses  = 20
	MinChannelAddressLen = 3
	MaxChannelAddressLen = 254
	MaxChannelURLLength  = 2048
	// SecretGracePeriod is the time that the previous signing secret stays valid
	// after a rotation.
	SecretGracePeriod = 24 * time.Hour
)

// Codes of the Problem of a channel.
const (
	CodeInvalidWebhookURL = "invalid_webhook_url"
	CodeWebhookURLRefused = "webhook_url_refused"
)

var channelNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Channel is a place where the pager sends the changes of an alert. It never has
// the webhook URL or a signing secret.
type Channel struct {
	ID                      string
	Name                    string
	Kind                    ChannelKind
	Enabled                 bool
	DisabledReason          DisabledReason
	MinSeverity             Severity
	NotifyOn                []Trigger
	Addresses               []string
	Format                  WebhookFormat
	URLHost                 string
	HasSigningSecret        bool
	PreviousSecretExpiresAt *time.Time
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// severityRank gives a larger number to a more severe level.
func severityRank(s Severity) int {
	switch s {
	case SeverityCritical:
		return 3
	case SeverityWarning:
		return 2
	case SeverityInfo:
		return 1
	}
	return 0
}

// Matches tells whether the channel gets a change of an alert with the severity
// and the trigger. It does not check the field enabled.
func (c Channel) Matches(sev Severity, t Trigger) bool {
	if severityRank(sev) < severityRank(c.MinSeverity) {
		return false
	}
	for _, n := range c.NotifyOn {
		if n == t {
			return true
		}
	}
	return false
}

// ChannelInput is the content of a create request of a channel.
type ChannelInput struct {
	Name        string
	Kind        ChannelKind
	Enabled     *bool
	MinSeverity Severity
	NotifyOn    []Trigger
	// Addresses is for the kind email. It is nil for the kind webhook.
	Addresses []string
	// Format and URL are for the kind webhook. They are empty for the kind email.
	Format WebhookFormat
	URL    string
}

// WithDefaults returns the input with the defaults: enabled, the minimum
// severity warning, and all 3 values of notifyOn.
func (in ChannelInput) WithDefaults() ChannelInput {
	if in.Enabled == nil {
		t := true
		in.Enabled = &t
	}
	if in.MinSeverity == "" {
		in.MinSeverity = SeverityWarning
	}
	if in.NotifyOn == nil {
		in.NotifyOn = AllNotifyOn()
	}
	return in
}

func checkChannelName(field, s string) []FieldIssue {
	if !channelNamePattern.MatchString(s) {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The name is not valid."}}
	}
	return nil
}

func checkNotifyOn(field string, v []Trigger) []FieldIssue {
	if len(v) < 1 || len(v) > 3 {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The list must have 1 to 3 values."}}
	}
	seen := map[Trigger]bool{}
	for _, t := range v {
		if !t.ValidNotifyOn() || seen[t] {
			return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "A value is not valid or is used more than one time."}}
		}
		seen[t] = true
	}
	return nil
}

func checkAddresses(field string, v []string) []FieldIssue {
	if len(v) < 1 || len(v) > MaxChannelAddresses {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The list must have 1 to 20 addresses."}}
	}
	var issues []FieldIssue
	for _, a := range v {
		if issues = checkLength(field, a, MinChannelAddressLen, MaxChannelAddressLen); issues != nil {
			return issues
		}
		if !validAddress(a) {
			return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "An address is not valid."}}
		}
	}
	return nil
}

// validAddress checks the form of one plain address: one @ with a part before
// and a part after it, and no control character, space, or angle bracket.
func validAddress(a string) bool {
	at := strings.LastIndexByte(a, '@')
	if at < 1 || at == len(a)-1 || strings.Count(a, "@") != 1 {
		return false
	}
	for _, r := range a {
		if r <= 0x20 || r == 0x7f || r == '<' || r == '>' || r == ',' || r == ';' || r == '"' || hasControl(string(r)) {
			return false
		}
	}
	return true
}

// checkURLForm checks the length of a webhook URL. The code of a URL that is too
// long is invalid_webhook_url.
func checkURLForm(field, s string) []FieldIssue {
	switch {
	case s == "":
		return []FieldIssue{{Field: field, Code: FieldRequired, Message: "The value is required."}}
	case len(s) > MaxChannelURLLength:
		return []FieldIssue{{Field: field, Code: FieldTooLong, Message: "The value is too long."}}
	}
	return nil
}

// violationOf makes the violation of a list of issues. A URL that is too long
// alone gives the code invalid_webhook_url.
func violationOf(issues []FieldIssue) *Violation {
	if len(issues) == 0 {
		return nil
	}
	code := CodeValidationFailed
	onlyURL := true
	for _, i := range issues {
		if i.Field != "/url" || i.Code != FieldTooLong {
			onlyURL = false
		}
	}
	if onlyURL {
		code = CodeInvalidWebhookURL
	}
	return &Violation{Code: code, Fields: issues}
}

// Validate checks a create request. The caller sets the defaults first.
func (in ChannelInput) Validate() *Violation {
	issues := checkChannelName("/name", in.Name)
	if in.MinSeverity != "" && !in.MinSeverity.Valid() {
		issues = append(issues, FieldIssue{Field: "/minSeverity", Code: FieldInvalidFormat, Message: "The severity is not valid."})
	}
	if in.NotifyOn != nil {
		issues = append(issues, checkNotifyOn("/notifyOn", in.NotifyOn)...)
	}
	switch in.Kind {
	case ChannelEmail:
		issues = append(issues, checkAddresses("/addresses", in.Addresses)...)
		if in.Format != "" {
			issues = append(issues, FieldIssue{Field: "/format", Code: FieldInvalidFormat, Message: "An email channel has no format."})
		}
		if in.URL != "" {
			issues = append(issues, FieldIssue{Field: "/url", Code: FieldInvalidFormat, Message: "An email channel has no URL."})
		}
	case ChannelWebhook:
		if in.Addresses != nil {
			issues = append(issues, FieldIssue{Field: "/addresses", Code: FieldInvalidFormat, Message: "A webhook channel has no addresses."})
		}
		if !in.Format.Valid() {
			issues = append(issues, FieldIssue{Field: "/format", Code: FieldInvalidFormat, Message: "The format is not valid."})
		}
		issues = append(issues, checkURLForm("/url", in.URL)...)
	default:
		issues = append(issues, FieldIssue{Field: "/kind", Code: FieldInvalidFormat, Message: "The kind is not valid."})
	}
	return violationOf(issues)
}

// ChannelUpdate is the content of an update request. A nil field does not change.
type ChannelUpdate struct {
	Name        *string
	Enabled     *bool
	MinSeverity *Severity
	NotifyOn    *[]Trigger
	Addresses   *[]string
	URL         *string
}

// Empty tells whether the update has no field.
func (u ChannelUpdate) Empty() bool {
	return u.Name == nil && u.Enabled == nil && u.MinSeverity == nil && u.NotifyOn == nil && u.Addresses == nil && u.URL == nil
}

// Fields returns the JSON names of the changed fields, in a fixed order.
func (u ChannelUpdate) Fields() []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"name", u.Name != nil}, {"enabled", u.Enabled != nil}, {"minSeverity", u.MinSeverity != nil},
		{"notifyOn", u.NotifyOn != nil}, {"addresses", u.Addresses != nil}, {"url", u.URL != nil},
	} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

// Validate checks an update request against the kind of the channel. A field of
// the other kind gives a violation.
func (u ChannelUpdate) Validate(kind ChannelKind) *Violation {
	var issues []FieldIssue
	if u.Name != nil {
		issues = append(issues, checkChannelName("/name", *u.Name)...)
	}
	if u.MinSeverity != nil && !u.MinSeverity.Valid() {
		issues = append(issues, FieldIssue{Field: "/minSeverity", Code: FieldInvalidFormat, Message: "The severity is not valid."})
	}
	if u.NotifyOn != nil {
		issues = append(issues, checkNotifyOn("/notifyOn", *u.NotifyOn)...)
	}
	if u.Addresses != nil {
		if kind == ChannelEmail {
			issues = append(issues, checkAddresses("/addresses", *u.Addresses)...)
		} else {
			issues = append(issues, FieldIssue{Field: "/addresses", Code: FieldInvalidFormat, Message: "A webhook channel has no addresses."})
		}
	}
	if u.URL != nil {
		if kind == ChannelWebhook {
			issues = append(issues, checkURLForm("/url", *u.URL)...)
		} else {
			issues = append(issues, FieldIssue{Field: "/url", Code: FieldInvalidFormat, Message: "An email channel has no URL."})
		}
	}
	return violationOf(issues)
}

// Apply changes the channel with the fields of the update, except the URL. The
// caller sets URLHost and the secret fields. An update of enabled to false sets
// the reason admin. An update of enabled to true clears the reason.
func (u ChannelUpdate) Apply(c Channel, now time.Time) Channel {
	if u.Name != nil {
		c.Name = *u.Name
	}
	if u.Enabled != nil {
		c.Enabled = *u.Enabled
		if c.Enabled {
			c.DisabledReason = ""
		} else {
			c.DisabledReason = DisabledReasonAdmin
		}
	}
	if u.MinSeverity != nil {
		c.MinSeverity = *u.MinSeverity
	}
	if u.NotifyOn != nil {
		c.NotifyOn = append([]Trigger(nil), *u.NotifyOn...)
	}
	if u.Addresses != nil {
		c.Addresses = append([]string(nil), *u.Addresses...)
	}
	c.UpdatedAt = now
	return c
}

// URLHost returns the host and the port of a webhook URL: no scheme, no path, and
// no query. It returns an empty text for a URL that cannot be read.
func URLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
