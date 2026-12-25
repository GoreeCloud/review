# Implemented features

| Document control | Value |
| --- | --- |
| Internal document revision | rev.12 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T01:38:09Z |
| Status | Development candidate; nothing is released or deployed |

Everything below is on `main` and tested with synthetic data only. See [planned features](PLANNED%20FEATURES.md) for the rest.

| Capability | What works | Evidence | Known limits |
| --- | --- | --- | --- |
| [Policy engine](POLICY-ENGINE.md) | Decides whether an exact revision is ready to merge, from human approvals, objections and trusted checks, and gives every reason when it is not | `review-engine` workflow | Advisory: it does not change anything at a Git provider |
| [Review history](REVIEW-HISTORY.md) | Append-only events per change; a new commit cancels approvals but never someone's request for changes | `review-engine` workflow | None beyond the limits above |
| [Storage](STORAGE.md) | Hash-linked histories in PostgreSQL 18, safe retries, checked migrations, tested dump and restore | `review-storage` workflow | Not deployed |
| [Witness](WITNESS.md) | A command for another machine that reports rewritten, shortened, missing or stale history | `review-storage` workflow | Not deployed; does not watch rules yet |
| [Personal data](PRIVACY.md) | History holds only random actor IDs; names live in a separate table that can be exported and erased | `review-storage` workflow | Retention periods are approved, not enforced |
| [Verified logins](INGESTION.md) | Who did what comes only from a GoreeCloud Identity login; people and agents stay separate | `review-storage` and `review-server` workflows | No running Identity issuer yet |
| [Service API](API.md) | Every operation over HTTP with an OpenAPI contract, versioned rules, administrator controls and request limits | `review-engine` and `review-storage` workflows | Not deployed |
| [Lists of changes](API.md#lists) | Each person sees the changes that need them, their other open changes and closed ones, with what blocks each | All three workflows, including random histories compared with the policy engine | IDs only, no titles; no notifications |
| [Server program](SERVER.md) | Checked configuration, refusal of unsafe states, clean shutdown, operator commands and a minimal container | `review-server` workflow, with PostgreSQL 18.7 and Keycloak 26.8.4 | Not deployed or load tested |
| [License notices](INTEGRATIONS.md#license-notices) | Both programs and the container carry the license of everything inside them; the build stops without one | All three workflows | Not legal advice; only the accepted licenses are recognized |

## Platforms

The tests run on Linux/AMD64 with Go 1.27.5. No other platform is verified. There is no Android app, web interface, published container or release.
