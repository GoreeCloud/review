-- Who may do what in each repository and target branch. Rules are never edited:
-- every change is a new version that records who made it. Documents hold random
-- actor IDs only, like review events.

CREATE TABLE goreecloud_review.rules (
    repository       text        NOT NULL CHECK (octet_length(repository) BETWEEN 1 AND 200),
    target           text        NOT NULL CHECK (octet_length(target) BETWEEN 1 AND 200),
    version          bigint      NOT NULL CHECK (version >= 1),
    previous_version bigint      GENERATED ALWAYS AS (NULLIF(version - 1, 0)) STORED,
    document         bytea       NOT NULL CHECK (octet_length(document) BETWEEN 1 AND 65536),
    changed_by       text        NOT NULL REFERENCES goreecloud_review.actors,
    changed_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repository, target, version),
    -- Versions have no gaps.
    FOREIGN KEY (repository, target, previous_version) REFERENCES goreecloud_review.rules (repository, target, version)
);

CREATE TRIGGER rules_append_only BEFORE UPDATE OR DELETE ON goreecloud_review.rules
    FOR EACH ROW EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
CREATE TRIGGER rules_no_truncate BEFORE TRUNCATE ON goreecloud_review.rules
    FOR EACH STATEMENT EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
