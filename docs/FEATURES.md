# Features

| Document control | Value |
| --- | --- |
| Internal document revision | rev.3 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-13T23:30:48Z |
| Status | Development candidate |

## Implemented

Development candidate: offline policy evaluator with repository/change/ref/source/base/policy matching, independent human quorum, check producer and integrated candidate matching, expiry and deterministic denial reasons. Synthetic tests only; no live authority. See [policy engine](POLICY-ENGINE.md).

## Planned

Pull requests and draft changes; unified and side-by-side diff views; inline threads and revision history; independent review requirements and versioned policy evaluation; exact-revision merge authorization; durable, serialized merge queues; tamper-evident decision history; export and recovery; native Android and accessible browser interface; scoped provider and machine interfaces. Offline reading/drafting only; merge actions require live server authorization. Optional AI cannot satisfy human-only approval requirements.

Offline review history candidate: append-only in-memory events, validated ordered replay, optimistic version checks, latest review/check projections, defensive copies and invalidation on revision/status/candidate changes. No durable database or authenticated ingress yet.
