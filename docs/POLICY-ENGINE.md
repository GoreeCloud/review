# Offline policy evaluator

| Document control | Value |
| --- | --- |
| Internal document revision | rev.2 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-13T23:30:48Z |
| Status | Development candidate |

The first implementation slice evaluates a trusted latest-state snapshot, a resolved policy, and a trusted clock. It matches the repository, change, target ref, full source/base object IDs and policy version. A successful check additionally matches the integrated candidate object ID and configured producer. Human approvals are independent of the author, counted once, and time bounded; agent approval cannot satisfy the quorum. Current human changes-requested blocks until superseded or revoked. Missing, failed, stale, future, ambiguous or unknown check evidence denies readiness. Deterministically sorted reasons explain denial.

This package is intentionally not a credential, signature, authentication, policy inheritance, persistence or provider client. The caller must establish a complete, coherent latest-state projection from a trusted store, enforce membership and Identity, and resolve policies under authority. The package cannot prove that the candidate was generated from the stated head and base or that supplied evidence is authentic. A ready result never permits a Git operation, and cannot be replayed as a grant. Live queue admission requires a transactionally fresh snapshot, independent candidate provenance and protected provider enforcement; no live routes or merge executor exist. Zero human quorum or empty required checks is intentionally unsupported by this conservative first slice.

Only the Go standard library is used. No network, disk, credential, external code or live repository operations occur inside the evaluator. Tests use synthetic identities, object IDs, times and policy snapshots.

The review history package supplies an offline projection, not trusted ingress. Revision transitions clear prior approvals and checks; candidate changes clear checks; status transitions clear evidence. Optimistic event-version checks are local to one process. Persisted replay needs trusted storage and authenticity; no provider authorization is granted.
