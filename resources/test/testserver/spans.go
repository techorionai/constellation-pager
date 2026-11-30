package testserver

import (
	"fmt"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// SpanCapture keeps the finished spans of the test process in memory. A test
// uses it to check that no span attribute has an address or a token.
type SpanCapture struct {
	mu  sync.Mutex
	exp *tracetest.InMemoryExporter
}

// InstallSpanCapture sets the global tracer provider to a provider that exports
// to memory. Call it in TestMain, before the first server starts.
func InstallSpanCapture() *SpanCapture {
	exp := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	return &SpanCapture{exp: exp}
}

// Text returns the names, the attributes, the events, and the status of all
// finished spans as one text.
func (c *SpanCapture) Text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, s := range c.exp.GetSpans() {
		fmt.Fprintf(&b, "span %s status=%s %s\n", s.Name, s.Status.Code, s.Status.Description)
		for _, a := range s.Attributes {
			fmt.Fprintf(&b, "  %s=%s\n", a.Key, a.Value.String())
		}
		for _, e := range s.Events {
			fmt.Fprintf(&b, "  event %s\n", e.Name)
			for _, a := range e.Attributes {
				fmt.Fprintf(&b, "    %s=%s\n", a.Key, a.Value.String())
			}
		}
	}
	return b.String()
}

// Count returns the number of finished spans.
func (c *SpanCapture) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.exp.GetSpans())
}
