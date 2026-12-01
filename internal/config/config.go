// Package config holds the configuration of the pager service. The values come
// from environment variables with the prefix PAGER_.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
	"github.com/techorionai/constellation-platform-go/auth/jwt"
	"github.com/techorionai/constellation-platform-go/clientinfo"
	"github.com/techorionai/constellation-platform-go/clients/email"
	"github.com/techorionai/constellation-platform-go/clients/events"
	"github.com/techorionai/constellation-platform-go/clients/identity"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	clientvk "github.com/techorionai/constellation-platform-go/clients/valkey"
	platformconfig "github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/egress"
	"github.com/techorionai/constellation-platform-go/health"
	"github.com/techorionai/constellation-platform-go/retention"
	"github.com/techorionai/constellation-platform-go/secrets"
)

// Prefix is the prefix of all environment variables of the service.
const Prefix = "PAGER_"

// Audience is the audience of the access tokens and of the API tokens that the
// service accepts. The operator cannot change it.
const Audience = "pager"

// Limits of the pool, of the refused limit, of the intake limit, and of the
// introspection cache.
const (
	// MinMaxConns is the pool size without the notification workers. The
	// migrations take 2 connections, the two relays take 1 each, each retention
	// tick takes 2, and the event consumer takes 1. The pool must also have one
	// connection for each notification worker (plan 003).
	MinMaxConns = 10
	// MaxRefusedLimitPerMinute is the largest refused limit.
	MaxRefusedLimitPerMinute = 10000
	// DefaultRefusedLimitPerMinute is the default refused limit.
	DefaultRefusedLimitPerMinute = 60
	// MaxServiceRateLimitPerMinute is the largest intake limit of one app.
	MaxServiceRateLimitPerMinute = 100000
	// DefaultServiceRateLimitPerMinute is the default intake limit of one app.
	DefaultServiceRateLimitPerMinute = 600
	// MaxGrafanaRateLimitPerMinute is the largest limit of the Grafana intake, for
	// one client IP address and for one alert source.
	MaxGrafanaRateLimitPerMinute = 100000
	// DefaultGrafanaRateLimitPerMinute is the default limit of the Grafana intake.
	DefaultGrafanaRateLimitPerMinute = 600
	// MinIntrospectCacheTTL and MaxIntrospectCacheTTL are the limits of the
	// cache time of an active API token (VISION section 6.3.1).
	MinIntrospectCacheTTL = time.Second
	MaxIntrospectCacheTTL = 60 * time.Second
)

// Default periods of the retention jobs.
const (
	// DefaultEventRetentionPeriod is the default period of the outbox and of
	// the event stream.
	DefaultEventRetentionPeriod = 72 * time.Hour
	// DefaultAuditRetentionPeriod is the default period of the audit outbox
	// and of the audit stream.
	DefaultAuditRetentionPeriod = 7 * 24 * time.Hour
	// DefaultAlertRetentionPeriod is the default period of a resolved alert.
	DefaultAlertRetentionPeriod = 1440 * time.Hour
	// DefaultProcessedEventsRetentionPeriod is the default period of the rows
	// that find a duplicate event. It is more than the 3 days of the event stream.
	DefaultProcessedEventsRetentionPeriod = 168 * time.Hour
	// DefaultTestNotificationsRetentionPeriod is the default period of a test
	// notification (plan 003 D14).
	DefaultTestNotificationsRetentionPeriod = 168 * time.Hour
)

// Limits of the outputs (plan 003).
const (
	MinWebhookTimeout = time.Second
	MaxWebhookTimeout = 60 * time.Second
	MinEmailTimeout   = time.Second
	MaxEmailTimeout   = 60 * time.Second
	MinWorkers        = 1
	MaxWorkers        = 64
	MinMaxAge         = time.Minute
	MaxMaxAge         = 24 * time.Hour
	// LeaseMargin is added to the longest time limit of a send to make the lease
	// of a notification.
	LeaseMargin = 30 * time.Second
)

// HTTP is the config of the public listener.
type HTTP struct {
	Addr string `env:"ADDR" envDefault:":8080"`
	// TrustedProxies is a comma list of CIDR prefixes of the own reverse
	// proxies. The default is empty, so the service ignores X-Forwarded-For.
	TrustedProxies string `env:"TRUSTED_PROXIES"`
}

// TrustedProxyPrefixes parses TrustedProxies.
func (h HTTP) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	cfg, err := clientinfo.ParseTrustedProxies(strings.TrimSpace(h.TrustedProxies))
	if err != nil {
		return nil, err
	}
	return cfg.TrustedProxies, nil
}

// Retention is the config of the retention jobs. A job with no period uses the
// default period of its kind.
type Retention struct {
	Outbox      retention.Config `envPrefix:"OUTBOX__"`
	EventStream retention.Config `envPrefix:"EVENT_STREAM__"`
	AuditOutbox retention.Config `envPrefix:"AUDIT_OUTBOX__"`
	AuditStream retention.Config `envPrefix:"AUDIT_STREAM__"`
	// Alerts is the job that deletes the resolved alerts and their activities.
	Alerts retention.Config `envPrefix:"ALERTS__"`
	// ProcessedEvents is the job that deletes the rows of processed events and the
	// rows of the endpoint states.
	ProcessedEvents retention.Config `envPrefix:"PROCESSED_EVENTS__"`
	// TestNotifications is the job that deletes the old test notifications.
	TestNotifications retention.Config `envPrefix:"TEST_NOTIFICATIONS__"`
}

// Email is the config of the email output. The URL and the sender address are
// always required (plan 003 D2).
type Email struct {
	// URL is the base URL of the email service.
	URL string `env:"URL"`
	// Timeout is the time limit of one request to the email service.
	Timeout time.Duration `env:"TIMEOUT" envDefault:"10s"`
	// AllowInsecureHTTP lets URL use http. Use it for local tests only.
	AllowInsecureHTTP bool `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
	// From is the sender address. A sender rule of the app pager must allow it.
	From string `env:"FROM"`
	// FromName is the display name of the sender.
	FromName string `env:"FROM_NAME" envDefault:"Constellation Pager"`
}

// ClientConfig returns the config of the email client.
func (e Email) ClientConfig() email.Config {
	return email.Config{URL: e.URL, Timeout: e.Timeout, AllowInsecureHTTP: e.AllowInsecureHTTP}
}

// Webhooks is the config of the webhook output.
type Webhooks struct {
	// AllowPrivateTargets lets a channel point to the private ranges.
	AllowPrivateTargets bool `env:"ALLOW_PRIVATE_TARGETS" envDefault:"false"`
	// AllowedCIDRs is a comma list of CIDR prefixes that the address rules accept,
	// if they are loopback, link-local, or private.
	AllowedCIDRs string `env:"ALLOWED_CIDRS"`
	// AllowInsecureHTTP lets a channel have an http URL.
	AllowInsecureHTTP bool `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
	// Timeout is the time limit of one send.
	Timeout time.Duration `env:"TIMEOUT" envDefault:"10s"`
}

// Prefixes parses AllowedCIDRs.
func (w Webhooks) Prefixes() ([]netip.Prefix, error) {
	raw := strings.TrimSpace(w.AllowedCIDRs)
	if raw == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		p, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("%q is not a CIDR prefix", item)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// EgressPolicy returns the address policy of the webhook output.
func (w Webhooks) EgressPolicy() (egress.Policy, error) {
	allowed, err := w.Prefixes()
	if err != nil {
		return egress.Policy{}, err
	}
	return egress.Policy{AllowPrivate: w.AllowPrivateTargets, Allowed: allowed}, nil
}

// Worker is the config of the notification worker.
type Worker struct {
	// Concurrency is the largest number of sends that run at the same time in one
	// instance.
	Concurrency int `env:"CONCURRENCY" envDefault:"4"`
	// MaxAge is the age after which a notification stops its retries.
	MaxAge time.Duration `env:"MAX_AGE" envDefault:"2h"`
}

// Audit is the config of the audit entries.
type Audit struct {
	// RefusedLimitPerMinute is the maximum number of entries of refused
	// requests for each principal in one minute.
	RefusedLimitPerMinute int `env:"REFUSED_LIMIT_PER_MINUTE" envDefault:"60"`
}

// Intake is the config of the intake.
type Intake struct {
	// ServiceRateLimitPerMinute is the maximum number of requests of Alerts_create
	// for each app in one minute.
	ServiceRateLimitPerMinute int `env:"SERVICE_RATE_LIMIT_PER_MINUTE" envDefault:"600"`
	// IPRateLimitPerMinute is the maximum number of requests of the Grafana intake
	// for each client IP address in one minute. It applies before the token check.
	IPRateLimitPerMinute int `env:"IP_RATE_LIMIT_PER_MINUTE" envDefault:"600"`
	// SourceRateLimitPerMinute is the maximum number of requests of the Grafana
	// intake for each alert source in one minute. It applies after the token check.
	SourceRateLimitPerMinute int `env:"SOURCE_RATE_LIMIT_PER_MINUTE" envDefault:"600"`
}

// Introspect is the config of the verifier of personal API tokens. It has the
// fields of auth/introspect.Config except Audience. The audience is the
// constant Audience. The issuer is optional: an empty value means the issuer
// of the JWT verifier.
type Introspect struct {
	Issuer            string        `env:"ISSUER"`
	IntrospectURL     string        `env:"URL"`
	CacheTTL          time.Duration `env:"CACHE_TTL" envDefault:"30s"`
	InactiveTTL       time.Duration `env:"INACTIVE_TTL" envDefault:"5s"`
	CacheSize         int           `env:"CACHE_SIZE" envDefault:"10000"`
	InactiveCacheSize int           `env:"INACTIVE_CACHE_SIZE" envDefault:"1000"`
	MaxConcurrent     int           `env:"MAX_CONCURRENT" envDefault:"16"`
	MaxCallsPerSecond int           `env:"MAX_CALLS_PER_SECOND" envDefault:"20"`
	HTTPTimeout       time.Duration `env:"HTTP_TIMEOUT" envDefault:"5s"`
	AllowInsecureHTTP bool          `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
	// Revocation is the config of the listener that removes the cached result of
	// a revoked API token. It reads the event stream of the identity service.
	Revocation introspect.RevocationConfig `envPrefix:"REVOCATION__"`
}

// Auth is the config of the token verifiers. It has the fields of
// auth/jwt.Config except Audience, and the config of the introspection. The
// audience is the constant Audience.
type Auth struct {
	Issuer             string        `env:"ISSUER,required"`
	JWKSURL            string        `env:"JWKS_URL"`
	RefreshInterval    time.Duration `env:"REFRESH_INTERVAL" envDefault:"10m"`
	MinRefetchInterval time.Duration `env:"MIN_REFETCH_INTERVAL" envDefault:"30s"`
	Leeway             time.Duration `env:"LEEWAY" envDefault:"30s"`
	HTTPTimeout        time.Duration `env:"HTTP_TIMEOUT" envDefault:"5s"`
	AllowInsecureHTTP  bool          `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
	Introspect         Introspect    `envPrefix:"INTROSPECT__"`
}

// JWT returns the config of the JWT verifier, with the audience of the service.
func (a Auth) JWT() jwt.Config {
	return jwt.Config{
		Issuer:             a.Issuer,
		Audience:           Audience,
		JWKSURL:            a.JWKSURL,
		RefreshInterval:    a.RefreshInterval,
		MinRefetchInterval: a.MinRefetchInterval,
		Leeway:             a.Leeway,
		HTTPTimeout:        a.HTTPTimeout,
		AllowInsecureHTTP:  a.AllowInsecureHTTP,
	}
}

// IntrospectConfig returns the config of the introspection verifier, with the
// audience of the service.
func (a Auth) IntrospectConfig() introspect.Config {
	i := a.Introspect
	issuer := i.Issuer
	if issuer == "" {
		issuer = a.Issuer
	}
	return introspect.Config{
		Issuer:            issuer,
		IntrospectURL:     i.IntrospectURL,
		Audience:          Audience,
		CacheTTL:          i.CacheTTL,
		InactiveTTL:       i.InactiveTTL,
		CacheSize:         i.CacheSize,
		InactiveCacheSize: i.InactiveCacheSize,
		MaxConcurrent:     i.MaxConcurrent,
		MaxCallsPerSecond: i.MaxCallsPerSecond,
		HTTPTimeout:       i.HTTPTimeout,
		AllowInsecureHTTP: i.AllowInsecureHTTP,
	}
}

// Config is the configuration of the service.
type Config struct {
	LogLevel  slog.Level        `env:"LOG_LEVEL" envDefault:"INFO"`
	HTTP      HTTP              `envPrefix:"HTTP__"`
	Admin     health.Config     `envPrefix:"ADMIN__"`
	Database  clientpg.Config   `envPrefix:"DATABASE__"`
	Valkey    clientvk.Config   `envPrefix:"VALKEY__"`
	Auth      Auth              `envPrefix:"AUTH__"`
	Client    clientcred.Config `envPrefix:"CLIENT__"`
	Identity  identity.Config   `envPrefix:"IDENTITY__"`
	Events    events.Config     `envPrefix:"EVENTS__"`
	Audit     Audit             `envPrefix:"AUDIT__"`
	Intake    Intake            `envPrefix:"INTAKE__"`
	Retention Retention         `envPrefix:"RETENTION__"`
	Email     Email             `envPrefix:"EMAIL__"`
	Secrets   secrets.Config    `envPrefix:"SECRETS__"`
	Webhooks  Webhooks          `envPrefix:"WEBHOOKS__"`
	Worker    Worker            `envPrefix:"WORKER__"`
}

// NotifyLease returns the lease of a notification claim: the longest time limit
// of a send plus 30 seconds.
func (c Config) NotifyLease() time.Duration {
	return max(c.Email.Timeout, c.Webhooks.Timeout) + LeaseMargin
}

// Load reads the environment and checks the values.
func Load() (Config, error) {
	var cfg Config
	if err := platformconfig.Load(Prefix, &cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks the values that the loader cannot check.
func (c Config) Validate() error {
	var errs []error
	if _, err := c.HTTP.TrustedProxyPrefixes(); err != nil {
		errs = append(errs, fmt.Errorf("%sHTTP__TRUSTED_PROXIES: %w", Prefix, err))
	}
	if need := int32(MinMaxConns + c.Worker.Concurrency); c.Database.MaxConns < need { //nolint:gosec // The concurrency is small.
		errs = append(errs, fmt.Errorf("%sDATABASE__MAX_CONNS: must be %d (10 plus the number of workers) or more", Prefix, need))
	}
	errs = append(errs, c.validateOutputs()...)
	if c.Audit.RefusedLimitPerMinute < 1 || c.Audit.RefusedLimitPerMinute > MaxRefusedLimitPerMinute {
		errs = append(errs, fmt.Errorf("%sAUDIT__REFUSED_LIMIT_PER_MINUTE: must be from 1 to %d", Prefix, MaxRefusedLimitPerMinute))
	}
	if n := c.Intake.ServiceRateLimitPerMinute; n < 1 || n > MaxServiceRateLimitPerMinute {
		errs = append(errs, fmt.Errorf("%sINTAKE__SERVICE_RATE_LIMIT_PER_MINUTE: must be from 1 to %d", Prefix, MaxServiceRateLimitPerMinute))
	}
	if n := c.Intake.IPRateLimitPerMinute; n < 1 || n > MaxGrafanaRateLimitPerMinute {
		errs = append(errs, fmt.Errorf("%sINTAKE__IP_RATE_LIMIT_PER_MINUTE: must be from 1 to %d", Prefix, MaxGrafanaRateLimitPerMinute))
	}
	if n := c.Intake.SourceRateLimitPerMinute; n < 1 || n > MaxGrafanaRateLimitPerMinute {
		errs = append(errs, fmt.Errorf("%sINTAKE__SOURCE_RATE_LIMIT_PER_MINUTE: must be from 1 to %d", Prefix, MaxGrafanaRateLimitPerMinute))
	}
	if ttl := c.Auth.Introspect.CacheTTL; ttl < MinIntrospectCacheTTL || ttl > MaxIntrospectCacheTTL {
		errs = append(errs, fmt.Errorf("%sAUTH__INTROSPECT__CACHE_TTL: must be from %s to %s", Prefix, MinIntrospectCacheTTL, MaxIntrospectCacheTTL))
	}
	if err := c.Auth.Introspect.Revocation.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("%sAUTH__INTROSPECT__REVOCATION__POLL_INTERVAL: %w", Prefix, err))
	}
	for _, j := range []struct {
		name string
		cfg  retention.Config
	}{
		{"OUTBOX", c.Retention.Outbox},
		{"EVENT_STREAM", c.Retention.EventStream},
		{"AUDIT_OUTBOX", c.Retention.AuditOutbox},
		{"AUDIT_STREAM", c.Retention.AuditStream},
		{"ALERTS", c.Retention.Alerts},
		{"PROCESSED_EVENTS", c.Retention.ProcessedEvents},
		{"TEST_NOTIFICATIONS", c.Retention.TestNotifications},
	} {
		if err := j.cfg.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("%sRETENTION__%s__*: %w", Prefix, j.name, err))
		}
	}
	return errors.Join(errs...)
}

// validateOutputs checks the config of the email output, the webhook output, and
// the worker. Each error names the variable.
func (c Config) validateOutputs() []error {
	var errs []error
	if strings.TrimSpace(c.Email.URL) == "" {
		errs = append(errs, fmt.Errorf("%sEMAIL__URL: is required", Prefix))
	}
	if strings.TrimSpace(c.Email.From) == "" {
		errs = append(errs, fmt.Errorf("%sEMAIL__FROM: is required", Prefix))
	}
	if t := c.Email.Timeout; t < MinEmailTimeout || t > MaxEmailTimeout {
		errs = append(errs, fmt.Errorf("%sEMAIL__TIMEOUT: must be from %s to %s", Prefix, MinEmailTimeout, MaxEmailTimeout))
	}
	if t := c.Webhooks.Timeout; t < MinWebhookTimeout || t > MaxWebhookTimeout {
		errs = append(errs, fmt.Errorf("%sWEBHOOKS__TIMEOUT: must be from %s to %s", Prefix, MinWebhookTimeout, MaxWebhookTimeout))
	}
	if _, err := c.Webhooks.Prefixes(); err != nil {
		errs = append(errs, fmt.Errorf("%sWEBHOOKS__ALLOWED_CIDRS: %w", Prefix, err))
	}
	if n := c.Worker.Concurrency; n < MinWorkers || n > MaxWorkers {
		errs = append(errs, fmt.Errorf("%sWORKER__CONCURRENCY: must be from %d to %d", Prefix, MinWorkers, MaxWorkers))
	}
	if a := c.Worker.MaxAge; a < MinMaxAge || a > MaxMaxAge {
		errs = append(errs, fmt.Errorf("%sWORKER__MAX_AGE: must be from %s to %s", Prefix, MinMaxAge, MaxMaxAge))
	}
	return errs
}

// SecretsCLI is the config of the subcommand rewrap-secrets. It needs the
// database and the master keys only.
type SecretsCLI struct {
	LogLevel slog.Level      `env:"LOG_LEVEL" envDefault:"INFO"`
	Database clientpg.Config `envPrefix:"DATABASE__"`
	Secrets  secrets.Config  `envPrefix:"SECRETS__"`
}

// LoadSecretsCLI reads the environment for the subcommand.
func LoadSecretsCLI() (SecretsCLI, error) {
	var cfg SecretsCLI
	if err := platformconfig.Load(Prefix, &cfg); err != nil {
		return SecretsCLI{}, err
	}
	return cfg, nil
}
