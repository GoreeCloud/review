# Review repository engineering guidance

| Document control | Value |
| --- | --- |
| Internal document revision | rev.2 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-22T11:37:26Z |
| Status | Development guidance |

Review is an independent engineering governance product. The offline policy engine in server/policies is not a provider authorization mechanism. Never add live writes or trust client-asserted identities, evidence or approvals. Preserve protected branches, least privilege, human/agent separation, revision binding and fail-closed behavior. Use only synthetic fixtures in tests. No private endpoints or credentials in this public repository.

Never edit a released file in server/store/postgres/migrations or change record format 1; add a new migration or format. Storage changes must pass the integration module in server/store/postgres/integration against a disposable PostgreSQL server; see docs/STORAGE.md.

Use gofmt, go vet ./..., go test -count=1 -race -cover ./..., and go build ./... with the pinned Go version from the workflow. New changes require a reviewable PR with exact-revision checks, relevant positive and negative tests, updated documentation, dependency provenance and review. No release or deployment is implied. See docs/FEATURES.md and docs/ROADMAP.md for scope.
