# Outputs

The pager sends each change of an alert to the notification channels. A channel is an email channel or a webhook channel. An admin manages the channels with the API.

## Channels

A channel has a name, a kind, and two filters.

| Field | Rule |
| ----- | ---- |
| `name` | Unique. `^[a-z][a-z0-9-]{0,62}$`. |
| `kind` | `email` or `webhook`. It cannot change. |
| `enabled` | `false` stops new notifications. |
| `minSeverity` | The channel gets alerts with this severity or a higher severity. The default is `warning`. |
| `notifyOn` | A set of `triggered`, `acknowledged`, and `resolved`. The default is all 3. |
| `addresses` | Email channel only. 1 to 20 addresses with 3 to 254 characters. |
| `format` | Webhook channel only. `slack`, `teams`, `discord`, or `generic`. It cannot change. |
| `url` | Webhook channel only. A maximum of 2048 characters. It is write-only. |

A field of the other kind gives 422 `validation_failed`. A body with no field in an update gives 400 `empty_update`.

The webhook URL is a secret, because the URL of Slack, Teams, and Discord has a token in its path. The service keeps it in the secrets store with envelope encryption. No response, log record, span, audit entry, or event has the URL. A channel response has `urlHost` only. The email addresses are personal data, so they are only in the responses of the channel operations. They are not in a log record, an audit entry, an event, or the notification log.

### Disabled channels

`enabled` `false` sets `disabledReason` to `admin`. `enabled` `true` clears `disabledReason`, also the value `gone`. A disable stops new notifications for the channel. The notifications that are `pending` at that time are still sent. To stop them, delete the channel.

When a receiver answers 410, the service disables the channel with `disabledReason` `gone`. See [Results](#results).

### Webhook URL rules

The service checks the URL when an admin creates or changes a channel, and again before each send.

- The scheme is `https`. The scheme `http` needs `PAGER_WEBHOOKS__ALLOW_INSECURE_HTTP`.
- The URL has no user info and no fragment.
- The service refuses loopback, link-local, metadata, and private addresses, after DNS resolution too. `PAGER_WEBHOOKS__ALLOW_PRIVATE_TARGETS` and `PAGER_WEBHOOKS__ALLOWED_CIDRS` change this rule.
- The client follows no redirect and uses no proxy.

A URL that is not valid gives 422 `invalid_webhook_url`. A refused address gives 422 `webhook_url_refused`. Both problems have the field `/url`.

## Which changes give a notification

Each command that changes an alert adds one notification for each enabled channel that matches `minSeverity` and `notifyOn`. The notification and the change are in one transaction.

| Change | Trigger of the notification |
| ------ | --------------------------- |
| A trigger that makes a new alert (the intake of a service, the Grafana intake, and an event of the events service) | `triggered` |
| An acknowledge | `acknowledged` |
| A resolve (by a principal, by the origin, by Grafana, or by an event) | `resolved` |

A grouped trigger gives no notification. A change that changes nothing gives no notification.

## The queue

The notifications are rows of the table `notifications` in PostgreSQL. The worker of each instance claims due rows with `FOR UPDATE SKIP LOCKED` and a lease. The lease is the longest time limit of a send plus 30 seconds. The worker sends after the commit of the claim. A guarded write records the result. Thus more than one instance can run.

At a shutdown, the worker cancels the open sends and gives each notification back with no attempt counted.

`PAGER_WORKER__CONCURRENCY` (default 4) is the number of sends that run at the same time in one instance.

### Retries

A retry waits from 5 seconds to 5 minutes, with jitter. A `Retry-After` header of the receiver sets the wait, up to 5 minutes. A notification that is older than `PAGER_WORKER__MAX_AGE` (default `2h`) fails with `attempts_exhausted`. A page that comes hours late has little value, and the alert history keeps the failure.

## Results

### Webhook

| Answer | Result | `lastErrorKind` |
| ------ | ------ | --------------- |
| 2xx | `sent` | |
| 400, 401, 403, 404 | `failed` with `permanent_rejection` after 1 attempt | `http_<status>` |
| 410 | `failed` with `channel_gone`. The channel is disabled with the reason `gone`. | `http_410` |
| 408, 429, 5xx, 3xx, and each other status | Retry | `http_<status>` |
| A timeout | Retry | `timeout` |
| A TLS error | Retry | `tls` |
| Another network error | Retry | `connection` |
| A refused address at the connection, or a failed second check of the URL | `failed` with `permanent_rejection` after 1 attempt | `address_refused` or `url_refused` |

After a 410, the other `pending` notifications of the channel fail with `channel_gone` in the same transaction. The service writes the event `pager.notification_channel.disabled` and the audit entry `pager:notification_channel:disable` with the actor `system`.

### Email

| Answer of the email service | Result | `lastErrorKind` |
| --------------------------- | ------ | --------------- |
| 202, with each status | `sent`. The email service owns the delivery after the 202. | |
| 503, 429, 408, or no answer | Retry | `unavailable`, `timeout`, or `connection` |
| 409 `idempotency_request_in_progress` | Retry | `idempotency_in_progress` |
| 422 `sender_not_allowed` | `failed` with `permanent_rejection` | `sender_not_allowed` |
| 400, 413, or another 422 | `failed` with `permanent_rejection` | `invalid` |
| 401 | Retry. A new token can fix an old token. | `denied` |
| 403 | `failed` with `permanent_rejection` | `denied` |
| 422 `idempotency_key_reused` | `failed` with `permanent_rejection` | `idempotency_key_reused` |
| Another 4xx or a 3xx | `failed` with `permanent_rejection` | `rejected` |

The `Idempotency-Key` of an email is the ID of the notification. A retry after a timeout does not send a second email in 24 hours.

`lastErrorKind` has no URL, no address, and no text of the receiver.

### Delivery guarantee

Delivery is at least once. If a send succeeds and the worker then cannot store the result `sent`, the notification stays in the status `sending`. After the lease ends, a worker sends it again. A webhook receiver can get a duplicate. A generic webhook has the same `webhook-id` in a duplicate, so the receiver can remove duplicates with this ID.

### The log

Each failed notification writes the activity `notification_failed` (if it has an alert), the event `pager.notification.failed`, and a metric. Each sent notification writes the activity `notification_sent`. Both activities have `notificationId`, `channelId`, and the `occurrenceCount` of the alert at that time. They have no actor. `Notifications_list` and `NotificationChannels_listNotifications` give the notification log. The log of a channel stays after a delete of the channel.

## Message content

| Content | Where |
| ------- | ----- |
| Severity, status, summary, origin, first trigger time, occurrence count, and links | All formats |
| Details of the alert | Email and the generic body only |

The service changes each control character to a space. Each format has its own escape rule:

| Format | Body |
| ------ | ---- |
| `slack` | `{"text": ...}`. The characters `&`, `<`, and `>` become `&amp;`, `&lt;`, and `&gt;`, so that no text makes a mention or a link. |
| `discord` | `content` of 2000 characters or less, and `allowed_mentions` with an empty `parse` list, so that no text mentions a user, a role, or everyone. |
| `teams` | A message with one Adaptive Card. Each line is a `TextBlock`. The service escapes the markdown characters. |
| `generic` | The model `PagerWebhookAlertBody`: `type`, `alert` (the `Alert` model of the API), and `sentAt`. |
| Email | A text part only. The subject is `[<SEVERITY>] <Status>: <summary>`, cut to 200 characters. |

A test notification has the text `Test notification from Constellation Pager for channel <name>.` in each format. Its email subject is `[TEST] Constellation Pager channel <name>`. The generic body of a test has `type` `test` and no `alert`.

The formats follow these pages. Check them again if a receiver changes its format:

- Slack: https://api.slack.com/reference/surfaces/formatting#escaping
- Discord: https://discord.com/developers/docs/resources/webhook#execute-webhook
- Microsoft Teams (Workflows webhooks): https://learn.microsoft.com/en-us/microsoftteams/platform/webhooks-and-connectors/how-to/add-incoming-webhook

## The generic webhook

A request to a `generic` channel has the Standard Webhooks headers `webhook-id` (the ID of the notification), `webhook-timestamp`, and `webhook-signature`. A retry has the same `webhook-id`. The receiver must accept a test and must not fail on `type` `test`.

The create operation of a `generic` channel gives the signing secret (`whsec_` and the base64 of 32 random bytes) one time. The rotate operation makes a new secret. For 24 hours after a rotation, the signature header has 2 signatures: one for the new secret and one for the previous secret. A receiver that checks with one of them accepts the request.

Check a request with the `platform-go` package `webhook`:

```go
secret, _ := webhook.ParseSecret(whsec)
err := webhook.Verify(r.Header, body, time.Now(), 0, secret)
```

## Set up a receiver

1. Slack: make an incoming webhook for the channel. Use its URL with the format `slack`.
2. Microsoft Teams: make a workflow with the trigger "When a Teams webhook request is received". Use its URL with the format `teams`.
3. Discord: make a webhook in the settings of the channel. Use its URL with the format `discord`.
4. Other receivers: use the format `generic`, and save the signing secret of the create response.

Then call `NotificationChannels_test` to send a test notification. The result is in the log of the channel.

## An events webhook endpoint

The webhook output sends directly from the pager. It does not use the outgoing webhooks of the events service. Slack, Teams, and Discord need their own body. The channel filters and the notification log are features of the pager. An admin can still subscribe an endpoint of the events service to the event types `pager.alert.triggered`, `pager.alert.acknowledged`, and `pager.alert.resolved`. The endpoint gets the CloudEvent of the change.

## Email set-up

The email channel sends through the email service. The client `pager` needs the role `email:sender` in the identity service. An admin of the email service must make a sender rule of the app `pager` for the address of `PAGER_EMAIL__FROM`. Without the rule, each email fails with the kind `sender_not_allowed`.

## Metrics

| Metric | Type | Attributes |
| ------ | ---- | ---------- |
| `constellation.pager.notifications` | Counter | `kind`, `format`, `result` (`sent`, `retry`, `failed`, `released`) |
| `constellation.pager.notification.duration` | Histogram (seconds) | `kind`, `format`, `result` (`sent`, `retry`, `permanent`, `gone`) |
| `constellation.pager.notifications.due` | Gauge | None |
