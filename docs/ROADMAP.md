# Roadmap

| Document control | Value |
| --- | --- |
| Internal document revision | rev.10 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-24T19:59:00Z |
| Status | Development candidate |

First source slice: offline revision-bound policy evaluator and synthetic regression tests. Remaining milestones are planned: establish native Android and server contracts; implement revision-bound reviews; implement policy evaluation and audit; test a durable merge queue against disposable repositories; qualify supported provider adapters in shadow mode; add web and scoped automation interfaces; verify migration, backup, accessibility, performance, supply chain and release readiness. No provider cutover or release is approved by this record.

The review domain has a tested event aggregate and a durable transactional PostgreSQL store with migrations and restore verification. A witness command keeps checkpoints outside the database. Personal details are kept out of permanent history and can be erased. Events are accepted only from verified logins. An HTTP API and stored, versioned rules exist. A server program runs them. Next: a list of changes for each person, tamper detection for rules, license notices in the container, then deployment of the service, the store and its witness.
