-- Notification channels. The webhook URL and the signing secrets are in the
-- secrets store, not in this table. url_host has the host and the port only.
CREATE TABLE notification_channels (
    id                         uuid PRIMARY KEY,
    name                       text NOT NULL UNIQUE,
    kind                       text NOT NULL CHECK (kind IN ('email', 'webhook')),
    enabled                    boolean NOT NULL,
    disabled_reason            text NULL CHECK (disabled_reason IN ('admin', 'gone')),
    min_severity               text NOT NULL CHECK (min_severity IN ('critical', 'warning', 'info')),
    notify_on                  text[] NOT NULL,
    addresses                  jsonb NULL,
    format                     text NULL CHECK (format IN ('slack', 'teams', 'discord', 'generic')),
    url_host                   text NULL,
    has_signing_secret         boolean NOT NULL,
    previous_secret_expires_at timestamptz NULL,
    created_at                 timestamptz NOT NULL,
    updated_at                 timestamptz NOT NULL
);

CREATE INDEX notification_channels_created ON notification_channels (created_at DESC, id DESC);

-- The queue and the log of the notifications. channel_id has no foreign key,
-- because the log stays after a delete of the channel.
CREATE TABLE notifications (
    id              uuid PRIMARY KEY,
    alert_id        uuid NULL REFERENCES alerts (id) ON DELETE CASCADE,
    channel_id      uuid NOT NULL,
    trigger         text NOT NULL CHECK (trigger IN ('triggered', 'acknowledged', 'resolved', 'test')),
    status          text NOT NULL CHECK (status IN ('pending', 'sending', 'sent', 'failed')),
    attempts        integer NOT NULL,
    next_attempt_at timestamptz NOT NULL,
    lease_until     timestamptz NULL,
    failure_code    text NULL,
    last_error_kind text NULL,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    sent_at         timestamptz NULL
);

CREATE INDEX notifications_claim ON notifications (status, next_attempt_at);
CREATE INDEX notifications_alert ON notifications (alert_id, created_at DESC, id DESC);
CREATE INDEX notifications_channel ON notifications (channel_id, created_at DESC, id DESC);
-- The retention job of the test notifications reads this index.
CREATE INDEX notifications_tests ON notifications (created_at) WHERE alert_id IS NULL;

ALTER TABLE alert_activities ADD COLUMN notification_id uuid NULL;
ALTER TABLE alert_activities ADD COLUMN channel_id uuid NULL;
