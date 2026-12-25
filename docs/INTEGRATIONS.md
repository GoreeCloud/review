# Integrations

| Document control | Value |
| --- | --- |
| Internal document revision | rev.2 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T01:38:09Z |
| Status | Development candidate; no live integration |

## GoreeCloud

| System | Role in Review | Status |
| --- | --- | --- |
| Identity | Verifies every caller, using the login check that Identity owns | Code complete and tested with Keycloak 26.8.4, the engine release Identity imports; no running issuer |
| UI | Android and web interface | Not started; there is no interface yet |
| Mesh | Scoped events and automation | Not started |
| Open Sync | Drafts, filters and viewed progress; never decisions | Not started |
| Wardveil | Security evidence and monitoring | Not started |
| GoreeShield | Consent, minimization and retention | Not started; Review already keeps names out of its history |
| Database | Storage | Review uses PostgreSQL 18, the engine of GoreeCloud Database |

## Third-party software

The policy, history, rules and API packages have no outside dependencies. The programs around them use:

| Software | Used for | License |
| --- | --- | --- |
| PostgreSQL 18 | Storage, run by the operator | PostgreSQL License |
| pgx 5.13.0, puddle 2.2.3, pgpassfile 1.0.0, pgservicefile | Database connections | MIT |
| go-jose 4.1.9 | Login signatures | Apache-2.0, with copied Go code under BSD-3-Clause |
| golang.org/x/sync 0.22.0, golang.org/x/text 0.41.0 | Libraries that pgx needs | BSD-3-Clause |
| Go 1.27.5 runtime and standard library | Inside every program | BSD-3-Clause |
| Mozilla certificate authority list, from Debian | Inside the container | MPL-2.0 |
| Keycloak 26.8.4 | Tests only | Apache-2.0 |

Exact versions and checksums are in each `go.mod` and `go.sum`.

## License notices

Each program carries the notices of everything linked into it. Print them with `gc-review-server licenses` or `gc-review-witness licenses`. The container also holds them in `/licenses`, with those of its certificate authority list. That list is under MPL-2.0. Debian's notice for it also describes packaging scripts under the GPL, which the container does not contain.

After changing a library or Go itself, run `go run ./tools/notices cmd/gc-review-server` and `go run ./tools/notices tools/witness` from the repository root. Tests and the container build fail if a notice is missing or out of date.

The tool accepts only Apache-2.0, MIT and BSD-3-Clause. It stops at any other license, so that a person checks the terms first. One exception is built in: Go's source contains a BoringSSL license for special builds, which is accepted only while that component is not linked.

## Boundaries

- The server connects only to its database and its Identity issuer. It sends no telemetry.
- It keeps no login tokens, and no names or tokens reach the logs.
- No Git provider is connected. The provider keeps its own branch protection, and Review will not bypass it.
