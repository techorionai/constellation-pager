package queries

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// Operations that a page token can belong to. They are the operation IDs of the
// contract. A token of one operation does not work for another operation.
const (
	OpAlertsList     = "Alerts_list"
	OpActivitiesList = "AlertActivities_list"
	OpSourcesList    = "AlertSources_list"
	// The operations of the channels and of the notifications.
	OpChannelsList             = "NotificationChannels_list"
	OpChannelNotificationsList = "NotificationChannels_listNotifications"
	OpAlertNotificationsList   = "Notifications_list"
)

// checkBytes is the length of the check value at the end of a token.
const checkBytes = 6

// MaxPageTokenLength is the largest length of a page token. The service refuses
// a longer token before the decode.
const MaxPageTokenLength = 512

var errPageToken = errors.New("the page token is not valid")

// position is the position after the last item of a page.
type position struct {
	At time.Time
	ID string
}

// filters are the filters of a list that a token has. A filter that the request
// does not use is empty. Status and Severity are the sorted values joined with a
// comma.
type filters struct {
	Alert      string
	Status     string
	Severity   string
	OriginKind string
	SourceID   string
	App        string
	From       string
	To         string
}

// pageTokenBody is the content of a page token: the operation, the filters of
// the operation, and the position after the last item.
type pageTokenBody struct {
	Op         string `json:"op"`
	At         string `json:"c"`
	ID         string `json:"i"`
	Alert      string `json:"l,omitempty"`
	Status     string `json:"s,omitempty"`
	Severity   string `json:"v,omitempty"`
	OriginKind string `json:"k,omitempty"`
	SourceID   string `json:"d,omitempty"`
	App        string `json:"a,omitempty"`
	From       string `json:"f,omitempty"`
	To         string `json:"t,omitempty"`
}

func (b pageTokenBody) filters() filters {
	return filters{Alert: b.Alert, Status: b.Status, Severity: b.Severity, OriginKind: b.OriginKind,
		SourceID: b.SourceID, App: b.App, From: b.From, To: b.To}
}

// encodePageToken makes an opaque token. The token ends with a short check
// value, so that a changed token is easy to find. The value is no protection
// against a caller that makes a token of its own: such a token only moves the
// position in the list that the caller can read.
func encodePageToken(op string, f filters, p position) string {
	body, err := json.Marshal(pageTokenBody{
		Op: op, At: p.At.UTC().Format(time.RFC3339Nano), ID: p.ID, Alert: f.Alert, Status: f.Status, Severity: f.Severity,
		OriginKind: f.OriginKind, SourceID: f.SourceID, App: f.App, From: f.From, To: f.To,
	})
	if err != nil {
		// The body has strings only.
		panic(err)
	}
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(append(body, sum[:checkBytes]...))
}

// decodePageToken reads a token. It returns an error for a token that is longer
// than MaxPageTokenLength, that is not valid, that has another operation, that
// has other filters than f, or that was changed.
func decodePageToken(op string, f filters, token string) (position, error) {
	if len(token) > MaxPageTokenLength {
		return position{}, errPageToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) <= checkBytes {
		return position{}, errPageToken
	}
	body, check := raw[:len(raw)-checkBytes], raw[len(raw)-checkBytes:]
	sum := sha256.Sum256(body)
	if subtle.ConstantTimeCompare(sum[:checkBytes], check) != 1 {
		return position{}, errPageToken
	}
	var b pageTokenBody
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil || b.Op != op || b.filters() != f {
		return position{}, errPageToken
	}
	at, err := time.Parse(time.RFC3339Nano, b.At)
	if err != nil || !validUUID(b.ID) {
		return position{}, errPageToken
	}
	return position{At: at, ID: b.ID}, nil
}

// validUUID tells whether s is a UUID in lower case text form.
func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
