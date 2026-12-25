# Who may add to review history

| Document control | Value |
| --- | --- |
| Internal document revision | rev.4 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Development candidate; no deployed service or real issuer |

Package `server/ingest` is the only intended way to add events for someone else. The author, reviewer or check producer is always the verified caller. A request can say what was decided, never who decided it.

## Who may do what

The server's own rule for each repository and target branch decides. Being signed in is never enough.

| Operation | Exact scope | Allowed caller |
| --- | --- | --- |
| Open a change | `review.change.open` | A listed author; person or agent |
| Report commits, status or a merge candidate | `review.change.observe` | A listed observer service |
| Record a check result | `review.check.write` | The one service that the policy trusts for that check |
| Record a decision | `review.decision.write` | A listed reviewer |
| Read or list changes | `review.change.read` | Anyone with a part in them, or a listed reader |
| Read or replace a rule | `review.rule.read`, `review.rule.write` | An administrator from the operator's configuration |

A human decision also needs a person's login from a client that only people operate. An agent using someone's login through another client is refused. An agent listed as a reviewer is always recorded as an agent and never satisfies the human requirement.

People and services must be enrolled first with `RegisterActor`. Someone with a valid login who was never enrolled is refused, and nothing about them is stored. People with a part in a change can see the display names of the others. A caller with no part in a change gets the same answer as if it did not exist.

## Evidence stays tied to what was seen

`View` returns epochs. New evidence must carry the epoch and commit that the caller actually looked at. After a new commit, status or policy, older evidence is refused as stale, even if the commit later returns to what it was. When a policy changes, the observer must report the revision again before new decisions count.

Each request carries a random UUID. Sending the same request again returns the original receipt and changes nothing. Using the UUID for anything else is refused.

## Logins

`integrations/goreecloud/identity` connects this to GoreeCloud Identity. It is a separate module and adds no token rules. A service that forwards calls for others is never accepted as a caller. Identity owns the [access-token profile](https://github.com/GoreeCloud/identity/blob/main/docs/SERVICE-ACCESS-TOKENS.md), and the shared Go verifier, pinned to an exact commit. Review's audience is `review-api`. Every login is checked live, so signing out or disabling an account stops new requests at once. If Identity cannot be reached, requests are refused.

## Limits

- A login can be used more than once until it expires, at most about five minutes. A captured request changes nothing when repeated, but a stolen login can make new requests until it is revoked. Logins bound to one device are not supported by the profile yet.
- The server cannot tell whether a person or software is operating a person's approved client. List only clients that ask the person to confirm each decision.
- Decisions do not ask the person to sign in again.
- Reported commits and candidates are not compared with the repository here. Whatever performs a merge must do that.
- Rules are stored with every version. There is no editor yet; see the [service API](API.md).
- The scopes are proposed. The founder approves them when `review-api` is registered with Identity.
- Some tests use a stand-in for Identity that signs real tokens. The [server program's](SERVER.md) tests use a real engine.
