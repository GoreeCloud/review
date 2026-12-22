-- Erasure is permanent, so it has its own role. Apply as the schema owner after
-- Migrate, then grant this role only to a login used for privacy requests.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'goreecloud_review_privacy') THEN
        CREATE ROLE goreecloud_review_privacy NOLOGIN;
    END IF;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- created by a concurrent run
END $$;

REVOKE ALL ON SCHEMA goreecloud_review FROM PUBLIC;
GRANT USAGE ON SCHEMA goreecloud_review TO goreecloud_review_privacy;
GRANT SELECT ON goreecloud_review.schema_migrations, goreecloud_review.changes, goreecloud_review.events,
    goreecloud_review.actors TO goreecloud_review_privacy;
GRANT UPDATE (issuer, subject, display_name, erased_at) ON goreecloud_review.actors TO goreecloud_review_privacy;
