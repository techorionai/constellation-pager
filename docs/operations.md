# Operations

## Import an intake token

An install must configure the Grafana contact point before the first start of the pager. An API call needs a running pager and an admin token. The command `alert-sources import` has no such need.

```sh
pager alert-sources import --name grafana --kind grafana --token-file /run/secrets/pager-intake-token
```

| Flag | Rule |
| ---- | ---- |
| `--name` | The name of the alert source. `^[a-z][a-z0-9-]{0,62}$`. |
| `--kind` | `grafana`. |
| `--token-file` | A file with the token. The default is standard input. |

The command takes the token from the file or from standard input. It deletes one LF or one CRLF at the end. The token must match `^pgi_[A-Za-z0-9_-]{43}$`. A deploy makes a token with `openssl`:

```sh
(umask 077 && printf 'pgi_%s' "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')" > token)
```

The token file is a secret. The command makes it with the mode 600, so only the owner can read it. Do not make the file with a wider mode. Delete the file when Grafana and the pager have the token.

The same file goes to Grafana and to the import command. Run the import command as a one-shot container with the same environment as the service (`PAGER_*`). It runs the migrations first.

| Case | Result |
| ---- | ------ |
| No source has the name | The command makes the source with the default severity `critical` and no description. The output is `created`. |
| The source has this token | No change and no audit entry. The output is `unchanged`. |
| The source has another token | The command sets the new token and clears the previous token. The output is `rotated`. |
| The source has another kind than `--kind` | The command stops with an error. It does not change the source. |
| Another source has the token as its current or previous token | The command stops with an error. It does not change a source. |

A change writes one audit entry with the actor `operator`: `pager:alert_source:create` or `pager:alert_source:rotate_token`. The entry has no token. A token change through the command has no grace period, because the operator controls both sides. The command exits with 2 for an argument that is not valid and with 1 for a failure. No message has the token.

## Rotate the token of Grafana

1. Call `AlertSources_rotateToken` with the ID of the source. The default grace period is 24 hours. The response has the new token one time.
2. Put the new token in the contact point of Grafana.
3. The old token stops to be valid at the end of the grace period. To stop it at once, call the operation with `gracePeriodSeconds` 0, or rotate again with 0.

If a token leaked, rotate with `gracePeriodSeconds` 0 and update Grafana at once. Grafana repeats the failed requests, so no alert is lost when the update is fast.

With the command: run `alert-sources import` with the new token. The old token stops at once.

## Delete an alert source

A delete keeps the alerts of the source. Grafana cannot resolve them after the delete, because the token of the source is not valid. The retention job deletes only resolved alerts. Thus, before you delete a source, resolve its open alerts with the alert API.

## Check the intake

| Signal | Meaning |
| ------ | ------- |
| `constellation.pager.intake.requests` with `result` `accepted` | Grafana requests that the service stored. |
| `constellation.pager.intake.refused` | Refused requests. The attribute `reason` tells why. A growing `unknown` or `expired` means a wrong or old token in a contact point. |
| `constellation.pager.events.consumed` | Events of the events service that the pager handled. |

A refused request writes a log record with the text `an intake request was refused`, the reason, and the client IP address. It has no token.
