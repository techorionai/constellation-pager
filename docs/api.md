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
| `AlertSources_list` | `GET /v1/alert-sources` | `pager:source:read` | Works |
| `AlertSources_create` | `POST /v1/alert-sources` | `pager:source:write` | Works |
| `AlertSources_get` | `GET /v1/alert-sources/{id}` | `pager:source:read` | Works |
| `AlertSources_update` | `PATCH /v1/alert-sources/{id}` | `pager:source:write` | Works |
| `AlertSources_delete` | `DELETE /v1/alert-sources/{id}` | `pager:source:write` | Works |
| `AlertSources_rotateToken` | `POST /v1/alert-sources/{id}/rotate-token` | `pager:source:write` | Works |
| `GrafanaIntake_receive` | `POST /v1/intake/grafana` | None. The intake token of an alert source. | Works |
| `NotificationChannels_list` | `GET /v1/notification-channels` | `pager:channel:read` | Works |
| `NotificationChannels_create` | `POST /v1/notification-channels` | `pager:channel:write` | Works |
| `NotificationChannels_get` | `GET /v1/notification-channels/{id}` | `pager:channel:read` | Works |
| `NotificationChannels_update` | `PATCH /v1/notification-channels/{id}` | `pager:channel:write` | Works |
| `NotificationChannels_delete` | `DELETE /v1/notification-channels/{id}` | `pager:channel:write` | Works |
| `NotificationChannels_test` | `POST /v1/notification-channels/{id}/test` | `pager:channel:write` | Works |
| `NotificationChannels_rotateSecret` | `POST /v1/notification-channels/{id}/rotate-secret` | `pager:channel:write` | Works |
| `NotificationChannels_listNotifications` | `GET /v1/notification-channels/{id}/notifications` | `pager:channel:read` | Works |
| `Notifications_list` | `GET /v1/alerts/{id}/notifications` | `pager:alert:read` | Works |

No operation returns 501.

## Roles

| Role | Permissions |
| ---- | ----------- |
| `reporter` | `pager:alert:create` |
| `responder` | `pager:alert:read`, `pager:alert:manage` |
| `viewer` | `pager:alert:read`, `pager:source:read`, `pager:channel:read` |
| `admin` | All 7 permissions |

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

`Alerts_create` and the Grafana intake have a rate limit. A request over the limit of its app gets 429 `rate_limited` with `Retry-After`. The other operations declare 429 for a later limit. See [Configuration](configuration.md).

The counter is in Valkey. If Valkey fails, the service does not stop the intake. It writes a warning, counts the failed check in a metric, and uses a counter in memory for each app with the same limit. Each instance of the service has its own memory counter, so the total limit of an app is the limit multiplied by the number of instances until Valkey is back.

## Alert sources

An alert source is one sender of alerts to the Grafana intake, for example one Grafana. Each source has an intake token. An admin manages the sources.

| Field | Rule |
| ----- | ---- |
| `name` | `^[a-z][a-z0-9-]{0,62}$`. It is unique. |
| `kind` | Only `grafana`. |
| `description` | 0 to 1024 characters. No control character. An empty text removes the description. |
| `defaultSeverity` | `critical`, `warning`, or `info`. The default is `critical`. |

| Request | Result |
| ------- | ------ |
| Create with a valid body | 201 with the source and the token. |
| Create or update to a name that exists | 409 `alert_source_name_taken`. |
| Update with no field | 400 `empty_update`. |
| A field that is not valid | 422 `validation_failed` with the field in `errors`. |
| A source that does not exist | 404 `alert_source_not_found`. |
| Delete | 204. The alerts of the source stay. The token stops to be valid. No resolve from Grafana can get to the open alerts of the deleted source. Before the delete, resolve the open alerts of the source. |
| Create or rotate with a token that another source has | 409 `alert_source_token_in_use`. |
| Rotate with `gracePeriodSeconds` from 0 to 86400 | 200 with the source and the new token. |
| Rotate with a grace period that is not valid | 422 `validation_failed`. |

The list gives the sources in the order `createdAt` descending, then `id` descending. The page rules of the alert list apply.

### Tokens

A token is `pgi_` and the base64url form of 32 random bytes with no padding. It has 47 characters. The service stores only the SHA-256 hash of the token and the last 4 characters (`tokenHint`). The create response and the rotate response show the token one time. No other response, audit entry, log record, span, or metric has the token or its hash.

A rotation makes a new token. The old token stays valid as the previous token for the grace period. The default is 86400 seconds (24 hours). With 0 seconds, the old token stops at once. Use 0 if the old token leaked. `previousTokenExpiresAt` of the source gives the end of the grace period. A second rotation replaces the previous token.

The alert source operations have no rate limit in this release.

## Grafana intake

`POST /v1/intake/grafana` has no platform token. The caller sends the intake token in the header `Authorization: Bearer <token>`. See [Grafana](grafana.md) for the contact point and the mapping.

The service does these checks in this order. A step runs only if the earlier steps pass.

| Step | Check | Refusal |
| ---- | ----- | ------- |
| 1 | The body size, a maximum of 1 MiB | 413 `content_too_large` |
| 2 | The rate limit for each client IP address | 429 `rate_limited` |
| 3 | The token | 401 `invalid_intake_token` with `WWW-Authenticate: Bearer` |
| 4 | The rate limit for each alert source | 429 `rate_limited` |
| 5 | The media type `application/json` | 415 `unsupported_media_type` |
| 6 | The decode of the body | 400 `invalid_alert_payload` |
| 7 | `version` is `"1"` | 422 `unsupported_payload_version` |
| 8 | A maximum of 100 alerts | 422 `too_many_alerts` |

The service decodes the body only after the token check. A request with a bad token has no known actor, so a refusal at steps 1 to 3 writes no audit entry. It writes a security log record and a metric with the reason. The reason of a 401 is `unknown`, `expired`, or `wrong_kind`. The response does not tell them apart. A refusal at steps 4 to 8 writes a log record with the ID of the source and the reason, and the same metric. It writes no audit entry.

An accepted request gives 204. All alerts of one request are one transaction. A repeat of the same request is safe: the grouping counts a trigger on the open alert and ignores a resolve of an alert that is resolved. An alert with a status that is not `firing` and not `resolved` gives 400 `invalid_alert_payload`, and the request changes nothing.

The limits `PAGER_INTAKE__IP_RATE_LIMIT_PER_MINUTE` and `PAGER_INTAKE__SOURCE_RATE_LIMIT_PER_MINUTE` use the Valkey counter. A 429 has `Retry-After` with the seconds to the end of the window. The body has no limit key and no limit value. If Valkey fails, the service uses a counter in memory for each key with the same limit.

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
| 400 | `empty_update` | An update of an alert source with no field. |
| 400 | `invalid_alert_payload` | The Grafana body is not valid JSON, or an alert has a status that is not valid. |
| 400 | `invalid_parameter` | A query value is not valid. |
| 400 | `invalid_page_token` | The page token is not valid. |
| 401 | | No valid token. |
| 403 | | The token lacks the scope. |
| 401 | `invalid_intake_token` | The intake token is not valid. |
| 404 | `alert_not_found` | The alert does not exist. |
| 404 | `alert_source_not_found` | The alert source does not exist. |
| 409 | `alert_resolved` | An acknowledge of a resolved alert. |
| 409 | `alert_source_name_taken` | The name of the alert source exists. |
| 409 | `alert_source_token_in_use` | Another alert source has the token. |
| 413 | `content_too_large` | The body is too large. |
| 422 | `validation_failed` | A field is not valid. |
| 422 | `app_claim_required` | The token has no valid `app` claim. |
| 415 | `unsupported_media_type` | The Grafana body is not `application/json`. |
| 422 | `unsupported_payload_version` | The Grafana payload version is not `"1"`. |
| 422 | `too_many_alerts` | The Grafana request has more than 100 alerts. |
| 429 | `rate_limited` | The app, the client IP address, or the alert source is over its limit. |
| 503 | `unavailable` | The database is not available. `Retry-After` is 5. |

## Notification channels

See [Outputs](outputs.md) for the channels, the formats, and the results.

### Field rules

| Field | Rule |
| ----- | ---- |
| `name` | `^[a-z][a-z0-9-]{0,62}$`. |
| `addresses` | 1 to 20 addresses with 3 to 254 characters. |
| `url` | A maximum of 2048 characters. |
| `kind` and `format` | They cannot change. |

The domain checks each rule, and the Problem names the field in `errors`.

| Case | Answer |
| ---- | ------ |
| A field of the other kind (`addresses` on a webhook channel, `url` on an email channel) | 422 `validation_failed` |
| An update with no field | 400 `empty_update` |
| A URL with a form that is not valid, or a URL that is too long | 422 `invalid_webhook_url`, field `/url` |
| A URL with a refused address | 422 `webhook_url_refused`, field `/url` |
| An unknown channel | 404 `notification_channel_not_found` |
| A name that exists | 409 `notification_channel_name_taken` |
| A test of a disabled channel | 409 `notification_channel_disabled` |
| A rotation of a channel with no signing secret | 409 `no_signing_secret` |
| `Notifications_list` for an unknown alert | 404 `alert_not_found` |

`enabled` `false` sets `disabledReason` to `admin`. `enabled` `true` clears `disabledReason`, also the value `gone`.

The create and rotate operations of a `generic` channel give `signingSecret` one time. No response has the webhook URL.

The channel operations and the notification operations have no rate limit in this release. The 429 response in the contract is for a later limit.
