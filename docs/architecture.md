# Architecture

The pager service follows the hexagonal layout of the platform. Each layer has an import rule. The depguard rules of `.golangci.yml` enforce the rules. The test in `resources/test/lint` shows that each rule can fail.

## Layout

| Package | Content |
| ------- | ------- |
| `cmd/pager` | The binary. The command `pager` starts the server. The command `pager healthcheck` asks `/readyz` of the admin port. The command `pager alert-sources import` imports an intake token. |
| `api/openapi` | Copies of 3 files of `constellation-contracts`: the OpenAPI file, the manifest, and the event types. `CONTRACTS_VERSION` has the tag. |
| `internal/domain` | The alert, the origin, the transitions, the checks of the intake, the alert source and its token, the Grafana mapping, and the event mapping. It imports the standard library only. |
| `internal/ports/alertstore`, `internal/ports/sourcestore`, `internal/ports/eventstore`, `internal/ports/ratelimit` | The store ports and the rate limit port. |
| `internal/app/commands`, `internal/app/queries` | The use cases: intake, Grafana intake, acknowledge, resolve, alert sources, token check, events, import, get, list, activities, and page tokens. |
| `internal/adapters/postgres` | The stores of alerts, alert sources, notification channels, notifications, processed events, and endpoint states. |
| `internal/adapters/valkey` | The rate limit counter. |
| `internal/adapters/emailout` | The email output. It uses the email client of `platform-go`. |
| `internal/adapters/webhookout` | The webhook output. It uses `egress` and `webhook` of `platform-go`. |
| `internal/adapters/secrets` | The secrets of the channels (the webhook URL and the signing secrets). |
| `internal/adapters/urlcheck` | The check of a webhook URL with the address rules. |
| `internal/handlers/http` | The REST server, the scope table, the token check, the alert source handlers, and the Grafana intake. |
| `internal/handlers/worker/events` | The consumer handler of the stream of the events service. |
| `internal/services` | The composition root. |
| `migrations` | The SQL migrations. |

## Layer rules

| Layer | May import |
| ----- | ---------- |
| Domain | The standard library and the domain. |
| Ports | The standard library, the domain, and `internal/common`. |
| App | A short list of standard library packages, the domain, the ports, `internal/common`, `platform-go`, OpenTelemetry, and the UUID library. The list has no `net/http`. |
| Handlers | The app layer, the domain, the ports, `platform-go`, and the generated code. Not the adapters, `pgx`, and `valkey-go`. |
| Adapters | Not the app layer, not the handlers, not the composition root, and not another adapter. |

## Startup order

1. Check the config and the embedded files.
2. Connect to PostgreSQL and Valkey. Start the admin server. `/readyz` is 503.
3. Run the migrations with the advisory lock. The order is the outbox set, the audit outbox set, and then the own migrations (`0001_alerts` and `0002_alert_sources_processed_events`).
4. Make the audit writer, the stores, and the limiter. Start the 2 relays, the retention runner, and the revocation listener.
5. Publish the manifest and the event types in the background.
6. Make the commands and the queries. Start the consumer of the event stream of the events service. Start the public server. Mark the service as started.

`/readyz` is 200 when PostgreSQL, Valkey, the migrations, the manifest publisher, and the event type publisher are ready.

## Transactions

Each change of an alert is one transaction. The transaction has the change of the alert, the activity, the audit entry, and the event. The relays send the audit entries and the events to the streams after the commit.

## Grouping

The key of an alert is the origin key and the `dedupKey`. The origin key is `service:<app>`, `grafana:<sourceId>`, or `platform_event:<app>`.

A unique partial index on `(origin_key, dedup_key) WHERE status <> 'resolved'` keeps one open alert for each key. A trigger is one `INSERT ... ON CONFLICT ... DO UPDATE` statement:

- With no open alert, the statement makes a new alert. The result is `created`.
- With an open alert, the statement adds 1 to `occurrence_count` and sets `last_triggered_at`. The result is `grouped`.

The statement needs no lock and no retry. Two instances that get the same alert at the same time make one alert.

A grouped trigger changes only `occurrence_count`, `last_triggered_at`, and `updated_at`. The severity, the summary, the details, the labels, and the links stay as in the first trigger. A grouped trigger writes no activity, no audit entry, and no event. A metric counts it.

After the alert is `resolved`, a new trigger makes a new alert.

## Acknowledge and resolve

The commands lock the row of the alert with `SELECT ... FOR UPDATE`. A request that changes nothing gives 200 and writes nothing. An acknowledge of a resolved alert gives 409 `alert_resolved`.

## Telemetry

| Metric | Type | Attributes |
| ------ | ---- | ---------- |
| `constellation.pager.alerts.intake` | Counter | `origin_kind`, `outcome` |
| `constellation.pager.alerts.open` | Gauge | `status`, `severity` |
| `constellation.pager.audit.refused_dropped` | Counter | None |
| `constellation.pager.ratelimit.check_failed` | Counter | None |
| `constellation.pager.intake.requests` | Counter | `kind`, `result` |
| `constellation.pager.intake.refused` | Counter | `reason` |
| `constellation.pager.events.consumed` | Counter | `type`, `outcome` |

The outcomes of the intake counter are `created`, `grouped`, `resolved`, `ignored`, `rate_limited`, and `invalid`. A failed count of the gauge gives no observation.

The results of `constellation.pager.intake.requests` are `accepted`, `refused`, and `error`. The reasons of `constellation.pager.intake.refused` are `unknown`, `expired`, `wrong_kind`, `content_too_large`, `ip_rate_limited`, `source_rate_limited`, `unsupported_media_type`, `invalid_alert_payload`, `unsupported_payload_version`, and `too_many_alerts`.

The logs and the spans have no summary, no details, no label value, and no token.
