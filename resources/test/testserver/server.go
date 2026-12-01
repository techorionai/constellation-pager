package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
	"github.com/techorionai/constellation-platform-go/clients/events"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	clientvk "github.com/techorionai/constellation-platform-go/clients/valkey"
	platformconfig "github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/retention"
	"github.com/techorionai/constellation-platform-go/secrets"
	"github.com/techorionai/constellation-platform-go/streams"
	valkeygo "github.com/valkey-io/valkey-go"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/internal/services"
)

type settings struct {
	db                         *DB
	logger                     *slog.Logger
	client                     string
	configure                  []func(*config.Config)
	clock                      func() time.Time
	noACL                      bool
	valkeyUser, valkeyPassword string
	panicPath                  bool
	group, startID             string
	consumer                   func(*streams.ConsumerOptions)
	noWorker                   bool
	backoffInitial, backoffMax time.Duration
	noSenderRule               bool
}

// Option changes a test server.
type Option func(*settings)

// WithDB uses an existing database, for example for a second instance.
func WithDB(db DB) Option { return func(s *settings) { s.db = &db } }

// WithLogger sets the logger of the service, for example a LogCapture.
func WithLogger(l *slog.Logger) Option { return func(s *settings) { s.logger = l } }

// WithClock sets the clock of the commands.
func WithClock(now func() time.Time) Option { return func(s *settings) { s.clock = now } }

// WithDefaultValkeyUser makes the service connect with the default user of
// Valkey, which has all rights. Without this option, the service connects with
// an ACL user that has the key pattern ~pager:*, the producer selector, the
// read selector of the identity stream, and the audit producer selector of
// platform-go, as in production.
func WithDefaultValkeyUser() Option { return func(s *settings) { s.noACL = true } }

// WithEventGroup sets the consumer group and the start ID of the event consumer.
// Without this option, each server has a group of its own with the start ID "$",
// so that the events of other tests do not reach it. The group must be pager.<name>.
func WithEventGroup(group, startID string) Option {
	return func(s *settings) { s.group, s.startID = group, startID }
}

// WithConsumerOptions changes the options of the event consumer, for example a
// short claim time.
func WithConsumerOptions(f func(*streams.ConsumerOptions)) Option {
	return func(s *settings) { s.consumer = f }
}

// WithoutWorker starts the service with no notification worker. Another instance
// with the same database can run the worker.
func WithoutWorker() Option { return func(s *settings) { s.noWorker = true } }

// WithNotifyBackoff sets a short retry schedule for the notification worker.
func WithNotifyBackoff(initial, maxWait time.Duration) Option {
	return func(s *settings) { s.backoffInitial, s.backoffMax = initial, maxWait }
}

// WithoutSenderRule starts the service with no sender rule for PagerFrom in the
// email service. The tests that need no rule use a sender address of their own.
func WithoutSenderRule() Option { return func(s *settings) { s.noSenderRule = true } }

// PanicPath is the path of the test route that panics. WithPanicRoute adds it.
const PanicPath = "/test/panic"

// WithPanicRoute adds a route at PanicPath that panics. It lets a test check the
// response of the recovery of the server.
func WithPanicRoute() Option { return func(s *settings) { s.panicPath = true } }

// WithValkeyUser makes the service connect with the Valkey user. Make the user
// with Env.NewValkeyACLUserWithout.
func WithValkeyUser(user, password string) Option {
	return func(s *settings) { s.valkeyUser, s.valkeyPassword = user, password }
}

// WithConfigure changes the config before the service starts.
func WithConfigure(f func(*config.Config)) Option {
	return func(s *settings) { s.configure = append(s.configure, f) }
}

// Server is a running pager service.
type Server struct {
	App        *services.App
	Config     config.Config
	DB         DB
	ValkeyUser string
	PublicURL  string
	AdminURL   string

	stopOnce sync.Once
	poolOnce sync.Once
	pool     *pgxpool.Pool
}

// Start starts the pager service in the test process. It uses the client
// pager of the identity fixture and a new database. The cleanup of the test
// stops it.
func (e *Env) Start(t testing.TB, opts ...Option) *Server {
	t.Helper()
	srv, err := e.StartE(t, opts...)
	if err != nil {
		t.Fatalf("testserver: start the pager service: %v", err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

// StartE is Start with an error result. It is safe to call it from a goroutine
// of a test. The caller stops the server.
func (e *Env) StartE(t testing.TB, opts ...Option) (*Server, error) {
	s := settings{client: "pager"}
	for _, o := range opts {
		o(&s)
	}
	var db DB
	if s.db != nil {
		db = *s.db
	} else {
		db = e.NewDB(t)
	}
	cfg := config.Config{
		LogLevel: slog.LevelInfo,
		HTTP:     config.HTTP{Addr: "127.0.0.1:0"},
		Database: clientpg.Config{URL: db.URL, Database: db.Name, MaxConns: 14, ConnectTimeout: 5 * time.Second},
		Valkey:   clientvk.Config{Address: e.ValkeyAddress(t), Password: vkPassword, KeyPrefix: "pager", DialTimeout: 5 * time.Second},
		Auth: config.Auth{
			Issuer: e.IssuerURL, RefreshInterval: time.Minute, MinRefetchInterval: time.Second,
			Leeway: 30 * time.Second, HTTPTimeout: 5 * time.Second, AllowInsecureHTTP: true,
			Introspect: config.Introspect{
				CacheTTL: 30 * time.Second, InactiveTTL: 5 * time.Second, CacheSize: 10000, InactiveCacheSize: 1000,
				MaxConcurrent: 16, MaxCallsPerSecond: 20, HTTPTimeout: 5 * time.Second, AllowInsecureHTTP: true,
				Revocation: introspect.RevocationConfig{PollInterval: 200 * time.Millisecond},
			},
		},
		Client: e.ClientConfig(s.client),
		Events: events.Config{URL: e.EventsURL, Timeout: 10 * time.Second, AllowInsecureHTTP: true},
		Email: config.Email{
			URL: e.EmailURL, Timeout: 10 * time.Second, AllowInsecureHTTP: true, From: PagerFrom, FromName: "Constellation Pager",
		},
		Secrets: secrets.Config{MasterKey: platformconfig.Secret(testMasterKey), MasterKeyID: "test"},
		// The receivers of the tests run on the loopback address over http.
		Webhooks: config.Webhooks{AllowedCIDRs: "127.0.0.0/8", AllowInsecureHTTP: true, Timeout: 10 * time.Second},
		Worker:   config.Worker{Concurrency: 4, MaxAge: 2 * time.Hour},
	}
	cfg.Audit.RefusedLimitPerMinute = config.DefaultRefusedLimitPerMinute
	cfg.Intake.ServiceRateLimitPerMinute = config.DefaultServiceRateLimitPerMinute
	cfg.Intake.IPRateLimitPerMinute = config.DefaultGrafanaRateLimitPerMinute
	cfg.Intake.SourceRateLimitPerMinute = config.DefaultGrafanaRateLimitPerMinute
	job := retention.Config{Interval: time.Hour, BatchSize: retention.DefaultBatchSize}
	cfg.Retention = config.Retention{Outbox: job, EventStream: job, AuditOutbox: job, AuditStream: job, Alerts: job, ProcessedEvents: job, TestNotifications: job}
	valkeyUser := ""
	switch {
	case s.valkeyUser != "":
		valkeyUser = s.valkeyUser
		cfg.Valkey.Username, cfg.Valkey.Password = valkeyUser, platformconfig.Secret(s.valkeyPassword)
	case !s.noACL:
		var pw string
		valkeyUser, pw = e.NewValkeyACLUser(t)
		cfg.Valkey.Username, cfg.Valkey.Password = valkeyUser, platformconfig.Secret(pw)
	}
	cfg.Admin.Addr = "127.0.0.1:0"
	cfg.Admin.CheckTimeout = 2 * time.Second
	cfg.Admin.DrainDelay = time.Millisecond
	cfg.Identity.URL = e.IssuerURL
	cfg.Identity.Timeout = 10 * time.Second
	cfg.Identity.AllowInsecureHTTP = true
	for _, f := range s.configure {
		f(&cfg)
	}
	logger := s.logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	svcOpts := []services.Option{services.WithLogger(logger)}
	if s.clock != nil {
		svcOpts = append(svcOpts, services.WithClock(s.clock))
	}
	if s.panicPath {
		svcOpts = append(svcOpts, services.WithTestRoute("GET "+PanicPath, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("test panic with a summary of an alert")
		})))
	}
	group, startID := s.group, s.startID
	if group == "" {
		e.mu.Lock()
		e.dbSeq++
		group, startID = fmt.Sprintf("pager.t%d", e.dbSeq), "$"
		e.mu.Unlock()
	}
	if s.noWorker {
		svcOpts = append(svcOpts, services.WithoutNotifyWorker())
	}
	if s.backoffInitial > 0 {
		svcOpts = append(svcOpts, services.WithNotifyBackoff(s.backoffInitial, s.backoffMax))
	}
	if !s.noSenderRule && cfg.Email.From == PagerFrom {
		e.EnsureSenderRule(t, PagerFrom)
	}
	svcOpts = append(svcOpts, services.WithEventConsumerGroup(group, startID))
	if s.consumer != nil {
		svcOpts = append(svcOpts, services.WithConsumerOptions(s.consumer))
	}
	app, err := services.Start(context.Background(), cfg, svcOpts...)
	if err != nil {
		return nil, err
	}
	srv := &Server{
		App: app, Config: cfg, DB: db, ValkeyUser: valkeyUser,
		PublicURL: "http://" + app.PublicAddr(), AdminURL: "http://" + app.AdminAddr(),
	}
	if err := e.waitGroup(group); err != nil {
		srv.Stop()
		return nil, err
	}
	return srv, nil
}

// waitGroup waits until the consumer group exists on the events stream. A test
// that writes an event after the start needs the group first, because a group
// with the start ID "$" does not read the older entries.
func (e *Env) waitGroup(group string) error {
	c, err := valkeygo.NewClient(valkeygo.ClientOption{
		InitAddress: []string{strings.TrimPrefix(e.valkeyEndpoint(), "tcp://")}, Password: vkPassword, DisableCache: true,
	})
	if err != nil {
		return err
	}
	defer c.Close()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		groups, err := c.Do(context.Background(), c.B().XinfoGroups().Key(InboundStream).Build()).ToArray()
		if err == nil {
			for _, g := range groups {
				m, err := g.AsStrMap()
				if err == nil && m["name"] == group {
					return nil
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("testserver: the consumer group %s does not exist after 30 seconds", group)
}

// Stop stops the service. It is safe to call it more than one time.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.App.Shutdown(ctx)
	})
}

// Ready returns the status of /readyz.
func (s *Server) Ready() int {
	resp, err := http.Get(s.AdminURL + "/readyz") //nolint:gosec,noctx // The URL is the local admin port of a test.
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// WaitReady waits until /readyz is 200.
func (s *Server) WaitReady(t testing.TB) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if s.Ready() == http.StatusOK {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("testserver: /readyz is %d after 90 seconds", s.Ready())
}

// Response is the answer of a request.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into v.
func (r Response) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("testserver: body %q is not JSON: %v", r.Body, err)
	}
}

// Code returns the code of a Problem body.
func (r Response) Code(t testing.TB) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	r.JSON(t, &p)
	return p.Code
}

// Do sends a request to the public server with a bearer token. A token ""
// sends no header.
func (s *Server) Do(t testing.TB, method, path, token string, body []byte) Response {
	t.Helper()
	return DoURL(t, method, s.PublicURL+path, token, body)
}

// DoURL sends a request with a bearer token. A token "" sends no header.
func DoURL(t testing.TB, method, url, token string, body []byte) Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("testserver: %s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return Response{Status: resp.StatusCode, Header: resp.Header, Body: data}
}

// DoEvents reads a path of the events service with a catalog read token of the
// client reader-svc.
func (e *Env) DoEvents(t testing.TB, path string) Response {
	t.Helper()
	return DoURL(t, http.MethodGet, e.EventsURL+path, e.Token(t, "reader-svc", "events", "events:catalog:read"), nil)
}

// LogCapture is a slog handler that keeps the records as text.
type LogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// NewLogCapture makes a logger that writes JSON records to the capture.
func NewLogCapture() (*slog.Logger, *LogCapture) {
	c := &LogCapture{}
	return slog.New(slog.NewJSONHandler(&lockedWriter{c}, &slog.HandlerOptions{Level: slog.LevelDebug})), c
}

type lockedWriter struct{ c *LogCapture }

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	return w.c.buf.Write(p)
}

// Text returns all records.
func (c *LogCapture) Text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// Pool opens a connection pool to the database. It closes the pool at cleanup.
func (d DB) Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), string(d.URL))
	if err != nil {
		t.Fatalf("testserver: open the database %s: %v", d.Name, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Pool returns a connection pool of the test to the database of the service.
// All calls of one server share the pool. It closes at cleanup.
func (s *Server) Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	s.poolOnce.Do(func() {
		pool, err := pgxpool.New(context.Background(), string(s.DB.URL))
		if err != nil {
			t.Fatalf("testserver: open the database %s: %v", s.DB.Name, err)
		}
		t.Cleanup(pool.Close)
		s.pool = pool
	})
	return s.pool
}

// testMasterKey is the master key of the secrets store in the tests: 32 bytes in
// base64.
const testMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
