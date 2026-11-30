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
