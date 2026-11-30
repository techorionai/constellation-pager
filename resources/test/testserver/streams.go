package testserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	valkeygo "github.com/valkey-io/valkey-go"
)

// Keys of the streams of the pager service, and the key of the stream of the
// events service that the pager reads.
const (
	EventStream = "events.stream:pager"
	AuditStream = "audit.stream:pager"
	// InboundStream is the stream of the events service. The pager consumes it.
	InboundStream = "events.stream:events"
)

// CloudEvent is a CloudEvent of a stream. The fields of the audit stream are
// the same, and the data has the shape of AuditData.
type CloudEvent struct {
	SpecVersion     string          `json:"specversion"`
	ID              string          `json:"id"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Subject         string          `json:"subject"`
	Time            string          `json:"time"`
	DataContentType string          `json:"datacontenttype"`
	Actor           string          `json:"actor"`
	ActorType       string          `json:"actortype"`
	Act             string          `json:"act"`
	ActType         string          `json:"acttype"`
	TraceParent     string          `json:"traceparent"`
	Data            json.RawMessage `json:"data"`
}

// AuditData is the data of an audit CloudEvent.
type AuditData struct {
	Action  string `json:"action"`
	Result  string `json:"result"`
	Summary string `json:"summary"`
	Target  *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"target"`
	Details   map[string]any `json:"details"`
	RequestID string         `json:"requestId"`
}

// AuditEntry is an audit CloudEvent with its data.
type AuditEntry struct {
	CloudEvent
	Entry AuditData
}

// StreamReader reads the entries that come after its start on one stream. The
// streams are shared by all tests of the package, so each test reads only the
// entries after the last ID at its start.
type StreamReader struct {
	t      testing.TB
	client valkeygo.Client
	key    string
	after  string
}

// NewStreamReader makes a reader of the stream key with the Valkey admin
// user. It starts after the last entry that exists now.
func (e *Env) NewStreamReader(t testing.TB, key string) *StreamReader {
	t.Helper()
	c := e.ValkeyAdmin(t)
	r := &StreamReader{t: t, client: c, key: key, after: "0-0"}
	res, err := c.Do(context.Background(), c.B().Xrevrange().Key(key).End("+").Start("-").Count(1).Build()).AsXRange()
	if err == nil && len(res) == 1 {
		r.after = res[0].ID
	}
	return r
}

// Events returns the CloudEvents after the start of the reader.
func (r *StreamReader) Events() []CloudEvent {
	r.t.Helper()
	entries, err := r.client.Do(context.Background(),
		r.client.B().Xrange().Key(r.key).Start("("+r.after).End("+").Build()).AsXRange()
	if err != nil && !valkeygo.IsValkeyNil(err) {
		r.t.Fatalf("testserver: read the stream %s: %v", r.key, err)
	}
	out := make([]CloudEvent, 0, len(entries))
	for _, e := range entries {
		var ev CloudEvent
		if err := json.Unmarshal([]byte(e.FieldValues["event"]), &ev); err != nil {
			r.t.Fatalf("testserver: the entry of %s is not JSON: %v", r.key, err)
		}
		out = append(out, ev)
	}
	return out
}

// WaitEvents waits until the stream has at least n CloudEvents after the start,
// and returns them. It fails the test after 30 seconds.
func (r *StreamReader) WaitEvents(n int) []CloudEvent {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		evs := r.Events()
		if len(evs) >= n {
			return evs
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("testserver: the stream %s has %d entries after 30 seconds, want %d", r.key, len(evs), n)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Audit decodes the data of audit CloudEvents.
func Audit(t testing.TB, evs []CloudEvent) []AuditEntry {
	t.Helper()
	out := make([]AuditEntry, 0, len(evs))
	for _, ev := range evs {
		var d AuditData
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatalf("testserver: the audit data is not JSON: %v", err)
		}
		out = append(out, AuditEntry{CloudEvent: ev, Entry: d})
	}
	return out
}

// Settle waits for the given time and returns the CloudEvents of the stream
// after the start. A test uses it to show that no entry came.
func (r *StreamReader) Settle(d time.Duration) []CloudEvent {
	r.t.Helper()
	time.Sleep(d)
	return r.Events()
}

// PublishEvent writes a CloudEvent of the events service to the stream that the
// pager consumes, in the form that the events service writes. It writes with the
// Valkey admin user. It returns the CloudEvent ID. A zero at uses the current
// time.
func (e *Env) PublishEvent(t testing.TB, eventType, id string, at time.Time, data map[string]any) string {
	t.Helper()
	if at.IsZero() {
		at = time.Now()
	}
	raw, err := json.Marshal(map[string]any{
		"specversion": "1.0", "id": id, "source": "/events", "type": eventType, "subject": "webhook-endpoints/" + id,
		"time": at.UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json",
		"actor": "events", "actortype": "service", "data": data,
	})
	if err != nil {
		t.Fatal(err)
	}
	c := e.ValkeyAdmin(t)
	err = c.Do(context.Background(), c.B().Xadd().Key(InboundStream).Id("*").FieldValue().FieldValue("event", string(raw)).Build()).Error()
	if err != nil {
		t.Fatalf("testserver: write the event: %v", err)
	}
	return id
}
