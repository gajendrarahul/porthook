CREATE TABLE replays (
    id                 TEXT    NOT NULL PRIMARY KEY,
    request_id         TEXT    NOT NULL REFERENCES requests (id) ON DELETE CASCADE,
    started_at         INTEGER NOT NULL, -- nanoseconds since 1970
    duration           INTEGER NOT NULL, -- nanoseconds
    url                TEXT    NOT NULL, -- with secrets hidden
    signature          TEXT    NOT NULL,
    overridden_headers TEXT    NOT NULL, -- JSON: list of names
    status             INTEGER NOT NULL, -- 0 if there was no response
    error              TEXT    NOT NULL,
    truncated          INTEGER NOT NULL,
    headers            TEXT    NOT NULL, -- JSON: name to list of values, with secrets hidden
    body               BLOB    NOT NULL
) STRICT;

CREATE INDEX replays_by_request ON replays (request_id, started_at);
