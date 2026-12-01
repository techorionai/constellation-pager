package testserver

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Received is one request that a Receiver got.
type Received struct {
	Path   string
	Header http.Header
	Body   []byte
	At     time.Time
}

// Receiver is a real HTTP server in the test process on the loopback address. It
// records each request and answers with the statuses that the test queued. It
// stands in for a Slack, Teams, Discord, or generic receiver. The test server has
// the address rules that let the pager send to it.
type Receiver struct {
	Server *httptest.Server

	mu       sync.Mutex
	requests []Received
	queue    []int
	fallback int
}

// NewReceiver starts a receiver that answers 200. The cleanup of t stops it.
func NewReceiver(t testing.TB) *Receiver {
	t.Helper()
	r := &Receiver{fallback: http.StatusOK}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.requests = append(r.requests, Received{Path: req.URL.Path, Header: req.Header.Clone(), Body: body, At: time.Now()})
		status := r.fallback
		if len(r.queue) > 0 {
			status, r.queue = r.queue[0], r.queue[1:]
		}
		r.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(r.Server.Close)
	return r
}

// URL returns the URL of the receiver with a path.
func (r *Receiver) URL(path string) string { return r.Server.URL + path }

// Port returns the TCP port of the receiver.
func (r *Receiver) Port() int {
	_, p, _ := net.SplitHostPort(r.Server.Listener.Addr().String())
	n, _ := strconv.Atoi(p)
	return n
}

// Answer queues the statuses of the next requests. After them, the receiver
// answers with the last status of the list.
func (r *Receiver) Answer(statuses ...int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queue = append(r.queue, statuses...)
	if len(statuses) > 0 {
		r.fallback = statuses[len(statuses)-1]
	}
}

// Requests returns the requests so far.
func (r *Receiver) Requests() []Received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Received(nil), r.requests...)
}

// Wait waits until the receiver has n requests, and returns all of them.
func (r *Receiver) Wait(t testing.TB, n int, limit time.Duration) []Received {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		if got := r.Requests(); len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("testserver: the receiver has %d requests after %s, want %d", len(r.Requests()), limit, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
