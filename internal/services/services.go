// Package services is the composition root. It makes all adapters and use
// cases and connects them.
package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	auditpg "github.com/techorionai/constellation-platform-go/audit/postgres"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
	"github.com/techorionai/constellation-platform-go/auth/jwt"
	"github.com/techorionai/constellation-platform-go/clientinfo"
	"github.com/techorionai/constellation-platform-go/clients/events"
	"github.com/techorionai/constellation-platform-go/clients/identity"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	clientvk "github.com/techorionai/constellation-platform-go/clients/valkey"
	"github.com/techorionai/constellation-platform-go/decorators"
	"github.com/techorionai/constellation-platform-go/eventtypes"
	"github.com/techorionai/constellation-platform-go/health"
	healthpg "github.com/techorionai/constellation-platform-go/health/postgres"
	healthvk "github.com/techorionai/constellation-platform-go/health/valkey"
	"github.com/techorionai/constellation-platform-go/manifest"
	"github.com/techorionai/constellation-platform-go/migrate"
	migratepg "github.com/techorionai/constellation-platform-go/migrate/postgres"
	"github.com/techorionai/constellation-platform-go/outbox"
	outboxpg "github.com/techorionai/constellation-platform-go/outbox/postgres"
	"github.com/techorionai/constellation-platform-go/requestid"
	"github.com/techorionai/constellation-platform-go/retention"
	retentionpg "github.com/techorionai/constellation-platform-go/retention/postgres"
	"github.com/techorionai/constellation-platform-go/streams"
	streamsvk "github.com/techorionai/constellation-platform-go/streams/valkey"
	txpg "github.com/techorionai/constellation-platform-go/transaction/postgres"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/api/openapi"
	"github.com/techorionai/constellation-pager/internal/adapters/postgres"
	vkadapter "github.com/techorionai/constellation-pager/internal/adapters/valkey"
	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/config"
	httpapi "github.com/techorionai/constellation-pager/internal/handlers/http"
	"github.com/techorionai/constellation-pager/migrations"
)

// appName is the app key of the service. It is the stream name, the audit app,
// and the name of the service in the telemetry.
const appName = "pager"

type options struct {
	log        *slog.Logger
	clock      func() time.Time
	testRoutes map[string]http.Handler
}

// Option changes the composition. The options are for tests. Production code
// uses the config.
type Option func(*options)

// WithLogger sets the logger of the service.
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.log = l } }

// WithClock sets the clock of the commands.
func WithClock(now func() time.Time) Option { return func(o *options) { o.clock = now } }

// WithTestRoute adds a route for tests. The route runs inside the cache headers
// and the panic recovery of the public server. Production code does not use it.
func WithTestRoute(pattern string, h http.Handler) Option {
	return func(o *options) {
		if o.testRoutes == nil {
			o.testRoutes = map[string]http.Handler{}
		}
		o.testRoutes[pattern] = h
	}
}

func newOptions(opts []Option) options {
	o := options{log: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// App is a running service.
type App struct {
	cfg    config.Config
	log    *slog.Logger
	db     *clientpg.Client
	kv     *clientvk.Client
	pgChk  *healthpg.Checker
	state  *health.State
	adminL net.Listener
	admin  *http.Server
	pubL   net.Listener
	pub    *http.Server
	verify *jwt.Verifier

	// gaugeReg is the registration of the open alert gauge.
	gaugeReg metric.Registration

	// stopPublishers stops the publishers of the manifest and of the event
	// types.
	stopPublishers context.CancelFunc
	publisherWG    sync.WaitGroup

	// stopBackground stops the two relays, the retention runner, and the
	// revocation listener.
	stopBackground context.CancelFunc
	backgroundWG   sync.WaitGroup
	backgroundCtx  context.Context

	serveWG   sync.WaitGroup
	closeOnce sync.Once
}

// PublicAddr returns the address of the public listener.
func (a *App) PublicAddr() string { return a.pubL.Addr().String() }

// AdminAddr returns the address of the admin listener.
func (a *App) AdminAddr() string { return a.adminL.Addr().String() }

type funcChecker struct {
	name string
	fn   func() error
}

func (c funcChecker) Name() string                { return c.name }
func (c funcChecker) Check(context.Context) error { return c.fn() }

// errorLevel logs an error that the caller caused at the info level.
func errorLevel(err error) slog.Level {
	if _, ok := apperrors.AsValidationError(err); ok {
		return slog.LevelInfo
	}
	if pe, ok := apperrors.AsProblem(err); ok && pe.Status < http.StatusInternalServerError {
		return slog.LevelInfo
	}
	return slog.LevelError
}

// ValidateConfig checks the config before any connection.
func ValidateConfig(cfg config.Config) error { return cfg.Validate() }

// Start runs the startup order of the service and returns when the public
// server runs. On an error it releases everything that it made. The readiness
// stays 503 until the manifest and the event types are published.
func Start(ctx context.Context, cfg config.Config, opts ...Option) (_ *App, err error) {
	o := newOptions(opts)
	log := o.log
	a := &App{cfg: cfg, log: log}
	defer func() {
		if err != nil {
			a.release(context.WithoutCancel(ctx))
		}
	}()

	// 1. The checks of the config and of the embedded files stop the start before
	// any connection.
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	scopes, err := httpapi.NewScopeTable(openapi.Spec)
	if err != nil {
		return nil, err
	}
	if err := httpapi.CheckAuditRoutes(scopes); err != nil {
		return nil, err
	}
	perms, err := manifest.Load(openapi.Files, openapi.PagerManifestPath)
	if err != nil {
		return nil, fmt.Errorf("own manifest: %w", err)
	}
	reg, err := eventtypes.Load(openapi.Files, openapi.PagerEventTypesPath)
	if err != nil {
		return nil, fmt.Errorf("own event types: %w", err)
	}
	if reg.App != appName {
		return nil, fmt.Errorf("own event types: the app is %q, want %q", reg.App, appName)
	}
	tokens, err := clientcred.New(cfg.Client)
	if err != nil {
		return nil, fmt.Errorf("client credentials: %w", err)
	}
	idc, err := identity.New(cfg.Identity, tokens, []string{"identity:manifest:publish"})
	if err != nil {
		return nil, fmt.Errorf("identity client: %w", err)
	}
	manifestPublisher := manifest.NewPublisher(identity.NewManifestRegistry(idc), perms, manifest.WithLogger(log))
	evc, err := events.New(cfg.Events, tokens, []string{"events:event_type:register"})
	if err != nil {
		return nil, fmt.Errorf("events client: %w", err)
	}
	typesPublisher := eventtypes.NewPublisher(events.NewEventTypeRegistry(evc), reg, eventtypes.WithLogger(log))
	// The verifiers do not call the network at make time. They are made before
	// the connections, so that a wrong config stops the start early.
	if a.verify, err = jwt.New(cfg.Auth.JWT()); err != nil {
		return nil, fmt.Errorf("make the JWT verifier: %w", err)
	}
	apiVerifier, err := introspect.New(cfg.Auth.IntrospectConfig(), tokens)
	if err != nil {
		return nil, fmt.Errorf("make the API token verifier: %w", err)
	}
	proxies, err := cfg.HTTP.TrustedProxyPrefixes()
	if err != nil {
		return nil, fmt.Errorf("%sHTTP__TRUSTED_PROXIES: %w", config.Prefix, err)
	}

	// 2. Connect to PostgreSQL and Valkey. Start the admin server. /livez is
	// 200. /readyz is 503.
	if a.db, err = clientpg.New(ctx, cfg.Database); err != nil {
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	if a.kv, err = clientvk.New(ctx, cfg.Valkey); err != nil {
		return nil, fmt.Errorf("connect to Valkey: %w", err)
	}
	if a.pgChk, err = healthpg.NewChecker(ctx, a.db.Pool); err != nil {
		return nil, fmt.Errorf("make PostgreSQL checker: %w", err)
	}
	var migrated atomic.Bool
	a.state = health.NewState(
		a.pgChk,
		healthvk.NewChecker(a.kv.Raw),
		funcChecker{"migrations", func() error {
			if !migrated.Load() {
				return errors.New("migrations are not done")
			}
			return nil
		}},
		manifestPublisher.Checker(),
		typesPublisher.Checker(),
	)
	if a.adminL, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Admin.Addr); err != nil {
		return nil, fmt.Errorf("listen on the admin address: %w", err)
	}
	a.admin = &http.Server{
		Handler:           health.NewHandler(a.state, cfg.Admin),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a.serve(a.admin, a.adminL, "admin")

	// 3. Run the migrations with the advisory lock: the outbox set, the audit
	// outbox set, and then the own set.
	if err := RunMigrations(ctx, a.db); err != nil {
		return nil, err
	}
	migrated.Store(true)

	// 4. Make the audit writer, the stores, and the limiter. Then start the two
	// relays, the retention runner, and the revocation listener. They read the
	// outbox tables and the alert tables, thus they start after the migrations.
	auditWriter, err := audit.New(auditpg.NewInserter(), audit.Config{App: appName, ClientID: cfg.Client.ID})
	if err != nil {
		return nil, fmt.Errorf("make the audit writer: %w", err)
	}
	tx := txpg.NewTransactor(a.db.Pool)
	eventsRelay, auditRelay, err := a.newRelays()
	if err != nil {
		return nil, err
	}
	eventWriter, err := outboxpg.NewWriter(a.db.Pool, outbox.Config{App: appName, Types: reg.Types()})
	if err != nil {
		return nil, fmt.Errorf("make the event writer: %w", err)
	}
	alertStore := postgres.NewAlerts(a.db.Pool)
	limiter, err := vkadapter.New(a.kv.Raw, a.kv.Keys.Key)
	if err != nil {
		return nil, err
	}
	if err := a.startBackground(ctx, eventsRelay, auditRelay, apiVerifier); err != nil {
		return nil, err
	}
	if a.gaugeReg, err = registerMetrics(alertStore, log); err != nil {
		return nil, err
	}

	// 5. Publish the manifest and the event types in the background. A producer
	// gets a token for the audience events only after the registration.
	pubCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stopPublishers = stop
	a.publisherWG.Add(2)
	go func() {
		defer a.publisherWG.Done()
		if err := manifestPublisher.Run(pubCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("the own manifest is not published", "error", err)
		}
	}()
	go func() {
		defer a.publisherWG.Done()
		if err := typesPublisher.Run(pubCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("the own event types are not registered", "error", err)
		}
	}()

	// 6. Make the commands and the queries, and start the public server.
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: tx, Writer: auditWriter, Limiter: commands.NewRefusedLimiter(cfg.Audit.RefusedLimitPerMinute, nil),
		NotifyAudit: auditRelay.Notify, Log: log, Now: o.clock,
	})
	if err != nil {
		return nil, err
	}
	deps := commands.AlertDeps{
		Base: commands.Base{
			Tx: tx, Audit: auditWriter, Refusals: refusals, NotifyAudit: auditRelay.Notify, Log: log, Now: o.clock,
			ClientID: cfg.Client.ID,
		},
		Store: alertStore, Events: eventWriter, NotifyEvents: eventsRelay.Notify,
	}
	intake, err := commands.NewIntake(deps, limiter, cfg.Intake.ServiceRateLimitPerMinute)
	if err != nil {
		return nil, err
	}
	acknowledge, err := commands.NewAcknowledge(deps)
	if err != nil {
		return nil, err
	}
	resolve, err := commands.NewResolve(deps)
	if err != nil {
		return nil, err
	}
	a.verify.Start(context.WithoutCancel(ctx))
	observe := []decorators.Option{decorators.WithLogger(log), decorators.WithErrorLevel(errorLevel)}
	verifier := auth.ByFormat(a.verify, apiVerifier)
	api := httpapi.New(httpapi.Deps{
		Intake:           decorators.ApplyTracing(decorators.ApplyLogging(intake, "Intake", observe...), "Intake"),
		AcknowledgeAlert: decorators.ApplyTracing(decorators.ApplyLogging(acknowledge, "AcknowledgeAlert", observe...), "AcknowledgeAlert"),
		ResolveAlert:     decorators.ApplyTracing(decorators.ApplyLogging(resolve, "ResolveAlert", observe...), "ResolveAlert"),
		GetAlert:         decorators.ApplyTracing(decorators.ApplyLogging(queries.NewGetAlert(alertStore), "GetAlert", observe...), "GetAlert"),
		ListAlerts:       decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListAlerts(alertStore), "ListAlerts", observe...), "ListAlerts"),
		ListActivities:   decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListActivities(alertStore), "ListActivities", observe...), "ListActivities"),

		Verifier:   verifier,
		Scopes:     scopes,
		Log:        log,
		TestRoutes: o.testRoutes,
		AuditDenied: func(ctx context.Context, p auth.Principal, action, targetType, targetID string) {
			refusals.Write(ctx, p, commands.Refused{
				Action: action, Result: audit.Denied, TargetType: targetType, TargetID: targetID,
				Code: commands.CodeForbidden, Summary: "Request denied",
			})
		},
		AuditInvalid: func(ctx context.Context, p auth.Principal, action, targetType, targetID, code string) {
			refusals.Write(ctx, p, commands.Refused{
				Action: action, Result: audit.Invalid, TargetType: targetType, TargetID: targetID,
				Code: code, Summary: "Request not valid",
			})
		},
	})
	handler := otelhttp.NewHandler(
		requestid.Middleware()(clientinfo.Middleware(clientinfo.Config{TrustedProxies: proxies})(api.Handler())), appName)
	if a.pubL, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HTTP.Addr); err != nil {
		return nil, fmt.Errorf("listen on the public address: %w", err)
	}
	a.pub = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a.serve(a.pub, a.pubL, "public")
	a.state.MarkStarted()
	return a, nil
}

func (a *App) serve(srv *http.Server, l net.Listener, name string) {
	a.serveWG.Add(1)
	go func() {
		defer a.serveWG.Done()
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("server stopped", "server", name, "error", err)
		}
	}()
}

// Shutdown stops the service in the order of the platform-go guide: drain the
// admin server, stop the public server, stop the publishers, the relays, and
// the retention runner, close the clients, and stop the admin server last.
func (a *App) Shutdown(ctx context.Context) error {
	var errs []error
	if a.state != nil {
		a.state.MarkDraining()
		t := time.NewTimer(a.cfg.Admin.DrainDelay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
		}
	}
	if a.pub != nil {
		errs = append(errs, a.pub.Shutdown(ctx))
	}
	a.release(ctx)
	return errors.Join(errs...)
}

// release stops everything that Start made. It is safe to call it more than
// one time.
func (a *App) release(ctx context.Context) {
	a.closeOnce.Do(func() {
		if a.pub != nil {
			_ = a.pub.Close()
		}
		if a.stopPublishers != nil {
			a.stopPublishers()
			a.publisherWG.Wait()
		}
		if a.stopBackground != nil {
			a.stopBackground()
			a.backgroundWG.Wait()
		}
		if a.gaugeReg != nil {
			_ = a.gaugeReg.Unregister()
		}
		if a.verify != nil {
			a.verify.Close()
		}
		if a.pgChk != nil {
			a.pgChk.Close()
		}
		if a.kv != nil {
			a.kv.Close()
		}
		if a.db != nil {
			a.db.Close()
		}
		if a.admin != nil {
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = a.admin.Shutdown(sctx)
			cancel()
		}
		if a.adminL != nil {
			_ = a.adminL.Close()
		}
		if a.pubL != nil {
			_ = a.pubL.Close()
		}
		a.serveWG.Wait()
	})
}

// RunMigrations runs the migrations of the service with the advisory lock. The
// order is the outbox set, the audit outbox set, and then the own set.
func RunMigrations(ctx context.Context, db *clientpg.Client) error {
	outboxMigrator, err := migratepg.NewMigrator(db.Pool, outboxpg.Migrations(),
		migratepg.MigratorOptions{MigrationsTable: outboxpg.MigrationsTable})
	if err != nil {
		return fmt.Errorf("make the outbox migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, outboxpg.MigrationsTable), outboxMigrator,
		migrate.Options{Name: outboxpg.MigrationsTable}); err != nil {
		return fmt.Errorf("run the outbox migrations: %w", err)
	}
	auditMigrator, err := migratepg.NewMigrator(db.Pool, auditpg.Migrations(),
		migratepg.MigratorOptions{MigrationsTable: auditpg.MigrationsTable})
	if err != nil {
		return fmt.Errorf("make the audit outbox migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, auditpg.MigrationsTable), auditMigrator,
		migrate.Options{Name: auditpg.MigrationsTable}); err != nil {
		return fmt.Errorf("run the audit outbox migrations: %w", err)
	}
	migrator, err := migratepg.NewMigrator(db.Pool, migrations.Files, migratepg.MigratorOptions{})
	if err != nil {
		return fmt.Errorf("make the migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, ""), migrator, migrate.Options{}); err != nil {
		return fmt.Errorf("run the migrations: %w", err)
	}
	return nil
}

// newRelays makes the event relay and the audit relay. A commit tells them about
// a new row with Notify.
func (a *App) newRelays() (eventsRelay, auditRelay *outbox.Relay, err error) {
	eventsRelay, err = outbox.NewRelay(outboxpg.NewStore(a.db.Pool), streamsvk.NewPublisher(a.kv.Raw, appName),
		outbox.RelayOptions{Name: "events", Logger: a.log})
	if err != nil {
		return nil, nil, fmt.Errorf("make the event relay: %w", err)
	}
	auditStore, err := outboxpg.NewStoreFor(a.db.Pool, auditpg.Table)
	if err != nil {
		return nil, nil, fmt.Errorf("make the audit outbox store: %w", err)
	}
	auditRelay, err = outbox.NewRelay(auditStore, streamsvk.NewPublisher(a.kv.Raw, appName, streamsvk.WithFamily(streams.Audit)),
		outbox.RelayOptions{Name: "audit", Logger: a.log})
	if err != nil {
		return nil, nil, fmt.Errorf("make the audit relay: %w", err)
	}
	return eventsRelay, auditRelay, nil
}

// startBackground starts the event relay, the audit relay, and the retention
// runner in goroutines, and the revocation listener of API tokens.
func (a *App) startBackground(ctx context.Context, eventsRelay, auditRelay *outbox.Relay, apiVerifier *introspect.Verifier) error {
	outboxPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{Table: outboxpg.Table, TimeColumn: "published_at"})
	if err != nil {
		return fmt.Errorf("make the outbox purger: %w", err)
	}
	auditPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{Table: auditpg.Table, TimeColumn: "published_at"})
	if err != nil {
		return fmt.Errorf("make the audit outbox purger: %w", err)
	}
	// A resolved alert has a time in resolved_at. An open alert has none, so the
	// purger never deletes it. The activities go with a cascade delete.
	alertPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{Table: "alerts", TimeColumn: "resolved_at", KeyColumn: "id"})
	if err != nil {
		return fmt.Errorf("make the alert purger: %w", err)
	}
	locker, err := retentionpg.NewLocker(a.db.Pool)
	if err != nil {
		return fmt.Errorf("make the retention locker: %w", err)
	}
	r := a.cfg.Retention
	jobs := []retention.Job{
		{Name: "outbox", Config: r.Outbox, DefaultPeriod: config.DefaultEventRetentionPeriod, Purger: outboxPurger},
		{
			Name: "event_stream", Config: r.EventStream, DefaultPeriod: config.DefaultEventRetentionPeriod,
			Purger: streamsvk.NewTrimPurger(a.kv.Raw, appName),
		},
		{Name: "audit_outbox", Config: r.AuditOutbox, DefaultPeriod: config.DefaultAuditRetentionPeriod, Purger: auditPurger},
		{
			Name: "audit_stream", Config: r.AuditStream, DefaultPeriod: config.DefaultAuditRetentionPeriod,
			Purger: streamsvk.NewTrimPurger(a.kv.Raw, appName, streamsvk.WithFamily(streams.Audit)),
		},
		{Name: "alerts", Config: r.Alerts, DefaultPeriod: config.DefaultAlertRetentionPeriod, Purger: alertPurger},
	}
	runner, err := retention.NewRunner(locker, jobs, retention.RunnerOptions{})
	if err != nil {
		return fmt.Errorf("make the retention runner: %w", err)
	}
	// The listener has its own logger options. It logs a warning and tries again
	// when it cannot read the stream. It never logs a token value or a token ID.
	listener, err := introspect.NewRevocationListener(apiVerifier, a.kv.Raw, a.cfg.Auth.Introspect.Revocation,
		introspect.WithRevocationLogger(a.log))
	if err != nil {
		return fmt.Errorf("make the revocation listener: %w", err)
	}
	bgCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stopBackground, a.backgroundCtx = stop, bgCtx
	a.backgroundWG.Add(4)
	go func() {
		defer a.backgroundWG.Done()
		_ = listener.Run(bgCtx)
	}()
	go func() {
		defer a.backgroundWG.Done()
		_ = eventsRelay.Run(bgCtx)
	}()
	go func() {
		defer a.backgroundWG.Done()
		_ = auditRelay.Run(bgCtx)
	}()
	go func() {
		defer a.backgroundWG.Done()
		_ = runner.Run(bgCtx)
	}()
	return nil
}
