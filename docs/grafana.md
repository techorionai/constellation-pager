# Grafana

Grafana sends its alerts to the pager with a webhook contact point. The pager makes, groups, and resolves alerts from the webhook requests.

## Contact point

| Setting | Value |
| ------- | ----- |
| Integration | Webhook |
| URL | `https://<pager host>/v1/intake/grafana` |
| HTTP method | `POST` |
| Authorization header, scheme | `Bearer` |
| Authorization header, credentials | The intake token of an alert source |
| Max alerts | `100` |

The service reads the token from the header `Authorization`. It does not check the HMAC signature of Grafana. TLS at the edge protects the token in transit. In a Compose install, Grafana and the pager use an internal network only.

Do these steps for a new Grafana:

1. Make an alert source with `AlertSources_create` (kind `grafana`), or import a token with the command `pager alert-sources import`. See [Operations](operations.md).
2. Put the token in the contact point of Grafana.
3. Use the contact point in a notification policy.

Grafana repeats a request that fails. The mapping below never refuses a whole request for one long text, so only a broken payload gives a 4xx status.

## Mapping

The service reads the field `version` and the list `alerts`. For each alert it reads `status`, `labels`, `annotations`, `fingerprint`, `generatorURL`, `dashboardURL`, `panelURL`, and `silenceURL`. It ignores all other fields. It does not use `startsAt` and `endsAt`. The times of an alert are the receive times of the pager.

| Alert field | Rule |
| ----------- | ---- |
| `status` | `firing` is a trigger. `resolved` is a resolve. Another value gives 400 `invalid_alert_payload`. |
| Dedup key | The `fingerprint` if it matches `^[0-9a-f]{1,64}$`. Else `labels:` and the first 32 hex characters of the SHA-256 hash of the sorted labels. |
| Severity | The label `severity` if its lower case value is `critical`, `warning`, or `info`. Else the `defaultSeverity` of the alert source. |
| Summary | The annotation `summary`, then the label `alertname`, then the text `Grafana alert`. The service changes each control character to a space and cuts the text to 500 characters. A value that is empty or has only spaces goes to the next value. |
| Details | The annotation `description`, cut to 4096 characters. |
| Labels | The labels with a key that matches `^[A-Za-z_][A-Za-z0-9_.-]*$`, has a maximum of 128 characters, and has no `__` prefix. The service keeps the first 32 by key order and cuts each value to 512 characters. |
| Links | `generatorURL` (kind `generator`), `dashboardURL` (`dashboard`), `panelURL` (`panel`), and `silenceURL` (`silence`). The service keeps a value that is an absolute `http` or `https` URL with no user info and a maximum of 2048 bytes. |

The origin of the alert is `grafana` with the ID of the alert source. The key of the alert is the origin and the dedup key, so each alert source has its own alerts.

A resolve of an alert that is not open changes nothing. A repeat of a request is safe.

## Severity label for alert rules

Set the label `severity` on an alert rule to `critical`, `warning`, or `info`. A rule with no label, or with another value, gets the `defaultSeverity` of the alert source. The default is `critical`.

## Example

The file `resources/test/grafana/firing.json` is a webhook request with one firing alert. The file `resources/test/grafana/resolved.json` is the request for the same alert when it is resolved. The tests send them to the intake.
