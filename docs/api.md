# API

The contract is `api/openapi/Constellation.Pager.openapi.yaml`. It comes from `constellation-contracts` (tag in `api/openapi/CONTRACTS_VERSION`). This page gives the rules of the service.

Each response, also an error response, has `Cache-Control: no-store` and `Pragma: no-cache`.

## Operations

| Operation | Route | Scope | Status |
| --------- | ----- | ----- | ------ |
| `Alerts_create` | `POST /v1/alerts` | `pager:alert:create` | Works |
| `Alerts_list` | `GET /v1/alerts` | `pager:alert:read` | Works |
| `Alerts_get` | `GET /v1/alerts/{id}` | `pager:alert:read` | Works |
| `AlertActivities_list` | `GET /v1/alerts/{id}/activities` | `pager:alert:read` | Works |
| `Alerts_acknowledge` | `POST /v1/alerts/{id}/acknowledge` | `pager:alert:manage` | Works |
| `Alerts_resolve` | `POST /v1/alerts/{id}/resolve` | `pager:alert:manage` | Works |
| `AlertSources_*` (6 operations) | `/v1/alert-sources` | `pager:source:read` or `pager:source:write` | 501 `not_implemented` |
| `GrafanaIntake_receive` | `POST /v1/intake/grafana` | None | 501 `not_implemented` |

The 501 operations come with techorionai/constellation-pager#2. The service checks the token and the scope of the alert source operations before it gives 501. The Grafana intake has no check. It gives 501 before the service reads the body.

## Roles

| Role | Permissions |
| ---- | ----------- |
| `reporter` | `pager:alert:create` |
| `responder` | `pager:alert:read`, `pager:alert:manage` |
| `viewer` | `pager:alert:read`, `pager:source:read` |
| `admin` | All 5 permissions |

## Intake for services

`Alerts_create` takes the `app` claim of the token as the app of the origin. The claim must match `^[a-z][a-z0-9_]*$` and have a maximum of 32 characters. A caller with no valid claim gets 422 `app_claim_required`.

| Action | Result |
| ------ | ------ |
| `trigger` with no open alert | `created`. The status is 201. |
| `trigger` with an open alert | `grouped`. The status is 200. |
| `resolve` with an open alert | `resolved`. The status is 200. |
| `resolve` with no open alert | `ignored`. The status is 200. The result has no `alertId`. |

A repeated trigger gives `grouped`. A repeated resolve gives `ignored`. Thus a retry is safe.

A resolve from the origin sets `resolvedBy.kind` to `origin`.

### Limits

| Field | Limit |
| ----- | ----- |
| `dedupKey` | 1 to 255 characters. `^[A-Za-z0-9._:/-]+$`. |
| `summary` | 1 to 500 characters. No control character: U+0000 to U+001F, U+007F to U+009F, U+2028, U+2029, and the bidirectional controls (U+061C, U+200E, U+200F, U+202A to U+202E, and U+2066 to U+2069). |
| `details` | 0 to 4096 characters. No NUL character. |
| `labels` | A maximum of 32 entries. A key has 1 to 128 characters and matches `^[A-Za-z_][A-Za-z0-9_.-]*$`. A value has 0 to 512 characters. |
| `resource.app` | An app key. |
| `resource.type` | `^[a-z][a-z0-9_]*$`, a maximum of 64 characters. |
| `resource.id` | 1 to 128 characters. `^[A-Za-z0-9._:-]+$`. |
| Body | A maximum of 64 KiB. A larger body gives 413 `content_too_large`. |

A field that breaks a limit gives 422 `validation_failed` with the field in `errors`. A `trigger` needs `severity` and `summary`. A `resolve` needs `action` and `dedupKey`.

### Rate limit

Only `Alerts_create` has a rate limit. A request over the limit of its app gets 429 `rate_limited` with `Retry-After`. The other operations declare 429 for a later limit. See [Configuration](configuration.md).

The counter is in Valkey. If Valkey fails, the service does not stop the intake. It writes a warning, counts the failed check in a metric, and uses a counter in memory for each app with the same limit. Each instance of the service has its own memory counter, so the total limit of an app is the limit multiplied by the number of instances until Valkey is back.

## Acknowledge and resolve

| Request | Result |
| ------- | ------ |
| Acknowledge a `triggered` alert | 200. The status is `acknowledged`. |
| Acknowledge an `acknowledged` alert | 200. No change. |
| Acknowledge a `resolved` alert | 409 `alert_resolved`. |
| Resolve a `triggered` or `acknowledged` alert | 200. The status is `resolved`. `resolvedBy.kind` is `principal`. |
| Resolve a `resolved` alert | 200. No change. |
| An alert that does not exist | 404 `alert_not_found`. |

## Lists

`Alerts_list` gives the alerts in the order `firstTriggeredAt` descending, then `id` descending. The filters are `status` and `severity` (repeatable), `originKind`, `sourceId`, `app`, `from` (inclusive), and `to` (exclusive). The `from` and `to` filters apply to `firstTriggeredAt`. `from` must be before `to`. A filter value that is not valid gives 400 `invalid_parameter`.

`AlertActivities_list` gives the activities of one alert in the order time ascending, then `id` ascending. A client must accept an activity kind that it does not know.

### Page tokens

The page size is from 1 to 200. The default is 50. A page token is opaque. It is the base64url form of a body and a check value of 6 bytes. The body has the operation, the filters, and the position. A token of another operation, with other filters, that has a changed byte, or that has more than 512 characters gives 400 `invalid_page_token`.

## Errors

| Status | Code | Cause |
| ------ | ---- | ----- |
| 400 | `invalid_request` | The body cannot be read. |
| 400 | `invalid_parameter` | A query value is not valid. |
| 400 | `invalid_page_token` | The page token is not valid. |
| 401 | | No valid token. |
| 403 | | The token lacks the scope. |
| 404 | `alert_not_found` | The alert does not exist. |
| 409 | `alert_resolved` | An acknowledge of a resolved alert. |
| 413 | `content_too_large` | The body is too large. |
| 422 | `validation_failed` | A field is not valid. |
| 422 | `app_claim_required` | The token has no valid `app` claim. |
| 429 | `rate_limited` | The app is over its limit. |
| 501 | `not_implemented` | The operation comes in a later issue. |
| 503 | `unavailable` | The database is not available. `Retry-After` is 5. |
