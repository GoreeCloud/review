# GoreeCloud Review

| Document control | Value |
| --- | --- |
| Internal document revision | rev.7 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-22T18:07:15Z |
| Status | Development candidate |

**Code review. Governed merges. Independent control.**

Planned open-source, self-hosted engineering governance platform with a native Android client and browser management interface. Review will provide pull requests, revision-aware code review, approval policies, merge authorization, engineering governance, review history and durable merge queues across supported Git providers.

This development candidate has a revision-bound policy evaluator, a review history model, a durable PostgreSQL history store, authenticated ingestion, an HTTP API, a server program and a witness command that detects rewritten history, each tested only with synthetic data. No application, running server, supported operating system, live integration, APK or release is available yet. Repository hosting and branch enforcement remain with the configured Git provider. Review will not bypass protected branches.

- [Roadmap](docs/ROADMAP.md)
- [Features](docs/FEATURES.md)
- [Objectives](docs/OBJECTIVES.md)

Independent deployments must use their own infrastructure, accounts, configuration, credentials, storage and API keys. Private service access is not granted by the source license. Installation instructions will accompany verified implementation; no live service defaults are provided.

License: Apache-2.0; see [LICENSE](LICENSE). Third-party components will require separate provenance and compatibility checks.
