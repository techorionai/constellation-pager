package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Limits of the Grafana intake.
const (
	// MaxGrafanaAlerts is the largest number of alerts in one request.
	MaxGrafanaAlerts = 100
	// MaxLinkLength is the largest length of a link in bytes.
	MaxLinkLength = 2048
	// DefaultGrafanaSummary is the summary of an alert that has no other text.
	DefaultGrafanaSummary = "Grafana alert"
)

// Statuses of a Grafana alert.
const (
	GrafanaFiring   = "firing"
	GrafanaResolved = "resolved"
)

// ErrGrafanaStatus means that the status of a Grafana alert is not firing and
// not resolved.
var ErrGrafanaStatus = errors.New("the status of the Grafana alert is not valid")

var fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

// GrafanaAlert is the part of one Grafana alert that the service reads.
type GrafanaAlert struct {
	Status       string
	Labels       map[string]string
	Annotations  map[string]string
	Fingerprint  string
	GeneratorURL string
	DashboardURL string
	PanelURL     string
	SilenceURL   string
}

// MapGrafanaAlert maps one Grafana alert to an intake request (plan 002 D5). It
// cuts or drops a value that is too long or not valid, and never refuses the
// alert because of one field. It returns ErrGrafanaStatus for a status that is
// not firing and not resolved. The result passes Intake.Validate.
func MapGrafanaAlert(a GrafanaAlert, def Severity) (Intake, error) {
	in := Intake{DedupKey: grafanaDedupKey(a)}
	switch a.Status {
	case GrafanaFiring:
		in.Action = ActionTrigger
	case GrafanaResolved:
		in.Action = ActionResolve
		return in, nil
	default:
		return Intake{}, ErrGrafanaStatus
	}
	in.Severity = def
	if s := Severity(strings.ToLower(a.Labels["severity"])); s.Valid() {
		in.Severity = s
	}
	in.Summary = grafanaSummary(a)
	if d := cutText(stripNUL(a.Annotations["description"]), MaxDetailsLength); d != "" {
		in.Details = &d
	}
	in.Labels = grafanaLabels(a.Labels)
	in.Links = grafanaLinks(a)
	return in, nil
}

// grafanaDedupKey is the fingerprint if it is a hex text. Else it is a hash of
// the sorted labels.
func grafanaDedupKey(a GrafanaAlert) string {
	if fingerprintPattern.MatchString(a.Fingerprint) {
		return a.Fingerprint
	}
	keys := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		// The length of each part makes the input unique for each set of labels,
		// also when a text has a NUL character.
		v := a.Labels[k]
		_, _ = h.Write([]byte(strconv.Itoa(len(k)) + ":" + k + strconv.Itoa(len(v)) + ":" + v))
	}
	return "labels:" + hex.EncodeToString(h.Sum(nil))[:32]
}

// grafanaSummary is the annotation summary, the label alertname, or a fixed
// text. A value that is empty or has only spaces goes to the next value.
func grafanaSummary(a GrafanaAlert) string {
	for _, v := range []string{a.Annotations["summary"], a.Labels["alertname"]} {
		s := cutText(replaceControl(v), MaxSummaryLength)
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return DefaultGrafanaSummary
}

// replaceControl changes each control character to a space.
func replaceControl(s string) string {
	if !hasControl(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if hasControl(string(r)) {
			r = ' '
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stripNUL(s string) string { return strings.ReplaceAll(s, "\x00", " ") }

// cutText cuts s to n characters at a character boundary.
func cutText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for count := 0; count < n; count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}

// grafanaLabels keeps the labels with a valid key and no __ prefix. It keeps the
// first 32 by key order and cuts each value to 512 characters.
func grafanaLabels(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k := range in {
		if strings.HasPrefix(k, "__") || utf8.RuneCountInString(k) > MaxLabelKeyLength || !labelKeyPattern.MatchString(k) {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > MaxLabels {
		keys = keys[:MaxLabels]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = cutText(stripNUL(in[k]), MaxLabelValueLen)
	}
	return out
}

func grafanaLinks(a GrafanaAlert) []Link {
	var out []Link
	for _, l := range []Link{
		{Kind: "generator", URL: a.GeneratorURL}, {Kind: "dashboard", URL: a.DashboardURL},
		{Kind: "panel", URL: a.PanelURL}, {Kind: "silence", URL: a.SilenceURL},
	} {
		if validLinkURL(l.URL) {
			out = append(out, l)
		}
	}
	return out
}

// validLinkURL tells whether s is an absolute http or https URL with no user
// info and a maximum of 2048 bytes.
func validLinkURL(s string) bool {
	if s == "" || len(s) > MaxLinkLength || hasControl(s) {
		return false
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}
