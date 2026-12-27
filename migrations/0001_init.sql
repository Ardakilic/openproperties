CREATE TABLE IF NOT EXISTS model_state (
    instance           TEXT NOT NULL,
    connection_key     TEXT NOT NULL,
    upstream_id        TEXT NOT NULL,
    owui_id            TEXT NOT NULL,
    observed_json      TEXT NOT NULL DEFAULT '{}',
    managed_json       TEXT NOT NULL DEFAULT '{}',
    pending_json       TEXT,
    status              TEXT NOT NULL DEFAULT 'pending',
    last_seen_at       INTEGER NOT NULL,
    last_checked_at    INTEGER NOT NULL,
    last_verified_at   INTEGER,
    last_error          TEXT,
    PRIMARY KEY (instance, connection_key, upstream_id),
    UNIQUE (instance, owui_id)
);
