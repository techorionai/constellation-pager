package events_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/executor"
	"github.com/techorionai/constellation-platform-go/streams"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/handlers/worker/events"
)

// The handler reads the CloudEvent, calls the command with the fields, and
// acknowledges an event that is not valid. An error of the command leaves the
// message pending.
func TestHandler(t *testing.T) {
	var got []commands.ConsumeEvent
	var fail error
	cmd := executor.FuncWithReturn[commands.ConsumeEvent, string](func(_ context.Context, c commands.ConsumeEvent) (string, error) {
		got = append(got, c)
		return "ok", fail
	})
	h := events.Handler(cmd, nil)
	ctx := context.Background()

	good := `{"id":"e1","source":"/events","type":"events.webhook_endpoint.disabled","time":"2026-12-01T10:00:00Z",` +
		`"data":{"endpointId":"ep-1","reason":"failing"}}`
	if err := h(ctx, streams.Message{ID: "1-0", Event: []byte(good)}); err != nil {
		t.Fatal(err)
	}
	want := commands.ConsumeEvent{
		Source: "/events", ID: "e1", Type: "events.webhook_endpoint.disabled",
		Time: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), EndpointID: "ep-1", Reason: "failing",
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("command = %+v, want %+v", got, want)
	}

	for name, raw := range map[string]string{
		"not JSON":     "{",
		"no ID":        `{"source":"/events","type":"events.webhook_endpoint.enabled"}`,
		"no type":      `{"id":"e2","source":"/events"}`,
		"bad data":     `{"id":"e3","source":"/events","type":"events.webhook_endpoint.enabled","data":{"endpointId":5}}`,
		"empty object": `{}`,
	} {
		before := len(got)
		if err := h(ctx, streams.Message{ID: "2-0", Event: []byte(raw)}); err != nil {
			t.Errorf("%s: error %v, want nil (acknowledge)", name, err)
		}
		if len(got) != before {
			t.Errorf("%s: the command ran", name)
		}
	}

	// The data of an event of another type is not read.
	other := `{"id":"e4","source":"/events","type":"events.event_type.registered","data":{"endpointId":5}}`
	if err := h(ctx, streams.Message{Event: []byte(other)}); err != nil || got[len(got)-1].Type != "events.event_type.registered" {
		t.Errorf("event of another type: %v, %+v", err, got[len(got)-1])
	}

	fail = errors.New("the database is down")
	if err := h(ctx, streams.Message{Event: []byte(good)}); err == nil {
		t.Error("an error of the command gives no error of the handler")
	}
}
