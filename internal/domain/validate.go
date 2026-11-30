package domain

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Codes of the Problem of a request with content that is not valid.
const (
	CodeValidationFailed = "validation_failed"
	CodeAppClaimRequired = "app_claim_required"
)

// Codes of a field error.
const (
	FieldRequired      = "required"
	FieldTooLong       = "too_long"
	FieldTooMany       = "too_many"
	FieldInvalidFormat = "invalid_format"
)

// Limits of the intake (contracts#37 D6).
const (
	MaxDedupKeyLength = 255
	MaxSummaryLength  = 500
	MaxDetailsLength  = 4096
	MaxLabels         = 32
	MaxLabelKeyLength = 128
	MaxLabelValueLen  = 512
	MaxAppKeyLength   = 32
	MaxResourceType   = 64
	MaxResourceIDLen  = 128
)

var (
	dedupKeyPattern   = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)
	labelKeyPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	appKeyPattern     = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	resourceTypePat   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	resourceIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
	uuidLowerPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	pointerEscaper    = strings.NewReplacer("~", "~0", "/", "~1")
)

// FieldIssue is one field that breaks a rule. Field is a JSON Pointer.
type FieldIssue struct {
	Field   string
	Code    string
	Message string
}

// Violation is the result of a failed check.
type Violation struct {
	Code   string
	Fields []FieldIssue
}

// ValidAppKey tells whether s is an app key: lower case letters, digits, and
// underscores, a letter first, and a maximum of 32 characters.
func ValidAppKey(s string) bool {
	return len(s) >= 1 && len(s) <= MaxAppKeyLength && appKeyPattern.MatchString(s)
}

// ValidUUID tells whether s is a UUID in lower case text form.
func ValidUUID(s string) bool { return uuidLowerPattern.MatchString(s) }

// hasControl tells whether s has a control character: U+0000 to U+001F, U+007F
// to U+009F (C0, DEL, and C1 controls), the line separator U+2028, the
// paragraph separator U+2029, or a bidirectional control (U+061C, U+200E,
// U+200F, U+202A to U+202E, and U+2066 to U+2069).
func hasControl(s string) bool {
	for _, r := range s {
		switch {
		case r < 0x20, r >= 0x7f && r <= 0x9f:
			return true
		case r == 0x061c, r == 0x200e, r == 0x200f, r == 0x2028, r == 0x2029:
			return true
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return true
		}
	}
	return false
}

// CheckText checks a text that must have no control character. It returns the
// issues of the field.
func CheckText(field, s string) []FieldIssue {
	if hasControl(s) {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The text must not have a control character."}}
	}
	return nil
}

// checkNoNUL checks that a free text has no NUL character, which the database
// cannot store.
func checkNoNUL(field, s string) []FieldIssue {
	if strings.ContainsRune(s, 0) {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The text must not have a NUL character."}}
	}
	return nil
}

func checkLength(field, s string, minLen, maxLen int) []FieldIssue {
	n := utf8.RuneCountInString(s)
	switch {
	case n < minLen:
		return []FieldIssue{{Field: field, Code: FieldRequired, Message: "The value is required."}}
	case n > maxLen:
		return []FieldIssue{{Field: field, Code: FieldTooLong, Message: "The value is too long."}}
	}
	return nil
}

// CheckDedupKey checks a dedup key.
func CheckDedupKey(field, s string) []FieldIssue {
	if issues := checkLength(field, s, 1, MaxDedupKeyLength); issues != nil {
		return issues
	}
	if !dedupKeyPattern.MatchString(s) {
		return []FieldIssue{{Field: field, Code: FieldInvalidFormat, Message: "The value has a character that is not allowed."}}
	}
	return nil
}

// CheckLabels checks a set of labels: a maximum of 32 entries, a key of 1 to
// 128 characters with the label key pattern, and a value of 0 to 512 characters.
func CheckLabels(field string, labels map[string]string) []FieldIssue {
	if len(labels) > MaxLabels {
		return []FieldIssue{{Field: field, Code: FieldTooMany, Message: "The labels have too many entries."}}
	}
	var issues []FieldIssue
	for k, v := range labels {
		if n := utf8.RuneCountInString(k); n < 1 || n > MaxLabelKeyLength || !labelKeyPattern.MatchString(k) {
			issues = append(issues, FieldIssue{Field: field, Code: FieldInvalidFormat, Message: "A label key is not valid."})
			continue
		}
		fk := field + "/" + pointerEscaper.Replace(k)
		if utf8.RuneCountInString(v) > MaxLabelValueLen {
			issues = append(issues, FieldIssue{Field: fk, Code: FieldTooLong, Message: "The label value is too long."})
			continue
		}
		issues = append(issues, checkNoNUL(fk, v)...)
	}
	return issues
}

// CheckResource checks the resource that an alert is about.
func CheckResource(field string, r Resource) []FieldIssue {
	var issues []FieldIssue
	if !ValidAppKey(r.App) {
		issues = append(issues, FieldIssue{Field: field + "/app", Code: FieldInvalidFormat, Message: "The app key is not valid."})
	}
	if n := len(r.Type); n < 1 || n > MaxResourceType || !resourceTypePat.MatchString(r.Type) {
		issues = append(issues, FieldIssue{Field: field + "/type", Code: FieldInvalidFormat, Message: "The resource type is not valid."})
	}
	if n := len(r.ID); n < 1 || n > MaxResourceIDLen || !resourceIDPattern.MatchString(r.ID) {
		issues = append(issues, FieldIssue{Field: field + "/id", Code: FieldInvalidFormat, Message: "The resource ID is not valid."})
	}
	return issues
}

// Intake actions.
const (
	ActionTrigger = "trigger"
	ActionResolve = "resolve"
)

// Intake is the content of an intake request of a service.
type Intake struct {
	Action   string
	DedupKey string
	Severity Severity
	Summary  string
	Details  *string
	Labels   map[string]string
	Resource *Resource
	// Links are the links of an alert from a source that gives links.
	Links []Link
}

// Validate checks the intake request against the limits of the contract. A
// resolve needs the action and the dedup key only. It returns nil if the request
// is valid.
func (in Intake) Validate() *Violation {
	var issues []FieldIssue
	switch in.Action {
	case ActionTrigger, ActionResolve:
	default:
		issues = append(issues, FieldIssue{Field: "/action", Code: FieldInvalidFormat, Message: "The action is not valid."})
	}
	issues = append(issues, CheckDedupKey("/dedupKey", in.DedupKey)...)
	if in.Action == ActionTrigger {
		issues = append(issues, in.validateTrigger()...)
	}
	if len(issues) == 0 {
		return nil
	}
	return &Violation{Code: CodeValidationFailed, Fields: issues}
}

func (in Intake) validateTrigger() []FieldIssue {
	var issues []FieldIssue
	switch {
	case in.Severity == "":
		issues = append(issues, FieldIssue{Field: "/severity", Code: FieldRequired, Message: "The severity is required for a trigger."})
	case !in.Severity.Valid():
		issues = append(issues, FieldIssue{Field: "/severity", Code: FieldInvalidFormat, Message: "The severity is not valid."})
	}
	if s := checkLength("/summary", in.Summary, 1, MaxSummaryLength); s != nil {
		issues = append(issues, s...)
	} else {
		issues = append(issues, CheckText("/summary", in.Summary)...)
	}
	if in.Details != nil {
		if s := checkLength("/details", *in.Details, 0, MaxDetailsLength); s != nil {
			issues = append(issues, s...)
		} else {
			issues = append(issues, checkNoNUL("/details", *in.Details)...)
		}
	}
	issues = append(issues, CheckLabels("/labels", in.Labels)...)
	if in.Resource != nil {
		issues = append(issues, CheckResource("/resource", *in.Resource)...)
	}
	return issues
}
