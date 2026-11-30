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
| `PAGER_RETENTION__{OUTBOX,EVENT_STREAM,AUDIT_OUTBOX,AUDIT_STREAM,ALERTS}__*` | See [Retention](retention.md) | `PERIOD`, `INTERVAL`, and `BATCH_SIZE` of each job. |

The variable `PAGER_AUTH__AUDIENCE` has no effect. The audience of the service is the constant `pager`.

People acknowledge and resolve alerts with a personal API token (`cpat_`) from scripts and chat tools. The verifier `auth.ByFormat` takes a JWT or an API token. The revocation listener reads `events.stream:identity` and removes a revoked token from the cache at once.

## Rate limit of the intake

The limit of `Alerts_create` counts the requests of one app in a fixed window of one minute. The counter is a Valkey key. A request over the limit gets 429 with `Retry-After` and the code `rate_limited`. The body does not give the key or the limit.

If Valkey does not answer, the intake goes on and the service writes a warning. A failed counter must not stop alerts.

Only `Alerts_create` has a limit in this release.

## Valkey user

The Valkey user of the service needs the key rule `~pager:*` and these selectors of `platform-go`:

- the producer selector of the own event stream (`pager`),
- the read selector of the stream `identity` (the revocation listener),
- the audit producer selector of the own audit stream.

The service uses no Valkey script.

## Identity client

The client of the service needs the role `events:producer`, to register the event types.
