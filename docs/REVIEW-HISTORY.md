# Review history aggregate

| Document control | Value |
| --- | --- |
| Internal document revision | rev.1 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-13T23:30:48Z |
| Status | Development candidate |

A single-change in-memory aggregate records creation, revision, status, candidate, review and check events in append order. Each accepted event has a unique ID and exact expected version; a local mutex serializes writers. A replay validates sequence and kind-specific payloads and rejects malformed history. The latest-state snapshot is a defensive copy; it is advisory, not a merge capability. A revision change (including a return to an earlier head) invalidates all prior evidence, a candidate change invalidates checks, and a status change invalidates evidence. Policy versions cannot decrease. Limits: 10,000 events and 1,000 current review/check identities each. A full event stream must come from trusted storage, not the client. Actor membership, identity, timestamp authenticity and candidate provenance are not established by this package; durable storage, database-level compare-and-set, audit retention, recovery, and authorization remain future work. No live API or Git operation is exposed.
