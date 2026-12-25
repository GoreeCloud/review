# Personal data in review history

| Document control | Value |
| --- | --- |
| Internal document revision | rev.5 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Development candidate; retention periods approved, not enforced |

Review history can never be edited, so it must not contain personal details. Events name people and agents only by a random actor ID. Names and account details live in one separate table, where they can be erased without breaking the history.

## What is stored where

| Data | Place | Can be erased |
| --- | --- | --- |
| Random actor ID, decisions, times, commit IDs | Permanent history and the witness log (no actor IDs in the log) | No |
| Random actor IDs in rules, and who changed a rule | Permanent rule versions | No |
| A copy of each change's current state, with random actor IDs | The index behind the lists; rebuilt from history | No |
| Account issuer, account subject, display name | `goreecloud_review.actors` | Yes |

The store refuses an event whose author, reviewer or check producer is not a registered actor ID, so a name or email address in those fields cannot enter history.

## Rules for callers

The store cannot recognize personal details in other fields. Callers must keep them out:

- Use random or numeric IDs for events, repositories and changes, not titles or account names.
- Avoid branch names that contain a person's name. Target branches are stored permanently.
- Name checks after what they test, not after people.
- Comments and other free text must never be added to events. Store them separately with their own erasure.

## Erase a person

1. Remove them from every review policy that lists them. An erased reviewer's unanswered request for changes keeps blocking until a later policy version drops them.
2. Using the privacy login, run `gc-review-server erase`. The service role cannot do this. It cannot be undone.
3. Run `VACUUM goreecloud_review.actors`, because PostgreSQL keeps old row versions until then.
4. Save the output of `gc-review-server erased` outside the database, for example beside the witness log.
5. Report the erasure as **pending in backups** until every backup and archived write-ahead log from before it has expired. Only then is it complete.

After restoring any backup, run `gc-review-server erase -again LIST` before people use the system.

What remains is a random ID with a pattern of activity. Someone who already knows who did what, such as a colleague or a Git commit author, could still recognize it. Erasure here does not change the Git provider's own records.

If the person returns, they get a new ID with no link to the old one. The new ID has no standing until a policy lists it. Before adding it, check that they did not author open changes under the old ID, because the independence rule cannot see the connection.

## Give a person their data

`gc-review-server export` prints their stored details and every event that names their ID. Do this before erasure; afterwards the two cannot be connected.

## Retention

The founder approved these periods on December 22, 2026. Nothing enforces them yet.

| Data | Period |
| --- | --- |
| Review history | Kept while its repository is governed by Review; no automatic deletion |
| Account details and display name | While the person has access; erased within 30 days after access ends or on request |
| Backups and archived logs that contain erased details | At most 90 days |
| Witness log | As long as the history it covers |

Deleting a whole history is not supported. It would need a recorded decision and a matching change in the witness, which otherwise reports the history as missing.
