# Configuration

All variables have the prefix `PAGER_`. Two underscores divide the parts of a name, for example `PAGER_DATABASE__URL`.

## Variables

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `PAGER_LOG_LEVEL` | `INFO` | A level of `log/slog`. |
| `PAGER_HTTP__ADDR` | `:8080` | The public address. |
| `PAGER_HTTP__TRUSTED_PROXIES` | Empty | A comma list of CIDR prefixes. The service ignores `X-Forwarded-For` from other addresses. |
| `PAGER_ADMIN__*` | `:9090` | The admin server. See `platform-go` `health.Config`. |
| `PAGER_DATABASE__*` | None | The PostgreSQL client. `PAGER_DATABASE__MAX_CONNS` must be 10 plus `PAGER_WORKER__CONCURRENCY` or more (14 for the default). |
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
| `PAGER_EMAIL__URL` | Required | The base URL of the email service. The start fails without it. |
| `PAGER_EMAIL__FROM` | Required | The sender address of the emails. A sender rule of the app `pager` must allow it. The start fails without it. |
| `PAGER_EMAIL__FROM_NAME` | `Constellation Pager` | The display name of the sender. |
| `PAGER_EMAIL__TIMEOUT` | `10s` | From 1 s to 60 s. The limit of one request to the email service. |
| `PAGER_EMAIL__ALLOW_INSECURE_HTTP` | `false` | Lets the email URL use `http`. Use it for local tests only. |
| `PAGER_SECRETS__MASTER_KEY` or `PAGER_SECRETS__MASTER_KEY_FILE` | Required | The master key of the secrets store: 32 bytes in base64. |
| `PAGER_SECRETS__MASTER_KEY_ID` | Required | The ID of the master key. `^[a-z0-9-]{1,32}$`. |
| `PAGER_SECRETS__PREVIOUS_KEYS` or `PAGER_SECRETS__PREVIOUS_KEYS_FILE` | Empty | The previous keys for a rotation: `<id>:<base64>` items, divided by commas. |
| `PAGER_WEBHOOKS__ALLOW_PRIVATE_TARGETS` | `false` | Lets a channel point to the private address ranges. |
| `PAGER_WEBHOOKS__ALLOWED_CIDRS` | Empty | A comma list of CIDR prefixes. The address rules accept a loopback, link-local, or private address in them. A metadata address is never accepted. |
| `PAGER_WEBHOOKS__ALLOW_INSECURE_HTTP` | `false` | Lets a channel have an `http` URL. |
| `PAGER_WEBHOOKS__TIMEOUT` | `10s` | From 1 s to 60 s. The limit of one send to a webhook. |
| `PAGER_WORKER__CONCURRENCY` | `4` | From 1 to 64. The number of sends at the same time in one instance. |
| `PAGER_WORKER__MAX_AGE` | `2h` | From 1 minute to 24 hours. A notification that is older than this time fails with `attempts_exhausted`. |
| `PAGER_RETENTION__{OUTBOX,EVENT_STREAM,AUDIT_OUTBOX,AUDIT_STREAM,ALERTS,PROCESSED_EVENTS,TEST_NOTIFICATIONS}__* | See [Retention](retention.md) | `PERIOD`, `INTERVAL`, and `BATCH_SIZE` of each job. |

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

## Outputs

The email client of the pager needs the role `email:sender` in the identity service. An admin of the email service must make a sender rule of the app `pager` for `PAGER_EMAIL__FROM`. See [Outputs](outputs.md).

The lease of a notification is the larger of `PAGER_EMAIL__TIMEOUT` and `PAGER_WEBHOOKS__TIMEOUT`, plus 30 seconds.

The settings `PAGER_WEBHOOKS__ALLOW_PRIVATE_TARGETS`, `PAGER_WEBHOOKS__ALLOWED_CIDRS`, and `PAGER_WEBHOOKS__ALLOW_INSECURE_HTTP` weaken the address rules. Keep the defaults in production.
