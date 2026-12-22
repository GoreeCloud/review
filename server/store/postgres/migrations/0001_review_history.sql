-- Durable, append-only review history. The database repeats the structural
-- rules enforced in Go, so a faulty writer cannot store a broken chain.

CREATE TABLE goreecloud_review.changes (
    repository  text   NOT NULL CHECK (octet_length(repository) BETWEEN 1 AND 200),
    change      text   NOT NULL CHECK (octet_length(change) BETWEEN 1 AND 200),
    version     bigint NOT NULL CHECK (version BETWEEN 1 AND 10000),
    head_digest bytea  NOT NULL CHECK (octet_length(head_digest) = 32),
    PRIMARY KEY (repository, change)
);

CREATE TABLE goreecloud_review.events (
    repository        text        NOT NULL,
    change            text        NOT NULL,
    sequence          bigint      NOT NULL CHECK (sequence BETWEEN 1 AND 10000),
    previous_sequence bigint      GENERATED ALWAYS AS (NULLIF(sequence - 1, 0)) STORED,
    event_id          text        NOT NULL CHECK (octet_length(event_id) BETWEEN 1 AND 200),
    payload           bytea       NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 4096),
    previous_digest   bytea       NOT NULL CHECK (octet_length(previous_digest) = 32),
    digest            bytea       NOT NULL,
    recorded_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repository, change, sequence),
    UNIQUE (repository, change, event_id),
    UNIQUE (repository, change, sequence, digest),
    FOREIGN KEY (repository, change) REFERENCES goreecloud_review.changes,
    -- Every event after the first names the exact digest stored before it.
    FOREIGN KEY (repository, change, previous_sequence, previous_digest)
        REFERENCES goreecloud_review.events (repository, change, sequence, digest),
    CHECK (sequence > 1 OR previous_digest = decode(repeat('00', 32), 'hex')),
    -- 'goreecloud-review/event/v1' and a zero byte, as in reviews.digestDomain.
    CHECK (digest = sha256('\x676f726565636c6f75642d7265766965772f6576656e742f763100'::bytea || previous_digest || payload))
);

-- The head always names a stored event. Deferred because creation inserts the
-- change before its first event.
ALTER TABLE goreecloud_review.changes
    ADD FOREIGN KEY (repository, change, version, head_digest)
    REFERENCES goreecloud_review.events (repository, change, sequence, digest)
    DEFERRABLE INITIALLY DEFERRED;

CREATE FUNCTION goreecloud_review.refuse_rewrite() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    RAISE EXCEPTION 'review history is append-only' USING ERRCODE = 'restrict_violation';
END $$;

CREATE FUNCTION goreecloud_review.advance_head() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF NEW.repository <> OLD.repository OR NEW.change <> OLD.change OR NEW.version <> OLD.version + 1 THEN
        RAISE EXCEPTION 'review history head must advance by one' USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER events_append_only BEFORE UPDATE OR DELETE ON goreecloud_review.events
    FOR EACH ROW EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
CREATE TRIGGER events_no_truncate BEFORE TRUNCATE ON goreecloud_review.events
    FOR EACH STATEMENT EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
CREATE TRIGGER changes_advance BEFORE UPDATE ON goreecloud_review.changes
    FOR EACH ROW EXECUTE FUNCTION goreecloud_review.advance_head();
CREATE TRIGGER changes_no_delete BEFORE DELETE ON goreecloud_review.changes
    FOR EACH ROW EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
CREATE TRIGGER changes_no_truncate BEFORE TRUNCATE ON goreecloud_review.changes
    FOR EACH STATEMENT EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
