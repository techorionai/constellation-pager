package queries

import (
	"strings"
	"testing"
	"time"
)

// U11: a page token has a round trip. A token that is too long, was changed,
// belongs to another operation, or has other filters gives an error.
func TestU11_PageToken(t *testing.T) {
	const id = "0192f3a0-0000-7000-8000-000000000001"
	f := filters{Status: "triggered", App: "billing"}
	pos := position{At: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC), ID: id}
	token := encodePageToken(OpAlertsList, f, pos)

	got, err := decodePageToken(OpAlertsList, f, token)
	if err != nil || !got.At.Equal(pos.At) || got.ID != id {
		t.Fatalf("round trip: %+v, %v", got, err)
	}

	changed := []byte(token)
	if changed[10] == 'A' {
		changed[10] = 'B'
	} else {
		changed[10] = 'A'
	}
	for name, tc := range map[string]struct {
		op    string
		f     filters
		token string
	}{
		"too long":      {OpAlertsList, f, strings.Repeat("a", MaxPageTokenLength+1)},
		"changed byte":  {OpAlertsList, f, string(changed)},
		"other op":      {OpActivitiesList, f, token},
		"other filters": {OpAlertsList, filters{Status: "resolved", App: "billing"}, token},
		"no filters":    {OpAlertsList, filters{}, token},
		"not base64":    {OpAlertsList, f, "!!!"},
	} {
		if _, err := decodePageToken(tc.op, tc.f, tc.token); err == nil {
			t.Errorf("%s: the token is accepted", name)
		}
	}
	if len(token) > MaxPageTokenLength {
		t.Fatalf("a token has %d characters, more than the limit %d", len(token), MaxPageTokenLength)
	}
}
