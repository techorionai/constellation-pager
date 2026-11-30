CREATE TABLE alerts (
    id                 uuid PRIMARY KEY,
    origin_kind        text NOT NULL CHECK (origin_kind IN ('grafana', 'service', 'platform_event')),
    source_id          uuid NULL,
    origin_app         text NULL,
    origin_key         text NOT NULL,
    dedup_key          text NOT NULL,
    status             text NOT NULL CHECK (status IN ('triggered', 'acknowledged', 'resolved')),
    severity           text NOT NULL CHECK (severity IN ('critical', 'warning', 'info')),
    summary            text NOT NULL,
    details            text NULL,
    labels             jsonb NOT NULL,
    links              jsonb NOT NULL,
    resource           jsonb NULL,
    occurrence_count   integer NOT NULL,
    first_triggered_at timestamptz NOT NULL,
    last_triggered_at  timestamptz NOT NULL,
    acknowledged_at    timestamptz NULL,
    acknowledged_by    jsonb NULL,
    resolved_at        timestamptz NULL,
    resolved_by        jsonb NULL,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL
);

-- One open alert for each key. The trigger statement uses this index.
CREATE UNIQUE INDEX alerts_open_key ON alerts (origin_key, dedup_key) WHERE status <> 'resolved';
CREATE INDEX alerts_first_triggered ON alerts (first_triggered_at DESC, id DESC);
CREATE INDEX alerts_status_severity ON alerts (status, severity);
CREATE INDEX alerts_resolved_at ON alerts (resolved_at);

-- The kind column has no check constraint, because a later release adds kinds.
CREATE TABLE alert_activities (
    id               uuid PRIMARY KEY,
    alert_id         uuid NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    kind             text NOT NULL,
    at               timestamptz NOT NULL,
    actor            jsonb NULL,
    occurrence_count integer NOT NULL
);

CREATE INDEX alert_activities_alert ON alert_activities (alert_id, at, id);
