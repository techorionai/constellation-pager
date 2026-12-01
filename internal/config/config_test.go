package config_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-pager/internal/config"
)

func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("PAGER_DATABASE__URL", "postgres://u:p@localhost:5432/pager?sslmode=disable")
	t.Setenv("PAGER_DATABASE__NAME", "pager")
	t.Setenv("PAGER_VALKEY__ADDRESS", "localhost:6379")
	t.Setenv("PAGER_VALKEY__KEY_PREFIX", "pager")
	t.Setenv("PAGER_AUTH__ISSUER", "https://id.example.com")
	t.Setenv("PAGER_CLIENT__ID", "pager")
	t.Setenv("PAGER_CLIENT__KEY_ID", "k1")
	t.Setenv("PAGER_CLIENT__PRIVATE_KEY", "pem")
	t.Setenv("PAGER_CLIENT__ISSUER", "https://id.example.com")
	t.Setenv("PAGER_IDENTITY__URL", "https://id.example.com")
	t.Setenv("PAGER_EVENTS__URL", "https://events.example.com")
	t.Setenv("PAGER_DATABASE__MAX_CONNS", "14")
	t.Setenv("PAGER_EMAIL__URL", "https://email.example.com")
	t.Setenv("PAGER_EMAIL__FROM", "pager@example.com")
	t.Setenv("PAGER_SECRETS__MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("PAGER_SECRETS__MASTER_KEY_ID", "test")
}

// U5 and U10 (plan 002): a bad value gives an error that names the variable. The audience is the
// constant pager, with or without the audience variable.
func TestU5_Config(t *testing.T) {
	cases := []struct{ name, value string }{
		{"PAGER_DATABASE__MAX_CONNS", "8"},
		{"PAGER_AUDIT__REFUSED_LIMIT_PER_MINUTE", "0"},
		{"PAGER_AUDIT__REFUSED_LIMIT_PER_MINUTE", "10001"},
		{"PAGER_INTAKE__SERVICE_RATE_LIMIT_PER_MINUTE", "0"},
		{"PAGER_INTAKE__SERVICE_RATE_LIMIT_PER_MINUTE", "100001"},
		{"PAGER_INTAKE__IP_RATE_LIMIT_PER_MINUTE", "0"},
		{"PAGER_INTAKE__IP_RATE_LIMIT_PER_MINUTE", "100001"},
		{"PAGER_INTAKE__SOURCE_RATE_LIMIT_PER_MINUTE", "0"},
		{"PAGER_RETENTION__PROCESSED_EVENTS__PERIOD", "-1h"},
		{"PAGER_RETENTION__PROCESSED_EVENTS__INTERVAL", "10s"},
		{"PAGER_AUTH__INTROSPECT__CACHE_TTL", "120s"},
		{"PAGER_AUTH__INTROSPECT__CACHE_TTL", "500ms"},
		{"PAGER_RETENTION__ALERTS__INTERVAL", "10s"},
		{"PAGER_HTTP__TRUSTED_PROXIES", "not-a-prefix"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			setRequired(t)
			t.Setenv(tc.name, tc.value)
			_, err := config.Load()
			want := tc.name[len(config.Prefix):]
			if strings.HasPrefix(want, "RETENTION__") {
				want = want[:strings.LastIndex(want, "__")] + "__*"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want the variable %s", err, tc.name)
			}
		})
	}

	setRequired(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Intake.IPRateLimitPerMinute != 600 || cfg.Intake.SourceRateLimitPerMinute != 600 {
		t.Fatalf("defaults: IP limit = %d, source limit = %d", cfg.Intake.IPRateLimitPerMinute, cfg.Intake.SourceRateLimitPerMinute)
	}
	if cfg.Intake.ServiceRateLimitPerMinute != 600 || cfg.Audit.RefusedLimitPerMinute != 60 || cfg.Auth.Introspect.CacheTTL != 30*time.Second {
		t.Fatalf("defaults: intake limit = %d, refused limit = %d, cache = %s",
			cfg.Intake.ServiceRateLimitPerMinute, cfg.Audit.RefusedLimitPerMinute, cfg.Auth.Introspect.CacheTTL)
	}

	// The variable for the audience has no effect.
	t.Setenv("PAGER_AUTH__AUDIENCE", "identity")
	t.Setenv("PAGER_AUTH__INTROSPECT__AUDIENCE", "identity")
	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.JWT().Audience != "pager" || cfg.Auth.IntrospectConfig().Audience != "pager" {
		t.Fatalf("audiences = %q and %q, want pager", cfg.Auth.JWT().Audience, cfg.Auth.IntrospectConfig().Audience)
	}
}

func TestMissingVariable(t *testing.T) {
	setRequired(t)
	if err := os.Unsetenv("PAGER_AUTH__ISSUER"); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "AUTH__ISSUER") {
		t.Fatalf("error = %v", err)
	}
}

// U12 (plan 003): the checks of the outputs. Each error names the variable. The
// lease is the longest time limit of a send plus 30 seconds.
func TestU12_OutputConfig(t *testing.T) {
	cases := []struct {
		name, value, want string
		unset             bool
	}{
		{"PAGER_DATABASE__MAX_CONNS", "10", "DATABASE__MAX_CONNS", false},
		{"PAGER_EMAIL__URL", "", "EMAIL__URL", true},
		{"PAGER_EMAIL__FROM", "", "EMAIL__FROM", true},
		{"PAGER_WEBHOOKS__TIMEOUT", "0s", "WEBHOOKS__TIMEOUT", false},
		{"PAGER_WEBHOOKS__TIMEOUT", "61s", "WEBHOOKS__TIMEOUT", false},
		{"PAGER_WEBHOOKS__ALLOWED_CIDRS", "nope", "WEBHOOKS__ALLOWED_CIDRS", false},
		{"PAGER_WORKER__CONCURRENCY", "0", "WORKER__CONCURRENCY", false},
		{"PAGER_WORKER__MAX_AGE", "10s", "WORKER__MAX_AGE", false},
		{"PAGER_RETENTION__TEST_NOTIFICATIONS__INTERVAL", "10s", "RETENTION__TEST_NOTIFICATIONS__*", false},
		{"PAGER_SECRETS__MASTER_KEY_ID", "", "SECRETS__MASTER_KEY_ID", true},
	}
	for _, tc := range cases {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			setRequired(t)
			if tc.unset {
				if err := os.Unsetenv(tc.name); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv(tc.name, tc.value)
			}
			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want the variable %s", err, tc.want)
			}
		})
	}

	setRequired(t)
	t.Setenv("PAGER_DATABASE__MAX_CONNS", "14")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Worker.Concurrency != 4 || cfg.Worker.MaxAge != 2*time.Hour || cfg.Webhooks.Timeout != 10*time.Second || cfg.Email.FromName != "Constellation Pager" {
		t.Fatalf("defaults = %+v %+v %+v", cfg.Worker, cfg.Webhooks, cfg.Email)
	}
	if cfg.Webhooks.AllowPrivateTargets || cfg.Webhooks.AllowInsecureHTTP || cfg.Webhooks.AllowedCIDRs != "" {
		t.Fatal("the address rules are not strict by default")
	}
	cfg.Email.Timeout, cfg.Webhooks.Timeout = 30*time.Second, 10*time.Second
	if got := cfg.NotifyLease(); got != 60*time.Second {
		t.Fatalf("lease = %s, want 60s", got)
	}
}
