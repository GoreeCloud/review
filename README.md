# GoreeCloud Review

| Document control | Value |
| --- | --- |
| Internal document revision | rev.9 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T01:00:00Z |
| Status | Development candidate |

**Code review. Governed merges. Independent control.**

Planned open-source, self-hosted engineering governance platform with a native Android client and browser management interface. Review will provide pull requests, revision-aware code review, approval policies, merge authorization, engineering governance, review history and durable merge queues across supported Git providers.

This development candidate has a revision-bound policy evaluator, a review history model, a durable PostgreSQL history store, authenticated ingestion, an HTTP API with a list of changes for each person, a server program and a witness command that detects rewritten history, each tested only with synthetic data. No application, running server, supported operating system, live integration, APK or release is available yet. Repository hosting and branch enforcement remain with the configured Git provider. Review will not bypass protected branches.

- [Roadmap](docs/ROADMAP.md)
- [Implemented features](docs/IMPLEMENTED%20FEATURES.md)
- [Planned features](docs/PLANNED%20FEATURES.md)
- [Integrations and third-party software](docs/INTEGRATIONS.md)
- [Competitive objectives](docs/COMPETITIVE-OBJECTIVES.md)
- [Changelogs](docs/CHANGELOGS.md)

Independent deployments must use their own infrastructure, accounts, configuration, credentials, storage and API keys. Private service access is not granted by the source license. See [how to run the server](docs/SERVER.md); no live service defaults are provided.

License: Apache-2.0; see [LICENSE](LICENSE). Third-party software keeps its own license; see [integrations](docs/INTEGRATIONS.md).
