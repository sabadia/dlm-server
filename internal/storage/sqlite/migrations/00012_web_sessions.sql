-- Browser sessions of the web UI. The session secret lives only in the
-- browser's cookie; the table keeps its SHA-256 hash, so a copy of the database
-- cannot be used to sign in. Timestamps are INTEGER Unix milliseconds (UTC).

-- +goose Up
CREATE TABLE web_sessions (
    id           TEXT    PRIMARY KEY,
    hash         TEXT    NOT NULL UNIQUE,
    username     TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    user_agent   TEXT    NOT NULL DEFAULT '',
    remote_addr  TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX web_sessions_expires ON web_sessions (expires_at);

-- +goose Down
DROP INDEX web_sessions_expires;
DROP TABLE web_sessions;
