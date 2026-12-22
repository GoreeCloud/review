-- People and agents behind the random actor IDs used in review events. Events
-- can never be edited, so personal details live only here, where they can be
-- erased. An erased row stays as proof of erasure and keeps its ID from reuse.

CREATE TABLE goreecloud_review.actors (
    actor_id     text        PRIMARY KEY CHECK (actor_id ~ '^actor-[a-z2-7]{26}$'),
    issuer       text        CHECK (octet_length(issuer) BETWEEN 1 AND 500),
    subject      text        CHECK (octet_length(subject) BETWEEN 1 AND 500),
    display_name text        CHECK (octet_length(display_name) BETWEEN 1 AND 200),
    erased_at    timestamptz,
    UNIQUE (issuer, subject),
    CHECK (CASE WHEN erased_at IS NULL
        THEN issuer IS NOT NULL AND subject IS NOT NULL AND display_name IS NOT NULL
        ELSE issuer IS NULL AND subject IS NULL AND display_name IS NULL END)
);

CREATE FUNCTION goreecloud_review.guard_actor() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF NEW.actor_id <> OLD.actor_id OR OLD.erased_at IS NOT NULL
        OR NEW.erased_at IS NULL AND (NEW.issuer <> OLD.issuer OR NEW.subject <> OLD.subject) THEN
        RAISE EXCEPTION 'an actor can only be renamed or erased' USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER actors_guard BEFORE UPDATE ON goreecloud_review.actors
    FOR EACH ROW EXECUTE FUNCTION goreecloud_review.guard_actor();
CREATE TRIGGER actors_no_delete BEFORE DELETE ON goreecloud_review.actors
    FOR EACH ROW EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
CREATE TRIGGER actors_no_truncate BEFORE TRUNCATE ON goreecloud_review.actors
    FOR EACH STATEMENT EXECUTE FUNCTION goreecloud_review.refuse_rewrite();
