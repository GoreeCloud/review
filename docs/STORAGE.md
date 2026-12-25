# Durable review storage

| Document control | Value |
| --- | --- |
| Internal document revision | rev.7 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Development candidate; not deployed |

`server/store/postgres` keeps each change's review history in PostgreSQL. It uses only Go's `database/sql`; the program that opens the pool chooses and pins the driver. The [server program](SERVER.md) uses it. It is not deployed.

## Guarantees

- **Exact-version writes.** An event is stored only at its expected version. Writers of one change are serialized by a row lock, across any number of processes. Losers receive `ErrConflict` and must reload and decide again.
- **Safe retries.** If a commit is not confirmed, `Append` returns `ErrOutcomeUnknown`. Send the identical event again: it is stored once and reported as `AlreadyRecorded`. A changed event is refused.
- **Verified reads.** Every load and every append checks the whole history: order, digests, canonical encoding, event identifiers, head position and the review rules themselves. Damage returns `ErrIntegrity` and stops further writes to that change. Do not repair it by deleting records.
- **Versioned rules.** Every version of a rule is kept with who made it. A damaged rule stops its target; nothing falls back to a default.
- **An index that cannot fall behind.** Lists find changes through an index that is written in the same transaction as each event. The database refuses an event without its index entry. The index only selects; what people see is read from the verified history.
- **Append-only.** Triggers refuse updates, deletes and truncation. Constraints recompute each digest and require each event to name the one stored before it.
- **Durable acknowledgement.** Each append sets `synchronous_commit` on, whatever the server default.

## Limits

- A database administrator could change the index and so hide a change from a list. Opening the change still works, and `gc-review-server reindex` corrects the index and reports damaged histories.

- The store does not authenticate actors or evidence. [Package ingest](INGESTION.md) does that first; do not call `Append` directly for someone else.
- Inside the database, an administrator can disable triggers and rewrite a complete, valid-looking history or cut its newest events. The [witness](WITNESS.md) keeps checkpoints on another machine to reveal this; without it running, such a rewrite goes unnoticed.
- An append rereads the full history, up to 10,000 events. One append at 9,999 events took about 0.3 seconds on a development server; this is one measurement, not a benchmark.
- Events are permanent. They may name people only by a registered random actor ID; see [personal data](PRIVACY.md) for erasure, other fields and retention.

## Set up

1. As the schema owner, run `gc-review-server migrate`, which calls `postgres.Migrate` and `postgres.GrantRoles`. Applied migrations are recorded with SHA-256 checksums. A changed, missing or newer migration is refused. Never edit a released migration; add the next number.
   Stop older server programs first. After migration 0004 they cannot store events, because they do not write the index.
2. Grant `goreecloud_review_service` to the service's own login role. The service must not own the schema.
3. In the service, call `postgres.New`. It fails unless the schema matches the build exactly.

## Back up and restore

`pg_dump` and `psql` restore the schema, history and protections; roles are cluster-wide, so create the roles the backup refers to before restoring to a new server. After any restore, run the witness's `verify` command before using the database. It refuses a backup older than the last checkpoint. Then repeat every saved [erasure](PRIVACY.md).

## Rebuild the index

After an upgrade from before migration 0004, run `gc-review-server reindex` once. Lists are correct without it, but slower. It verifies every history, corrects entries that differ, and is safe to run beside the service.

In one test on a development server, reading 200 entries among one million changes took about 21 milliseconds the first time. Verifying the histories shown comes on top of that. This is one measurement, not a benchmark.

## Record format 1

The payload is one JSON object with fixed field order, UTC timestamps and no optional fields. Only that exact form is accepted. Its digest is SHA-256 over the text `goreecloud-review/event/v1`, a zero byte, the previous 32-byte digest (zeros for the first event) and the payload. Any format change needs a new format number.

## Tests

Integration tests need a disposable PostgreSQL server and fail, rather than skip, without one. They create and drop databases, so never point them at real data. They, the witness command and the Identity connection are separate Go modules so the driver (`github.com/jackc/pgx/v5`, MIT) stays out of the product's dependencies. `.github/workflows/storage.yml` shows the exact setup.
