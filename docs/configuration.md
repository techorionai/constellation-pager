# Configuration

All variables have the prefix `PAGER_`. Two underscores divide the parts of a name, for example `PAGER_DATABASE__URL`.

## Variables

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `PAGER_LOG_LEVEL` | `INFO` | A level of `log/slog`. |
| `PAGER_HTTP__ADDR` | `:8080` | The public address. |
| `PAGER_HTTP__TRUSTED_PROXIES` | Empty | A comma list of CIDR prefixes. The service ignores `X-Forwarded-For` from other addresses. |
| `PAGER_ADMIN__*` | `:9090` | The admin server. See `platform-go` `health.Config`. |
| `PAGER_DATABASE__*` | None | The PostgreSQL client. `PAGER_DATABASE__MAX_CONNS` must be 10 or more. |
| `PAGER_VALKEY__*` | None | The Valkey client. The key prefix is `pager`. |
| `PAGER_AUTH__ISSUER` | Required | The issuer of the identity service. |
| `PAGER_AUTH__*` | See `platform-go` | The JWT verifier. The audience is always `pager`. |
| `PAGER_AUTH__INTROSPECT__*` | See below | The verifier of personal API tokens. |
| `PAGER_AUTH__INTROSPECT__CACHE_TTL` | `30s` | From 1 s to 60 s. |
| `PAGER_CLIENT__*` | None | The client credentials of the service. |
| `PAGER_IDENTITY__*` | None | The identity client. |
| `PAGER_EVENTS__*` | None | The events client. |
| `PAGER_AUDIT__REFUSED_LIMIT_PER_MINUTE` | `60` | From 1 to 10000. The limit of audit entries of refused requests for each principal. |
| `PAGER_INTAKE__SERVICE_RATE_LIMIT_PER_MINUTE` | `600` | From 1 to 100000. The limit of `Alerts_create` requests for each app. |
| `PAGER_INTAKE__IP_RATE_LIMIT_PER_MINUTE` | `600` | From 1 to 100000. The limit of Grafana intake requests for each client IP address. It applies before the token check. |
| `PAGER_INTAKE__SOURCE_RATE_LIMIT_PER_MINUTE` | `600` | From 1 to 100000. The limit of Grafana intake requests for each alert source. It applies after the token check. |
| `PAGER_RETENTION__{OUTBOX,EVENT_STREAM,AUDIT_OUTBOX,AUDIT_STREAM,ALERTS,PROCESSED_EVENTS}__*` | See [Retention](retention.md) | `PERIOD`, `INTERVAL`, and `BATCH_SIZE` of each job. |

The variable `PAGER_AUTH__AUDIENCE` has no effect. The audience of the service is the constant `pager`.

People acknowledge and resolve alerts with a personal API token (`cpat_`) from scripts and chat tools. The verifier `auth.ByFormat` takes a JWT or an API token. The revocation listener reads `events.stream:identity` and removes a revoked token from the cache at once.

## Rate limits of the intake

The limit of `Alerts_create` counts the requests of one app in a fixed window of one minute. The Grafana intake has 2 limits: one for each client IP address (before the token check) and one for each alert source (after the token check). Each counter is a Valkey key. A request over a limit gets 429 with `Retry-After` and the code `rate_limited`. The body does not give the key or the limit.

The client IP address comes from the `clientinfo` middleware. Set `PAGER_HTTP__TRUSTED_PROXIES` to the CIDR prefixes of the reverse proxies. Else all requests that come through a proxy have the address of the proxy and share one limit.

If Valkey does not answer, the intake goes on with a counter in memory for each key and the same limit. The service writes a warning. A failed counter must not stop alerts.

The alert source operations have no limit in this release.

## Valkey user

The Valkey user of the service needs the key rule `~pager:*` and these selectors of `platform-go`:

- the producer selector of the own event stream (`pager`),
- the read selector of the stream `identity` (the revocation listener),
- the consumer selector of the stream `events` (`ConsumeStreams("events")` of `platform-go`),
- the audit producer selector of the own audit stream.

The consumer selector gives `XREADGROUP`, `XACK`, `XAUTOCLAIM`, and the group commands on `events.stream:events`. The Valkey ACL cannot limit a group name, so the commands of the consumer selector also work on the groups of other consumers of that stream. The events service has the same right.

The service uses no Valkey script.

## Identity client

The client of the service needs the role `events:producer`, to register the event types.
