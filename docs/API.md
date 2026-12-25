# Service API

| Document control | Value |
| --- | --- |
| Internal document revision | rev.3 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Development candidate; not deployed |

Package `server/api` offers [authenticated ingestion](INGESTION.md) over HTTP. It decides nothing itself. The contract is [`server/api/openapi.json`](../server/api/openapi.json), also served at `/v1/openapi.json`. Tests fail if the contract and the code differ.

## Operations

| Request | Purpose | Scope |
| --- | --- | --- |
| `POST /v1/changes` | Open a change | `review.change.open` |
| `GET /v1/changes` | List the changes you have a part in | `review.change.read` |
| `GET /v1/change` | Read a change, its epochs and what blocks it | `review.change.read` |
| `POST /v1/decisions` | Approve, request changes or withdraw | `review.decision.write` |
| `POST /v1/checks` | Report a check result | `review.check.write` |
| `POST /v1/observations/revision`, `/status`, `/candidate` | Report repository state | `review.change.observe` |
| `GET /v1/rule`, `PUT /v1/rule` | Read or replace a rule | `review.rule.read`, `review.rule.write` |

Send a GoreeCloud Identity access token for `review-api` as a bearer token. Every field is required and unknown fields are refused, so a forgotten value never becomes a default.

## Sending a request again

Choose a random UUID for each new event and keep it until you have an answer. If the connection drops or the answer is 503, send exactly the same request. It is stored once: `201` means now, `200` means earlier.

On `409 stale`, read the change again and let the person decide again. Never resend an old decision with a new epoch.

## Lists

`GET /v1/changes?list=waiting` returns the changes that need something from the caller now. `list=others` returns their other open changes, and `list=closed` the closed ones. Every change the caller has a part in is in exactly one list. No other change is ever shown.

`waiting_for_you` says what is needed:

| Value | Who | When |
| --- | --- | --- |
| `review` | A listed reviewer | More approvals are needed and theirs is not there, or new commits answer their own request for changes |
| `revise` | The author | A person asked for changes on the current commits, a check failed, or the change conflicts |
| `check` | A check service | Its result is missing or too old |
| `observe` | An observer service | There is no merge candidate, or the rule changed |

A draft waits for nobody. A listed agent is asked to review every new set of commits, but its answer never counts as human.

Each entry comes from the verified history and passes the same full check as `GET /v1/change`, so a list never shows a change as ready when it is not. If a history fails verification, its entry has `damaged` set and is never ready. Tell the operator.

Pages hold up to 20 changes, newest activity first. Send `next` as `after` to continue until `next` is empty. A page can be short or empty before the end. A change that is updated while someone reads moves to the top, so start again to see it.

## Refusals

Errors use `application/problem+json` with a stable `code`. They contain no internal detail. The `Request-Id` header matches the server log, which holds no tokens, names, IDs or request content. Fault causes appear only there.

## Rules

A rule says who may do what in one repository and target branch. Administrators are actor IDs in the operator's own configuration, and only a person using an approved client can act as one. The API cannot change that list.

Every version of a rule is kept with who made it and when. Replacing a rule needs the version last read. Any change, even adding a reader, creates a new version. Open changes must then be observed again, and earlier approvals no longer count.

## Limits

- One caller may send 60 requests at once, then 5 a second. Callers are counted by login, not network address, and separately in each server process.
- A request body may hold 64 KiB. At most 64 requests run at once; more get `503`. Each has 20 seconds.
- `GET /livez` says the program runs. `GET /readyz` returns 503 if the database does not answer, or a login check failed in the last minute. Keep both private.

## Run it safely

Use the [server program](SERVER.md), which applies these limits and refuses unsafe configurations. Browser pages on other sites cannot call the API, because it sends no cross-origin permission.

## Not covered yet

- Titles and descriptions. History holds no free text, so a list shows repository and change IDs.
- Enrolling people, erasing details and exporting data over HTTP. The server program has commands for these.
- Notifications and live updates.
- A database administrator can add a rule version directly. The [witness](WITNESS.md) does not watch rules yet.
