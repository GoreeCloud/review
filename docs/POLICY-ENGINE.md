# Offline policy evaluator

| Document control | Value |
| --- | --- |
| Internal document revision | rev.5 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Development candidate |

The first implementation slice evaluates a trusted latest-state snapshot, a resolved policy, and a trusted clock. It matches the repository, change, target ref, full source/base object IDs and policy version. A successful check additionally matches the integrated candidate object ID and configured producer. Human approvals are independent of the author, counted once, and time bounded; agent approval cannot satisfy the quorum. A human request for changes blocks until that same reviewer supersedes or revokes it, including after new revisions, policy versions and evidence expiry; another person's approval does not clear it. A reviewer removed from the policy under a later policy version no longer blocks. Missing, failed, stale, future, ambiguous or unknown check evidence denies readiness. Deterministically sorted reasons explain denial. A change without a merge candidate yet is denied with `merge_candidate_missing` beside its other reasons.

This package is intentionally not a credential, signature, authentication, policy inheritance, persistence or provider client. The caller must establish a complete, coherent latest-state projection from a trusted store, enforce membership and Identity, and resolve policies under authority. The package cannot prove that the candidate was generated from the stated head and base or that supplied evidence is authentic. A ready result never permits a Git operation, and cannot be replayed as a grant. Live queue admission requires a transactionally fresh snapshot, independent candidate provenance and protected provider enforcement; no live routes or merge executor exist. Zero human quorum or empty required checks is intentionally unsupported by this conservative first slice.

Only the Go standard library is used. No network, disk, credential, external code or live repository operations occur inside the evaluator. Tests use synthetic identities, object IDs, times and policy snapshots.

The review history package supplies an offline projection, not trusted ingress. Revision and status transitions clear prior approvals and checks but retain unanswered requests for changes; candidate changes clear checks. Optimistic event-version checks are local to one process. [Durable storage](STORAGE.md) adds cross-process version checks and integrity verification, not authenticity; no provider authorization is granted.
