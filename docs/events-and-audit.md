# Events and audit

Each change of an alert writes one audit entry and one event in the transaction of the change. The relays send them to the Valkey streams after the commit.

## Events

The streams are `events.stream:pager`. The subject of each event is `alerts/<alert id>`. The data has no summary and no label. A reader gets them with `Alerts_get`.

| Event type | When | Data |
| ---------- | ---- | ---- |
| `pager.alert.triggered` | A trigger made a new alert. | `alertId`, `originKind`, `severity` |
| `pager.alert.acknowledged` | A principal acknowledged an alert. | `alertId` |
| `pager.alert.resolved` | The origin or a principal resolved an alert. | `alertId`, `resolvedBy` (`origin` or `principal`) |

A grouped trigger writes no event. A request that changes nothing writes no event.

## Audit entries

The stream is `audit.stream:pager`.

| Action | Target | Result | When |
| ------ | ------ | ------ | ---- |
| `pager:alert:trigger` | `alert` and the alert ID | `success` | A trigger made a new alert. |
| `pager:alert:acknowledge` | `alert` and the alert ID | `success` | An acknowledge changed an alert. |
| `pager:alert:resolve` | `alert` and the alert ID | `success` | A resolve changed an alert. |
| `pager:alert:create` | None | `denied` or `invalid` | A refused request of the intake before the service knows the action. |
| `pager:alert:trigger`, `pager:alert:resolve` | None | `invalid` | An intake with a field that is not valid. |
| `pager:alert:acknowledge`, `pager:alert:resolve` | `alert` | `denied` | A principal with no scope. |
| `pager:alert_source:create` | `alert_source` and the source ID | `success` | An admin or the import command made a source. |
| `pager:alert_source:update` | `alert_source` and the source ID | `success` | An update changed a source. The details have the names of the changed fields. |
| `pager:alert_source:delete` | `alert_source` and the source ID | `success` | An admin deleted a source. |
| `pager:alert_source:rotate_token` | `alert_source` and the source ID | `success` | A rotation or the import command changed the token. The details have `gracePeriodSeconds`. |
| `pager:alert_source:*` | `alert_source` | `denied` or `invalid` | A principal with no scope on an alert source route, or a request that is not valid. |

The details of an alert entry have `originKind`, `dedupKey`, and `severity`. An entry of the Grafana intake also has `sourceId` and `token` (`current` or `previous`). An entry of an alert from an event also has `eventSource` and `eventId`. The details of a source entry have the `name` of the source. No source entry has a token or the hash of a token. No entry has the summary, the details, or a label value, because they can have personal data or host names. A refused request writes an entry with the code of the refusal in the details.

An entry has the actor of the request. A change with no principal has an actor of its own:

| Change | Actor |
| ------ | ----- |
| An alert from the Grafana intake | `system` |
| An alert from an event of the events service | `system` |
| The import command `alert-sources import` | `operator` |
| An event that the pager writes | The service (the client ID of the service) |

The service has no principal for the Grafana intake, because the caller has only an intake token. A rejected intake request writes no audit entry. It writes a security log record and the metric `constellation.pager.intake.refused`.

The service limits the entries of refused requests for each principal (`PAGER_AUDIT__REFUSED_LIMIT_PER_MINUTE`). A request over the limit gives a warning log record and a metric, and no entry.

A 429 and a 404 write no audit entry. An acknowledge or a resolve that gives 404 or 409 also writes no audit entry, because it changes no data.

## Consumed events

The pager reads `events.stream:events` with the consumer group `pager`. At the first start, the group reads the events that the stream keeps. The consumer never drops a message. An event stays pending until PostgreSQL has stored it.

| Event type | Data | Result |
| ---------- | ---- | ------ |
| `events.webhook_endpoint.disabled` | `endpointId`, `reason` `failing` or `gone` | A trigger. |
| `events.webhook_endpoint.disabled` | `reason` `admin` | No alert. An admin knows about the disable. |
| `events.webhook_endpoint.enabled` | `endpointId` | A resolve of the alert of the endpoint. |
| `events.webhook_endpoint.deleted` | `endpointId` | A resolve of the alert of the endpoint. |
| Each other type | | No change. |

The alert has the origin `platform_event` and the app `events`. The `dedupKey` is `webhook_endpoint:<endpointId>`. The severity is `warning`. The summary is a fixed text, because the event has no URL. The `resource` is the app `events`, the type `webhook_endpoint`, and the endpoint ID. A reader builds a link with the link templates of the events app.

The consumer is safe for a repeat and for a change of order:

- The table `processed_events` keeps the source and the ID of each event. An event that came before changes nothing.
- The table `webhook_endpoint_states` keeps the time of the last event of each endpoint. An event with an older time changes no alert. An event with the same time as the last event changes the alert, and the event that the consumer handles last wins. An event with no time or with a time that is not valid has the outcome `invalid` and changes no state. Thus a late `disabled` event does not open an alert for an endpoint that is enabled.

The metric `constellation.pager.events.consumed` has the attributes `type` and `outcome`. The outcomes are `created`, `grouped`, `resolved`, `ignored`, `duplicate`, `stale`, `skipped`, and `invalid`. The type is `other` for a type that the pager does not use.
