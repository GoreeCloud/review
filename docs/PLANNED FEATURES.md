# Planned features

| Document control | Value |
| --- | --- |
| Internal document revision | rev.1 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-24T19:59:00Z |
| Status | Plans only; nothing here works yet |

See [implemented features](IMPLEMENTED%20FEATURES.md) for what exists and the [roadmap](ROADMAP.md) for the order.

## Next

| Feature | Depends on | Done when |
| --- | --- | --- |
| A list of the changes each person can act on | Nothing | It shows only changes the person may see, in pages, with a contract test |
| Tamper detection for rules | Nothing | The witness reports a rule that was changed or removed outside Review |
| Enforced retention periods | A deployment | Expired personal details are erased on schedule, and history still verifies |
| License notices in the container | Nothing | The container carries the notice of every library inside it |

## Later

| Feature | Depends on | Done when |
| --- | --- | --- |
| Connection to a running GoreeCloud Identity | An Identity issuer | Real accounts sign in with least-privilege scopes |
| Native Android app | The list of changes, Identity | A full review can be done on a phone, with accessibility tests |
| Web interface | The list of changes, Identity | It uses GoreeCloud UI and passes accessibility tests |
| Unified and side-by-side diffs, inline threads, revision comparison | A provider connection | Threads follow code across revisions and are marked when outdated |
| Git provider connections | Provider credentials with least privilege | Each runs beside the provider's own controls first and never bypasses a protected branch |
| Merge authorization and merge queues | A provider connection | No unauthorized merge happens under concurrent changes, failure or restart |
| Export and import of whole reviews | Nothing | A round trip keeps every decision and its evidence |
| Command-line, MCP and webhook access | Identity | Each uses its own scoped, revocable credentials |
| Metrics and automatic certificate reload | A deployment | An operator can see health and replace a certificate without a restart |

Offline use covers reading and drafting only. Merging always needs a live server decision. AI review is optional and can never count as a human approval.
