# Changelogs

| Document control | Value |
| --- | --- |
| Internal document revision | rev.3 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T01:38:09Z |
| Status | Development candidate; no version has been released |

## Unreleased

### 2026-12-24

- **Added:** both programs and the container carry the license notices of everything inside them, and the `licenses` command prints them.
- **Added:** lists of changes for each person, `GET /v1/changes`, and the `reindex` command.
- **Changed:** a change without a merge candidate reports `merge_candidate_missing` and its other blockers, instead of only `invalid_snapshot`.
- **Upgrade note:** migration 0004 adds the index behind the lists. Stop older server programs before migrating, then run `reindex` once.
- **Added:** the server program, its container and operator commands ([#7](https://github.com/GoreeCloud/review/pull/7)).
- **Changed:** Review uses the login check that GoreeCloud Identity owns.
- **Changed:** the documents in `docs/` use GoreeCloud's required names. `FEATURES.md` became `IMPLEMENTED FEATURES.md` and `PLANNED FEATURES.md`, and `OBJECTIVES.md` became `COMPETITIVE-OBJECTIVES.md`.

### 2026-12-22

- **Security:** pushing a commit no longer discards a reviewer's request for changes. Before this, another reviewer's approval could make the change ready ([#2](https://github.com/GoreeCloud/review/pull/2)).
- **Added:** the policy engine and review history ([#1](https://github.com/GoreeCloud/review/pull/1)), durable PostgreSQL storage ([#2](https://github.com/GoreeCloud/review/pull/2)), the history witness ([#3](https://github.com/GoreeCloud/review/pull/3)), erasable personal data ([#4](https://github.com/GoreeCloud/review/pull/4)), verified logins ([#5](https://github.com/GoreeCloud/review/pull/5)) and the HTTP API with versioned rules ([#6](https://github.com/GoreeCloud/review/pull/6)).
- **Upgrade note:** migrations 0002 and 0003 each need the service role applied again. `gc-review-server migrate` does this.

### 2026-12-13

- **Added:** the repository, its license and its first planning documents.
