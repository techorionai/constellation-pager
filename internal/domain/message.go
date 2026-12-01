package domain

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the message content (plan 003 D9).
const (
	MaxEmailSubjectLength = 200
	MaxDiscordContent     = 2000
)

// Message is the content of one notification. Alert is nil for a test
// notification.
type Message struct {
	NotificationID string
	Trigger        Trigger
	Alert          *Alert
	ChannelName    string
	SentAt         time.Time
}

// isControlRune tells whether r is a control character in the sense of
// CheckText.
func isControlRune(r rune) bool { return hasControl(string(r)) }

// CleanLine changes each control character of s to a space. The alert fields
// come from outside, so a message must not carry a line break or a bidirectional
// control from them.
func CleanLine(s string) string {
	return strings.Map(func(r rune) rune {
		if isControlRune(r) {
			return ' '
		}
		return r
	}, s)
}

// cleanMultiline keeps the line feed and the tab and changes each other control
// character to a space. A CR LF pair becomes one line feed.
func cleanMultiline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if isControlRune(r) {
			return ' '
		}
		return r
	}, s)
}

// truncateRunes cuts s to at most n characters.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// TestText is the fixed text of a test notification.
func TestText(channelName string) string {
	return "Test notification from Constellation Pager for channel " + CleanLine(channelName) + "."
}

// headline returns "[SEVERITY] Status: summary", cleaned.
func (m Message) headline() string {
	a := m.Alert
	return "[" + strings.ToUpper(string(a.Severity)) + "] " + upperFirst(string(m.Trigger)) + ": " + CleanLine(a.Summary)
}

// bodyLines returns the lines after the headline: the origin, the first
// trigger time, the occurrence count, and the links.
func (m Message) bodyLines() []string {
	a := m.Alert
	lines := []string{
		"Origin: " + CleanLine(a.Origin.Key()),
		"First triggered: " + a.FirstTriggeredAt.UTC().Format(time.RFC3339),
		"Occurrences: " + strconv.Itoa(a.OccurrenceCount),
	}
	for _, l := range a.Links {
		lines = append(lines, "Link ("+CleanLine(l.Kind)+"): "+CleanLine(l.URL))
	}
	return lines
}

// PlainText is the text of a chat message. It has no details of the alert.
func (m Message) PlainText() string {
	if m.Alert == nil {
		return TestText(m.ChannelName)
	}
	return m.headline() + "\n" + strings.Join(m.bodyLines(), "\n")
}

// EmailSubject returns the subject of an email: "[SEVERITY] Status: summary", or
// "[TEST] Constellation Pager channel <name>" for a test. It has one line and a
// maximum of 200 characters.
func (m Message) EmailSubject() string {
	if m.Alert == nil {
		return truncateRunes("[TEST] Constellation Pager channel "+CleanLine(m.ChannelName), MaxEmailSubjectLength)
	}
	return strings.TrimRight(truncateRunes(m.headline(), MaxEmailSubjectLength), " ")
}

// EmailText returns the text part of an email. It has the details of the alert.
func (m Message) EmailText() string {
	if m.Alert == nil {
		return TestText(m.ChannelName) + "\n"
	}
	var b strings.Builder
	b.WriteString(m.PlainText())
	b.WriteString("\nAlert ID: " + m.Alert.ID + "\n")
	if m.Alert.Details != nil && *m.Alert.Details != "" {
		b.WriteString("\nDetails:\n" + cleanMultiline(*m.Alert.Details) + "\n")
	}
	return b.String()
}

// marshal makes JSON with no HTML escape, so that the characters < > & stay as
// they are.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// markdownEscaper puts a backslash before each character that starts markdown.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "~", `\~`, ">", `\>`, "#", `\#`, "|", `\|`,
)

// SlackBody returns the body of a Slack incoming webhook.
func (m Message) SlackBody() ([]byte, error) {
	return marshal(map[string]string{"text": slackEscaper.Replace(m.PlainText())})
}

// DiscordBody returns the body of a Discord webhook. allowed_mentions.parse is
// empty, so that no text mentions a user, a role, or everyone.
func (m Message) DiscordBody() ([]byte, error) {
	return marshal(map[string]any{
		"content":          m.discordContent(),
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
}

// discordContent escapes the text one character at a time and stops before the
// limit, so that the cut never splits an escape pair. The URL of a link is not
// escaped, so that Discord shows it as a link.
func (m Message) discordContent() string {
	var b strings.Builder
	n := 0
	add := func(text string, escape bool) bool {
		for _, r := range text {
			unit := string(r)
			if escape {
				unit = markdownEscaper.Replace(unit)
			}
			size := utf8.RuneCountInString(unit)
			if n+size > MaxDiscordContent {
				return false
			}
			b.WriteString(unit)
			n += size
		}
		return true
	}
	if m.Alert == nil {
		add(TestText(m.ChannelName), true)
		return b.String()
	}
	if !add(m.headline(), true) {
		return b.String()
	}
	lines := m.bodyLines()
	for _, l := range lines[:3] {
		if !add("\n", false) || !add(l, true) {
			return b.String()
		}
	}
	for _, l := range m.Alert.Links {
		if !add("\n", false) || !add("Link ("+CleanLine(l.Kind)+"): ", true) || !add(CleanLine(l.URL), false) {
			return b.String()
		}
	}
	return b.String()
}

// TeamsBody returns the body of a Microsoft Teams Workflows webhook: a message
// with one Adaptive Card.
func (m Message) TeamsBody() ([]byte, error) {
	var blocks []map[string]any
	if m.Alert == nil {
		blocks = append(blocks, map[string]any{"type": "TextBlock", "text": markdownEscaper.Replace(TestText(m.ChannelName)), "wrap": true})
	} else {
		blocks = append(blocks, map[string]any{
			"type": "TextBlock", "text": markdownEscaper.Replace(m.headline()), "wrap": true, "weight": "Bolder",
		})
		for _, l := range m.bodyLines() {
			blocks = append(blocks, map[string]any{"type": "TextBlock", "text": markdownEscaper.Replace(l), "wrap": true, "spacing": "None"})
		}
	}
	return marshal(map[string]any{
		"type": "message",
		"attachments": []any{map[string]any{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content": map[string]any{
				"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
				"type":    "AdaptiveCard",
				"version": "1.2",
				"body":    blocks,
			},
		}},
	})
}

// The JSON of the alert in the generic body. It has the fields of the Alert model
// of the contract.
type genericPrincipal struct {
	PrincipalID   string `json:"principalId"`
	PrincipalType string `json:"principalType"`
}

type genericOrigin struct {
	Kind     string `json:"kind"`
	SourceID string `json:"sourceId,omitempty"`
	App      string `json:"app,omitempty"`
}

type genericLink struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

type genericResource struct {
	App  string `json:"app"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

type genericResolver struct {
	Kind          string `json:"kind"`
	PrincipalID   string `json:"principalId,omitempty"`
	PrincipalType string `json:"principalType,omitempty"`
}

type genericAlert struct {
	ID               string            `json:"id"`
	Origin           genericOrigin     `json:"origin"`
	DedupKey         string            `json:"dedupKey"`
	Status           string            `json:"status"`
	Severity         string            `json:"severity"`
	Summary          string            `json:"summary"`
	Details          *string           `json:"details,omitempty"`
	Labels           map[string]string `json:"labels"`
	Links            []genericLink     `json:"links"`
	Resource         *genericResource  `json:"resource,omitempty"`
	OccurrenceCount  int               `json:"occurrenceCount"`
	FirstTriggeredAt time.Time         `json:"firstTriggeredAt"`
	LastTriggeredAt  time.Time         `json:"lastTriggeredAt"`
	AcknowledgedAt   *time.Time        `json:"acknowledgedAt,omitempty"`
	AcknowledgedBy   *genericPrincipal `json:"acknowledgedBy,omitempty"`
	ResolvedAt       *time.Time        `json:"resolvedAt,omitempty"`
	ResolvedBy       *genericResolver  `json:"resolvedBy,omitempty"`
	CreatedAt        time.Time         `json:"createdAt"`
	UpdatedAt        time.Time         `json:"updatedAt"`
}

type genericBody struct {
	Type   string        `json:"type"`
	Alert  *genericAlert `json:"alert,omitempty"`
	SentAt time.Time     `json:"sentAt"`
}

// GenericBody returns the body of a generic webhook: the model
// PagerWebhookAlertBody of the contract. For a test, alert is not present.
func (m Message) GenericBody() ([]byte, error) {
	b := genericBody{Type: string(m.Trigger), SentAt: m.SentAt.UTC()}
	if a := m.Alert; a != nil {
		g := genericAlert{
			ID: a.ID, Origin: genericOrigin{Kind: string(a.Origin.Kind), SourceID: a.Origin.SourceID, App: a.Origin.App},
			DedupKey: a.DedupKey, Status: string(a.Status), Severity: string(a.Severity), Summary: a.Summary, Details: a.Details,
			Labels: a.Labels, Links: make([]genericLink, 0, len(a.Links)), OccurrenceCount: a.OccurrenceCount,
			FirstTriggeredAt: a.FirstTriggeredAt.UTC(), LastTriggeredAt: a.LastTriggeredAt.UTC(),
			AcknowledgedAt: a.AcknowledgedAt, ResolvedAt: a.ResolvedAt, CreatedAt: a.CreatedAt.UTC(), UpdatedAt: a.UpdatedAt.UTC(),
		}
		if g.Labels == nil {
			g.Labels = map[string]string{}
		}
		for _, l := range a.Links {
			g.Links = append(g.Links, genericLink(l))
		}
		if a.Resource != nil {
			g.Resource = &genericResource{App: a.Resource.App, Type: a.Resource.Type, ID: a.Resource.ID}
		}
		if a.AcknowledgedBy != nil {
			g.AcknowledgedBy = &genericPrincipal{PrincipalID: a.AcknowledgedBy.ID, PrincipalType: a.AcknowledgedBy.Type}
		}
		if r := a.ResolvedBy; r != nil {
			g.ResolvedBy = &genericResolver{Kind: string(r.Kind)}
			if r.Principal != nil {
				g.ResolvedBy.PrincipalID, g.ResolvedBy.PrincipalType = r.Principal.ID, r.Principal.Type
			}
		}
		b.Alert = &g
	}
	return marshal(b)
}

// Body returns the body of a webhook request for the format.
func (m Message) Body(f WebhookFormat) ([]byte, error) {
	switch f {
	case FormatSlack:
		return m.SlackBody()
	case FormatDiscord:
		return m.DiscordBody()
	case FormatTeams:
		return m.TeamsBody()
	default:
		return m.GenericBody()
	}
}
