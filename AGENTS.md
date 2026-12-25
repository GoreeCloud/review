# Review repository engineering guidance

| Document control | Value |
| --- | --- |
| Internal document revision | rev.10 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T01:38:09Z |
| Status | Development guidance |

Review is an independent engineering governance product. The offline policy engine in server/policies is not a provider authorization mechanism. Never add live writes or trust client-asserted identities, evidence or approvals. Preserve protected branches, least privilege, human/agent separation, revision binding and fail-closed behavior. Use only synthetic fixtures in tests. No private endpoints or credentials in this public repository.

Never edit a released file in server/store/postgres/migrations or change record format 1 or witness log format 1; add a new migration or format. Storage, witness and login changes must pass the modules in server/store/postgres/integration, tools/witness and integrations/goreecloud/identity against a disposable PostgreSQL server; see docs/STORAGE.md. Keep the product module free of external dependencies. Add events for others only through server/ingest. Change server/api/openapi.json together with server/api. Treat server/store/postgres change_index as a hint: never show anything from it without loading the verified history, and raise indexFormat if policies.Snapshot changes. Server changes must pass tools/test-server.sh. After changing a dependency or Go, run tools/notices for both programs; never add a license to its accepted list without the founder's agreement. Never add names, account details or free text to review events; see docs/PRIVACY.md.

Use gofmt, go vet ./..., go test -count=1 -race -cover ./..., and go build ./... with the pinned Go version from the workflow. New changes require a reviewable PR with exact-revision checks, relevant positive and negative tests, updated documentation, dependency provenance and review. No release or deployment is implied. Update the affected files among docs/CHANGELOGS.md, docs/IMPLEMENTED FEATURES.md, docs/PLANNED FEATURES.md, docs/ROADMAP.md, docs/COMPETITIVE-OBJECTIVES.md and docs/INTEGRATIONS.md in the same PR; keep these exact names.
