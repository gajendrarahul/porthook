-- The body comes last, so that reading other columns does not load it.
CREATE TABLE requests (
    id              TEXT    NOT NULL PRIMARY KEY,
    received_at     INTEGER NOT NULL, -- nanoseconds since 1970
    size            INTEGER NOT NULL, -- of the body
    method          TEXT    NOT NULL,
    host            TEXT    NOT NULL,
    target          TEXT    NOT NULL, -- path and query, as sent
    content_type    TEXT    NOT NULL,
    proto           TEXT    NOT NULL,
    remote_addr     TEXT    NOT NULL,
    headers         TEXT    NOT NULL, -- JSON: name to list of values
    dropped_headers TEXT    NOT NULL, -- JSON: list of names
    body            BLOB    NOT NULL
) STRICT;

CREATE INDEX requests_by_time ON requests (received_at, size);

CREATE TRIGGER requests_are_immutable BEFORE UPDATE ON requests
BEGIN
    SELECT raise(ABORT, 'captured requests cannot be changed');
END;
