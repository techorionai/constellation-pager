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
	"github.com/techorionai/constellation-platform-go/clients/email"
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
	"github.com/techorionai/constellation-platform-go/secrets"
	secretspg "github.com/techorionai/constellation-platform-go/secrets/postgres"
	"github.com/techorionai/constellation-platform-go/streams"
	streamsvk "github.com/techorionai/constellation-platform-go/streams/valkey"
	txpg "github.com/techorionai/constellation-platform-go/transaction/postgres"
	"github.com/techorionai/constellation-platform-go/webhook"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/api/openapi"
	"github.com/techorionai/constellation-pager/internal/adapters/emailout"
	"github.com/techorionai/constellation-pager/internal/adapters/postgres"
	secretsadapter "github.com/techorionai/constellation-pager/internal/adapters/secrets"
	urlcheckadapter "github.com/techorionai/constellation-pager/internal/adapters/urlcheck"
	vkadapter "github.com/techorionai/constellation-pager/internal/adapters/valkey"
	"github.com/techorionai/constellation-pager/internal/adapters/webhookout"
	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/internal/domain"
	httpapi "github.com/techorionai/constellation-pager/internal/handlers/http"
	eventsworker "github.com/techorionai/constellation-pager/internal/handlers/worker/events"
	"github.com/techorionai/constellation-pager/internal/handlers/worker/notify"
	"github.com/techorionai/constellation-pager/migrations"
)

// appName is the app key of the service. It is the stream name, the audit app,
// and the name of the service in the telemetry.
const appName = "pager"

type options struct {
	log        *slog.Logger
	clock      func() time.Time
	testRoutes map[string]http.Handler
	consumer   func(*streams.ConsumerOptions)
	group      string
	startID    string
	noWorker   bool
	backoff    webhook.Backoff
}

// Option changes the composition. The options are for tests. Production code
// uses the config.
type Option func(*options)

// WithLogger sets the logger of the service.
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.log = l } }

// WithClock sets the clock of the commands.
func WithClock(now func() time.Time) Option { return func(o *options) { o.clock = now } }

// WithConsumerOptions changes the options of the event consumer. The option is
// for tests, for example a short claim time. Production code uses the defaults.
func WithConsumerOptions(f func(*streams.ConsumerOptions)) Option {
	return func(o *options) { o.consumer = f }
}

// WithEventConsumerGroup sets the consumer group and the start ID of the event
// consumer. The option is for tests. The group must be pager or pager.<name>. The
// start ID is "0" or "$". Production code uses the group pager and the start ID
// "0".
func WithEventConsumerGroup(group, startID string) Option {
	return func(o *options) { o.group, o.startID = group, startID }
}

// WithoutNotifyWorker starts the service with no notification worker. The option
// is for tests with more than one instance. Production code does not use it.
func WithoutNotifyWorker() Option { return func(o *options) { o.noWorker = true } }

// WithNotifyBackoff sets the retry schedule of the notification worker. The option
// is for tests. Production code uses the defaults.
func WithNotifyBackoff(initial, maxWait time.Duration) Option {
	return func(o *options) { o.backoff = webhook.Backoff{Initial: initial, Max: maxWait} }
}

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

	// webhookSender is the sender of the webhook output. The service closes its idle
	// connections at the stop.
	webhookSender *webhookout.Sender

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
	// A refused intake token is a caller error. The intake handler writes the
	// security record of it.
	if _, ok := queries.AsIntakeTokenError(err); ok {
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
	ring, err := secrets.NewKeyRing(cfg.Secrets)
	if err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	policy, err := cfg.Webhooks.EgressPolicy()
	if err != nil {
		return nil, fmt.Errorf("%sWEBHOOKS__ALLOWED_CIDRS: %w", config.Prefix, err)
	}
	emailClient, err := email.New(cfg.Email.ClientConfig(), tokens, []string{"email:message:send"})
	if err != nil {
		return nil, fmt.Errorf("email client: %w", err)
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
	// The intake of Grafana and the consumer of events have no principal. Their
	// audit entries have the actor system (plan 002 D6, D10). The actor of the
	// events is still the service.
	systemAudit, err := audit.New(auditpg.NewInserter(), audit.Config{App: appName, ClientID: SystemActor})
	if err != nil {
		return nil, fmt.Errorf("make the system audit writer: %w", err)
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
	sourceStore := postgres.NewSources(a.db.Pool)
	channelStore := postgres.NewChannels(a.db.Pool)
	notificationStore := postgres.NewNotifications(a.db.Pool)
	secretStore := secretsadapter.New(secrets.NewService(ring, secretspg.NewRepository(a.db.Pool)))
	eventStore := postgres.NewEvents(a.db.Pool)
	limiter, err := vkadapter.New(a.kv.Raw, a.kv.Keys.Key)
	if err != nil {
		return nil, err
	}
	if err := a.startBackground(ctx, eventsRelay, auditRelay, apiVerifier); err != nil {
		return nil, err
	}
	if a.gaugeReg, err = registerMetrics(alertStore, notificationStore, log); err != nil {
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
		Channels: channelStore, Notifications: notificationStore,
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
	sourceDeps := commands.SourceDeps{Base: deps.Base, Store: sourceStore}
	createSource, err := commands.NewCreateSource(sourceDeps)
	if err != nil {
		return nil, err
	}
	updateSource, err := commands.NewUpdateSource(sourceDeps)
	if err != nil {
		return nil, err
	}
	deleteSource, err := commands.NewDeleteSource(sourceDeps)
	if err != nil {
		return nil, err
	}
	rotateSource, err := commands.NewRotateSourceToken(sourceDeps)
	if err != nil {
		return nil, err
	}
	notifyMetrics, err := commands.NewNotifyMetrics()
	if err != nil {
		return nil, err
	}
	notifyDeps := commands.NotifyDeps{
		Base: deps.Base, Alerts: alertStore, Channels: channelStore, Notifications: notificationStore, Secrets: secretStore,
		Events: eventWriter, NotifyEvents: eventsRelay.Notify, Metrics: notifyMetrics,
	}
	channelDeps := commands.ChannelDeps{NotifyDeps: notifyDeps, URLs: urlcheckadapter.New(policy, cfg.Webhooks.AllowInsecureHTTP)}
	createChannel, err := commands.NewCreateChannel(channelDeps)
	if err != nil {
		return nil, err
	}
	updateChannel, err := commands.NewUpdateChannel(channelDeps)
	if err != nil {
		return nil, err
	}
	deleteChannel, err := commands.NewDeleteChannel(channelDeps)
	if err != nil {
		return nil, err
	}
	testChannel, err := commands.NewTestChannel(channelDeps)
	if err != nil {
		return nil, err
	}
	rotateChannel, err := commands.NewRotateChannelSecret(channelDeps)
	if err != nil {
		return nil, err
	}
	systemDeps := deps
	systemDeps.Audit = systemAudit
	a.webhookSender = webhookout.New(webhookout.Config{
		Policy: policy, AllowHTTP: cfg.Webhooks.AllowInsecureHTTP, Timeout: cfg.Webhooks.Timeout, Now: o.clock,
	})
	systemNotify := notifyDeps
	systemNotify.Audit = systemAudit
	notifyWorker, err := commands.NewNotifyWorker(commands.NotifyWorkerDeps{
		NotifyDeps: systemNotify,
		Email:      emailout.New(emailClient, emailout.Config{From: cfg.Email.From, FromName: cfg.Email.FromName}),
		Webhook:    a.webhookSender,
		MaxAge:     cfg.Worker.MaxAge, Lease: cfg.NotifyLease(), Backoff: o.backoff,
	})
	if err != nil {
		return nil, err
	}
	grafanaIntake, err := commands.NewGrafanaIntake(systemDeps)
	if err != nil {
		return nil, err
	}
	eventCmd, err := commands.NewEvent(commands.EventDeps{AlertDeps: systemDeps, Events: eventStore})
	if err != nil {
		return nil, err
	}
	intakeLimits, err := commands.NewIntakeLimits(limiter, cfg.Intake.IPRateLimitPerMinute, cfg.Intake.SourceRateLimitPerMinute, o.clock, log)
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

		CreateSource:      decorators.ApplyTracing(decorators.ApplyLogging(createSource, "CreateSource", observe...), "CreateSource"),
		UpdateSource:      decorators.ApplyTracing(decorators.ApplyLogging(updateSource, "UpdateSource", observe...), "UpdateSource"),
		DeleteSource:      decorators.ApplyTracing(decorators.ApplyLogging(deleteSource, "DeleteSource", observe...), "DeleteSource"),
		RotateSourceToken: decorators.ApplyTracing(decorators.ApplyLogging(rotateSource, "RotateSourceToken", observe...), "RotateSourceToken"),
		GetSource:         decorators.ApplyTracing(decorators.ApplyLogging(queries.NewGetSource(sourceStore), "GetSource", observe...), "GetSource"),
		ListSources:       decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListSources(sourceStore), "ListSources", observe...), "ListSources"),

		CreateChannel:       decorators.ApplyTracing(decorators.ApplyLogging(createChannel, "CreateChannel", observe...), "CreateChannel"),
		UpdateChannel:       decorators.ApplyTracing(decorators.ApplyLogging(updateChannel, "UpdateChannel", observe...), "UpdateChannel"),
		DeleteChannel:       decorators.ApplyTracing(decorators.ApplyLogging(deleteChannel, "DeleteChannel", observe...), "DeleteChannel"),
		TestChannel:         decorators.ApplyTracing(decorators.ApplyLogging(testChannel, "TestChannel", observe...), "TestChannel"),
		RotateChannelSecret: decorators.ApplyTracing(decorators.ApplyLogging(rotateChannel, "RotateChannelSecret", observe...), "RotateChannelSecret"),
		GetChannel:          decorators.ApplyTracing(decorators.ApplyLogging(queries.NewGetChannel(channelStore), "GetChannel", observe...), "GetChannel"),
		ListChannels:        decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListChannels(channelStore), "ListChannels", observe...), "ListChannels"),
		ListNotifications: decorators.ApplyTracing(
			decorators.ApplyLogging(queries.NewListNotifications(notificationStore, channelStore, alertStore), "ListNotifications", observe...), "ListNotifications"),

		IntakeLimits: intakeLimits,
		VerifyIntakeToken: decorators.ApplyTracing(
			decorators.ApplyLogging(queries.NewVerifyIntakeToken(sourceStore, o.clock), "VerifyIntakeToken", observe...), "VerifyIntakeToken"),
		GrafanaIntake: decorators.ApplyTracing(decorators.ApplyLogging(grafanaIntake, "GrafanaIntake", observe...), "GrafanaIntake"),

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
	if err := a.startEventConsumer(eventCmd, observe, o); err != nil {
		return nil, err
	}
	if !o.noWorker {
		if err := a.startNotifyWorker(notifyWorker, cfg, log); err != nil {
			return nil, err
		}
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
		if a.webhookSender != nil {
			a.webhookSender.Close()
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
	secretsMigrator, err := migratepg.NewMigrator(db.Pool, secretspg.Migrations(),
		migratepg.MigratorOptions{MigrationsTable: secretspg.MigrationsTable})
	if err != nil {
		return fmt.Errorf("make the secrets migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, secretspg.MigrationsTable), secretsMigrator,
		migrate.Options{Name: secretspg.MigrationsTable}); err != nil {
		return fmt.Errorf("run the secrets migrations: %w", err)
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
	// The rows of the processed events and of the endpoint states have no
	// connection to an alert. One job deletes both tables.
	processedPurger, err := retentionpg.NewTablePurger(a.db.Pool,
		retentionpg.TableSpec{Table: "processed_events", TimeColumn: "processed_at", KeyColumn: "event_id"})
	if err != nil {
		return fmt.Errorf("make the processed events purger: %w", err)
	}
	testPurger := postgres.NewTestPurger(a.db.Pool)
	statePurger, err := retentionpg.NewTablePurger(a.db.Pool,
		retentionpg.TableSpec{Table: "webhook_endpoint_states", TimeColumn: "updated_at", KeyColumn: "endpoint_id"})
	if err != nil {
		return fmt.Errorf("make the endpoint state purger: %w", err)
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
		{
			Name: "processed_events", Config: r.ProcessedEvents, DefaultPeriod: config.DefaultProcessedEventsRetentionPeriod,
			Purger: purgerSet{processedPurger, statePurger},
		},
		// A notification with an alert goes with its alert. A test notification has
		// no alert, so it has a job of its own (plan 003 D14).
		{
			Name: "test_notifications", Config: r.TestNotifications, DefaultPeriod: config.DefaultTestNotificationsRetentionPeriod,
			Purger: testPurger,
		},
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

// SystemActor is the client ID of the audit writer for the changes that have no
// principal: the Grafana intake and the event consumer.
const SystemActor = "system"

// OperatorActor is the client ID of the audit writer of the CLI commands.
const OperatorActor = "operator"

// purgerSet runs more than one purger as one retention job. Each purger deletes
// up to the batch size.
type purgerSet []retention.Purger

// Purge runs each purger and adds the counts. An error of one purger does not
// stop the other purgers. The result has the joined errors.
func (p purgerSet) Purge(ctx context.Context, params retention.PurgeParams) (int, error) {
	total := 0
	var errs []error
	for _, one := range p {
		n, err := one.Purge(ctx, params)
		total += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return total, errors.Join(errs...)
}

// startEventConsumer starts the consumer of the stream of the events service. A
// consumer group of the pager reads the retained events from the start of the
// stream at the first start (plan 002 D8). The consumer never drops a message,
// so an event stays pending while PostgreSQL is not available.
func (a *App) startEventConsumer(cmd *commands.EventHandler, observe []decorators.Option, o options) error {
	name, startID := appName, "0"
	if o.group != "" {
		name, startID = o.group, o.startID
	}
	group, err := streamsvk.NewGroup(a.kv.Raw, streamsvk.GroupConfig{App: appName, Stream: "events", Group: name, StartID: startID})
	if err != nil {
		return fmt.Errorf("make the event consumer group: %w", err)
	}
	handler := eventsworker.Handler(decorators.ApplyTracing(decorators.ApplyLogging(cmd, "ConsumeEvent", observe...), "ConsumeEvent"), a.log)
	opts := streams.ConsumerOptions{NeverDrop: true, Logger: a.log}
	if o.consumer != nil {
		o.consumer(&opts)
	}
	consumer, err := streams.NewConsumer(group, handler, opts)
	if err != nil {
		return fmt.Errorf("make the event consumer: %w", err)
	}
	a.backgroundWG.Add(1)
	go func() {
		defer a.backgroundWG.Done()
		_ = consumer.Run(a.backgroundCtx)
	}()
	return nil
}

// ImportAlertSource creates an alert source, or changes its token, from a token
// that the operator gives. It connects to PostgreSQL only, runs the migrations,
// and writes one audit entry with the actor operator when it changes data. The
// relay of a running service sends the entry. The result is created, rotated, or
// unchanged.
func ImportAlertSource(ctx context.Context, cfg config.Config, name string, kind domain.SourceKind, token string) (string, error) {
	db, err := clientpg.New(ctx, cfg.Database)
	if err != nil {
		return "", fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	defer db.Close()
	if err := RunMigrations(ctx, db); err != nil {
		return "", err
	}
	writer, err := audit.New(auditpg.NewInserter(), audit.Config{App: appName, ClientID: OperatorActor})
	if err != nil {
		return "", fmt.Errorf("make the operator audit writer: %w", err)
	}
	h, err := commands.NewImport(commands.ImportDeps{
		Tx: txpg.NewTransactor(db.Pool), Audit: writer, Store: postgres.NewSources(db.Pool),
	})
	if err != nil {
		return "", err
	}
	return h.Execute(ctx, commands.ImportSource{Name: name, Kind: kind, Token: token})
}

// startNotifyWorker starts the worker that sends the notifications.
func (a *App) startNotifyWorker(cmd *commands.NotifyWorker, cfg config.Config, log *slog.Logger) error {
	w, err := notify.New(notify.Config{
		Sender: cmd, Workers: cfg.Worker.Concurrency, Poll: notifyPollInterval,
		StopWait: cfg.NotifyLease(), Log: log,
	})
	if err != nil {
		return fmt.Errorf("make the notification worker: %w", err)
	}
	a.backgroundWG.Add(1)
	go func() {
		defer a.backgroundWG.Done()
		w.Run(a.backgroundCtx)
	}()
	return nil
}

// notifyPollInterval is the time between two claims of due notifications.
const notifyPollInterval = 500 * time.Millisecond

// maxRewrapPasses bounds the passes of RewrapSecrets, so that a record that
// changes at each pass cannot keep the command in a loop.
const maxRewrapPasses = 1000

// RewrapSecrets wraps the data key of each secret with the current master key. It
// runs the rewrap again until no record has a conflict. The result is the sum of
// all passes. A record that no key can open counts in Failed.
func RewrapSecrets(ctx context.Context, cfg config.SecretsCLI, batchSize int) (secrets.RewrapResult, error) {
	ring, err := secrets.NewKeyRing(cfg.Secrets)
	if err != nil {
		return secrets.RewrapResult{}, fmt.Errorf("secrets: %w", err)
	}
	db, err := clientpg.New(ctx, cfg.Database)
	if err != nil {
		return secrets.RewrapResult{}, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	defer db.Close()
	if err := RunMigrations(ctx, db); err != nil {
		return secrets.RewrapResult{}, err
	}
	svc := secrets.NewService(ring, secretspg.NewRepository(db.Pool))
	var total secrets.RewrapResult
	for range maxRewrapPasses {
		res, err := svc.Rewrap(ctx, batchSize)
		total.Rewrapped += res.Rewrapped
		total.Failed = res.Failed
		total.Conflicts += res.Conflicts
		if err != nil {
			return total, err
		}
		if res.Conflicts == 0 {
			return total, nil
		}
	}
	return total, fmt.Errorf("records still change after %d passes", maxRewrapPasses)
}
