# Features

| Document control | Value |
| --- | --- |
| Internal document revision | rev.5 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-22T11:51:12Z |
| Status | Development candidate |

## Implemented

Development candidate: offline policy evaluator with repository/change/ref/source/base/policy matching, independent human quorum, check producer and integrated candidate matching, expiry and deterministic denial reasons. Synthetic tests only; no live authority. See [policy engine](POLICY-ENGINE.md).

## Planned

Pull requests and draft changes; unified and side-by-side diff views; inline threads and revision history; independent review requirements and versioned policy evaluation; exact-revision merge authorization; durable, serialized merge queues; tamper-evident decision history; export and recovery; native Android and accessible browser interface; scoped provider and machine interfaces. Offline reading/drafting only; merge actions require live server authorization. Optional AI cannot satisfy human-only approval requirements.

Offline review history candidate: append-only in-memory events, validated ordered replay, optimistic version checks, latest review/check projections, defensive copies and invalidation on revision/status/candidate changes. Unanswered requests for changes survive new revisions.

Durable storage candidate: append-only, hash-linked PostgreSQL histories with exact-version writes, safe retries, verified loads, external checkpoint comparison, checksummed migrations and tested dump and restore. Not deployed; no authenticated ingress yet. See [storage](STORAGE.md).

History witness candidate: a command for another machine that records verified checkpoints with read-only access, and reports rewritten, shortened, missing or stale-restored history. Not deployed. See [witness](WITNESS.md).
