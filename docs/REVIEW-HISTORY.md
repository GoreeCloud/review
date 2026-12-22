# Review history aggregate

| Document control | Value |
| --- | --- |
| Internal document revision | rev.4 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-22T11:37:26Z |
| Status | Development candidate |

A single-change in-memory aggregate records creation, revision, status, candidate, review and check events in append order. Each accepted event has a unique ID and exact expected version; a local mutex serializes writers. A replay validates sequence and kind-specific payloads and rejects malformed history. The latest-state snapshot is a defensive copy; it is advisory, not a merge capability. A revision change (including a return to an earlier head) invalidates all prior approvals and checks, a candidate change invalidates checks, and a status change invalidates approvals and checks. A request for changes is retained, bound to the revision it was made on, until its reviewer answers it; otherwise an author could discard an objection with any push. Policy versions cannot decrease. Limits: 10,000 events and 1,000 current review/check identities each. A full event stream must come from trusted storage, not the client. Actor membership, identity, timestamp authenticity and candidate provenance are not established by this package; the separate [PostgreSQL store](STORAGE.md) adds durability, database-level compare-and-set and restore verification. Audit retention and authorization remain future work. No live API or Git operation is exposed.

Review and check observations must carry their original evidence epoch; the atomic Context method returns the applicable epochs and version. Revision/status changes advance both epochs; candidate changes advance only the check epoch. Delayed observations cannot be relabeled when retried. Missing or mismatched epochs fail closed, including old-format replay. No deployed data needs migration at this development stage. Ingestion must still authenticate provenance and bind the epoch at observation time; an epoch is not an authorization token.
