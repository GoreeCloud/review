# Roadmap

| Document control | Value |
| --- | --- |
| Internal document revision | rev.7 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-22T12:30:04Z |
| Status | Development candidate |

First source slice: offline revision-bound policy evaluator and synthetic regression tests. Remaining milestones are planned: establish native Android and server contracts; implement revision-bound reviews; implement policy evaluation and audit; test a durable merge queue against disposable repositories; qualify supported provider adapters in shadow mode; add web and scoped automation interfaces; verify migration, backup, accessibility, performance, supply chain and release readiness. No provider cutover or release is approved by this record.

The review domain has a tested event aggregate and a durable transactional PostgreSQL store with migrations and restore verification. A witness command keeps checkpoints outside the database. Personal details are kept out of permanent history and can be erased. Events are accepted only from verified logins. Next: an authenticated service API with stored rules, then deployment of the service, the store and its witness.
