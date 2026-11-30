package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"regexp"
	"time"
)

// SourceKind is the kind of an alert source.
type SourceKind string

// The source kinds of this release.
const (
	SourceGrafana SourceKind = "grafana"
)

// Valid tells whether k is a known source kind.
func (k SourceKind) Valid() bool { return k == SourceGrafana }

// Limits of an alert source (contracts#37 D7).
const (
	MaxSourceDescriptionLength = 1024
	// TokenPrefix is the start of an intake token.
	TokenPrefix = "pgi_"
	// tokenBytes is the number of random bytes of a token.
	tokenBytes = 32
	// TokenHintLength is the number of characters of the token hint.
	TokenHintLength = 4
	// DefaultGracePeriod is the time that the previous token stays valid after a
	// rotation with no grace period in the request.
	DefaultGracePeriod = 24 * time.Hour
	// MaxGracePeriod is the largest grace period of a rotation.
	MaxGracePeriod = 24 * time.Hour
)

var (
	sourceNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	tokenPattern      = regexp.MustCompile(`^pgi_[A-Za-z0-9_-]{43}$`)
)

// AlertSource is a source that sends alerts to the intake of the pager, for
// example one Grafana. It never has the token or the hash of the token.
type AlertSource struct {
	ID                     string
	Name                   string
	Kind                   SourceKind
	Description            *string
	DefaultSeverity        Severity
	TokenHint              string
	PreviousTokenExpiresAt *time.Time
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

// NewToken makes an intake token: the prefix pgi_ and the base64url form of 32
// random bytes with no padding. It is 47 characters long.
func NewToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("make the intake token: %w", err)
	}
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidToken tells whether s has the form of an intake token.
func ValidToken(s string) bool { return tokenPattern.MatchString(s) }

// HashToken returns the SHA-256 hash of a token. The service stores the hash and
// never the token. A random token of 256 bits needs no slow hash.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// TokenHint returns the last characters of a token.
func TokenHint(token string) string {
	if len(token) < TokenHintLength {
		return token
	}
	return token[len(token)-TokenHintLength:]
}

// SourceInput is the content of a create request of an alert source.
type SourceInput struct {
	Name            string
	Kind            SourceKind
	Description     *string
	DefaultSeverity Severity
}

// SourceUpdate is the content of an update request. A nil field does not change.
type SourceUpdate struct {
	Name            *string
	Description     *string
	DefaultSeverity *Severity
}

// Empty tells whether the update has no field.
func (u SourceUpdate) Empty() bool {
	return u.Name == nil && u.Description == nil && u.DefaultSeverity == nil
}

// Fields returns the JSON names of the changed fields, in a fixed order.
func (u SourceUpdate) Fields() []string {
	var out []string
	if u.Name != nil {
		out = append(out, "name")
	}
	if u.Description != nil {
		out = append(out, "description")
	}
	if u.DefaultSeverity != nil {
		out = append(out, "defaultSeverity")
	}
	return out
}

func checkSourceName(field, s string) []FieldIssue {
	if !sourceNamePattern.MatchString(s) {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The name is not valid."}}
	}
	return nil
}

func checkSourceDescription(field, s string) []FieldIssue {
	if issues := checkLength(field, s, 0, MaxSourceDescriptionLength); issues != nil {
		return issues
	}
	return CheckText(field, s)
}

func checkSourceSeverity(field string, s Severity) []FieldIssue {
	if !s.Valid() {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The severity is not valid."}}
	}
	return nil
}

// Validate checks a create request. An empty DefaultSeverity is valid and means
// critical: the caller sets it with WithDefaults first.
func (in SourceInput) Validate() *Violation {
	issues := checkSourceName("/name", in.Name)
	if !in.Kind.Valid() {
		issues = append(issues, FieldIssue{Field: "/kind", Code: FieldInvalidFormat, Message: "The kind is not valid."})
	}
	if in.Description != nil {
		issues = append(issues, checkSourceDescription("/description", *in.Description)...)
	}
	issues = append(issues, checkSourceSeverity("/defaultSeverity", in.DefaultSeverity)...)
	if len(issues) == 0 {
		return nil
	}
	return &Violation{Code: CodeValidationFailed, Fields: issues}
}

// WithDefaults returns the input with the default severity critical.
func (in SourceInput) WithDefaults() SourceInput {
	if in.DefaultSeverity == "" {
		in.DefaultSeverity = SeverityCritical
	}
	return in
}

// Validate checks an update request. A request with no field is not a case of
// this check: the caller finds it with Empty.
func (u SourceUpdate) Validate() *Violation {
	var issues []FieldIssue
	if u.Name != nil {
		issues = append(issues, checkSourceName("/name", *u.Name)...)
	}
	if u.Description != nil {
		issues = append(issues, checkSourceDescription("/description", *u.Description)...)
	}
	if u.DefaultSeverity != nil {
		issues = append(issues, checkSourceSeverity("/defaultSeverity", *u.DefaultSeverity)...)
	}
	if len(issues) == 0 {
		return nil
	}
	return &Violation{Code: CodeValidationFailed, Fields: issues}
}
