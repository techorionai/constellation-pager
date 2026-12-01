# Retention

The service runs 7 retention jobs. A job runs when its tick starts, then waits for its interval. Only one instance runs a job at a time (an advisory lock).

| Job | What it deletes | Default period |
| --- | --------------- | -------------- |
| `outbox` | Published rows of the event outbox | 72 h |
| `event_stream` | Old entries of `events.stream:pager` | 72 h |
| `audit_outbox` | Published rows of the audit outbox | 168 h |
| `audit_stream` | Old entries of `audit.stream:pager` | 168 h |
| `alerts` | Resolved alerts | 1440 h (60 days) |
| `processed_events` | The rows of `processed_events` and of `webhook_endpoint_states` | 168 h |
| `test_notifications` | Test notifications that are `sent` or `failed` | 168 h |

Each job has the variables `PAGER_RETENTION__<JOB>__PERIOD`, `PAGER_RETENTION__<JOB>__INTERVAL` (1 minute or more, default 1 hour), and `PAGER_RETENTION__<JOB>__BATCH_SIZE` (from 1 to 100000, default 1000). The job names in the variables are `OUTBOX`, `EVENT_STREAM`, `AUDIT_OUTBOX`, `AUDIT_STREAM`, `ALERTS`, `PROCESSED_EVENTS`, and `TEST_NOTIFICATIONS`.

## Alerts

The `alerts` job deletes an alert when `resolved_at` is older than the period. The activities of the alert go with a cascade delete. An open alert has no `resolved_at`, so the job never deletes it.

The default period of 60 days is the default period of the audit entries, so the history and its audit trail have the same age. If the business needs a longer history, set `PAGER_RETENTION__ALERTS__PERIOD` to a longer time, for example `4320h`.

## Processed events

The job `processed_events` deletes the rows of the table `processed_events` with `processed_at` older than the period. It also deletes the rows of the table `webhook_endpoint_states` with `updated_at` older than the period. The default period of 168 hours is more than the 72 hours that the event stream keeps. An event that is older than the stream retention cannot come again, so a row is not needed after the period.

## Notifications

A notification with an alert goes with its alert (a cascade delete when the `alerts` job deletes the alert). A test notification has no alert, so the job `test_notifications` deletes it when `created_at` is older than the period (7 days by default). The job keeps a notification that is `pending` or `sending`. The log of a channel stays after a delete of the channel, until the alert retention deletes it with the alert.
