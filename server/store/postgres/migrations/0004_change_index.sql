-- Finds changes for a person's list without reading every history. Everything
-- here is derived from the events and can be rebuilt from them. It only selects
-- candidates: what a person is shown always comes from the verified history.

CREATE TABLE goreecloud_review.change_index (
    repository text        NOT NULL,
    change     text        NOT NULL,
    version    bigint      NOT NULL,
    target     text        NOT NULL CHECK (octet_length(target) BETWEEN 1 AND 200),
    open       boolean     NOT NULL,
    updated_at timestamptz NOT NULL,
    -- The state after that version. NULL means it must be read from the history.
    snapshot   bytea       CHECK (octet_length(snapshot) BETWEEN 1 AND 65536),
    PRIMARY KEY (repository, change),
    UNIQUE (repository, change, version),
    FOREIGN KEY (repository, change) REFERENCES goreecloud_review.changes
);

CREATE INDEX change_index_recent ON goreecloud_review.change_index
    (repository, target, open, updated_at DESC, change DESC);

INSERT INTO goreecloud_review.change_index (repository, change, version, target, open, updated_at)
SELECT c.repository, c.change, c.version, latest.p -> 'revision' ->> 'target', (status.p ->> 'open')::boolean, (latest.p ->> 'at')::timestamptz
FROM goreecloud_review.changes c
JOIN LATERAL (
    SELECT convert_from(e.payload, 'UTF8')::jsonb AS p FROM goreecloud_review.events e
    WHERE e.repository = c.repository AND e.change = c.change AND e.sequence = c.version
) latest ON true
JOIN LATERAL (
    SELECT convert_from(e.payload, 'UTF8')::jsonb AS p FROM goreecloud_review.events e
    WHERE e.repository = c.repository AND e.change = c.change
        AND convert_from(e.payload, 'UTF8')::jsonb ->> 'kind' IN ('created', 'status_changed')
    ORDER BY e.sequence DESC LIMIT 1
) status ON true;

-- No history can move forward without its index entry, so an entry can never be
-- missing or out of date, even if an older program is still running.
ALTER TABLE goreecloud_review.changes
    ADD FOREIGN KEY (repository, change, version)
    REFERENCES goreecloud_review.change_index (repository, change, version)
    DEFERRABLE INITIALLY DEFERRED;
