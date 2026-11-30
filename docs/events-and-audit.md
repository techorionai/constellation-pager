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
| `pager:source:*` | `alert_source` | `denied` | A principal with no scope on an alert source route. |

The details of an entry have `originKind`, `dedupKey`, and `severity`. No entry has the summary, the details, or a label value, because they can have personal data or host names. A refused request writes an entry with the code of the refusal in the details.

An entry has the actor of the request. A change with no principal has the client ID of the service as the actor.

The service limits the entries of refused requests for each principal (`PAGER_AUDIT__REFUSED_LIMIT_PER_MINUTE`). A request over the limit gives a warning log record and a metric, and no entry.

A 429 and a 404 write no audit entry. An acknowledge or a resolve that gives 404 or 409 also writes no audit entry, because it changes no data.
