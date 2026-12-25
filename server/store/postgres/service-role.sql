-- Least privilege for the running service. Apply as the schema owner after
-- Migrate, then grant this role to the service's own login role. The service
-- must not own the schema: an owner could disable the append-only triggers.
-- Apply this file again after every migration; repeating it is safe.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'goreecloud_review_service') THEN
        CREATE ROLE goreecloud_review_service NOLOGIN;
    END IF;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- created by a concurrent run
END $$;

REVOKE ALL ON SCHEMA goreecloud_review FROM PUBLIC;
GRANT USAGE ON SCHEMA goreecloud_review TO goreecloud_review_service;
GRANT SELECT ON goreecloud_review.schema_migrations, goreecloud_review.changes, goreecloud_review.events
    TO goreecloud_review_service;
GRANT INSERT ON goreecloud_review.changes TO goreecloud_review_service;
GRANT UPDATE (version, head_digest) ON goreecloud_review.changes TO goreecloud_review_service;
GRANT INSERT (repository, change, sequence, event_id, payload, previous_digest, digest)
    ON goreecloud_review.events TO goreecloud_review_service;
-- The service registers and renames actors. It cannot erase or relink them.
GRANT SELECT ON goreecloud_review.actors TO goreecloud_review_service;
GRANT INSERT (actor_id, issuer, subject, display_name) ON goreecloud_review.actors TO goreecloud_review_service;
GRANT UPDATE (display_name) ON goreecloud_review.actors TO goreecloud_review_service;
-- Rules are added, never changed. The service itself verifies that the person
-- adding one is an administrator.
GRANT SELECT ON goreecloud_review.rules TO goreecloud_review_service;
GRANT INSERT (repository, target, version, document, changed_by) ON goreecloud_review.rules TO goreecloud_review_service;
-- The index of changes is derived from the history, so the service may rewrite
-- it. It cannot remove an entry.
GRANT SELECT, INSERT ON goreecloud_review.change_index TO goreecloud_review_service;
GRANT UPDATE (version, target, open, updated_at, snapshot) ON goreecloud_review.change_index TO goreecloud_review_service;
