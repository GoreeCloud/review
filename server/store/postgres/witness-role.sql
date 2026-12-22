-- Read-only access for a history witness on another machine. Apply as the
-- schema owner after Migrate, then grant this role to the witness's login role.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'goreecloud_review_witness') THEN
        CREATE ROLE goreecloud_review_witness NOLOGIN;
    END IF;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- created by a concurrent run
END $$;

REVOKE ALL ON SCHEMA goreecloud_review FROM PUBLIC;
GRANT USAGE ON SCHEMA goreecloud_review TO goreecloud_review_witness;
GRANT SELECT ON goreecloud_review.schema_migrations, goreecloud_review.changes, goreecloud_review.events
    TO goreecloud_review_witness;
-- Deliberately no access to goreecloud_review.actors: the witness needs only
-- random actor IDs, so names never leave the database host.
