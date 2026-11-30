CREATE TABLE alert_sources (
    id                        uuid PRIMARY KEY,
    name                      text NOT NULL UNIQUE,
    kind                      text NOT NULL CHECK (kind IN ('grafana')),
    description               text NULL,
    default_severity          text NOT NULL CHECK (default_severity IN ('critical', 'warning', 'info')),
    token_hash                bytea NOT NULL UNIQUE,
    token_hint                text NOT NULL,
    previous_token_hash       bytea NULL,
    previous_token_expires_at timestamptz NULL,
    created_at                timestamptz NOT NULL,
    updated_at                timestamptz NOT NULL
);

-- The intake looks up the hash of a token in the current hash and in the previous
-- hash. The current hash has the unique index of its column.
CREATE INDEX alert_sources_previous_token_hash ON alert_sources (previous_token_hash) WHERE previous_token_hash IS NOT NULL;
CREATE INDEX alert_sources_created ON alert_sources (created_at DESC, id DESC);

-- The consumer of the events stream finds a duplicate event with the source and
-- the ID of the CloudEvent. The retention job deletes old rows.
CREATE TABLE processed_events (
    event_source text NOT NULL,
    event_id     text NOT NULL,
    processed_at timestamptz NOT NULL,
    PRIMARY KEY (event_source, event_id)
);

CREATE INDEX processed_events_processed_at ON processed_events (processed_at);

-- The time of the last event of each webhook endpoint. An event that is older
-- than this time changes no alert.
CREATE TABLE webhook_endpoint_states (
    endpoint_id     text PRIMARY KEY,
    last_event_type text NOT NULL,
    last_event_time timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL
);

CREATE INDEX webhook_endpoint_states_updated_at ON webhook_endpoint_states (updated_at);
