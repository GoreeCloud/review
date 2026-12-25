# Review history witness

| Document control | Value |
| --- | --- |
| Internal document revision | rev.4 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T00:59:04Z |
| Status | Development candidate; not deployed |

A database administrator can rewrite review history so that it still looks valid. `gc-review-witness` makes that visible. It runs on another machine, reads the review database with a read-only login, and keeps the newest checkpoint of every history in its own append-only log. Each run proves that today's history still contains what was recorded before.

## What it detects

- History that was rewritten, even if it is now longer than before.
- History that was shortened, or removed entirely.
- An old backup restored as if it were current.
- Damage that the store's own checks find.

A history that fails keeps its old checkpoint and fails on every later run until someone resolves it. Other histories are still checked and recorded.

## What it cannot do

- **Protect events before it has seen them.** Changes made and hidden between two runs leave no trace. Run it often.
- **Judge the first run.** The first checkpoint is accepted as true.
- **Survive an attacker who controls both machines.** Use a different administrator login, and never let the database host write to the witness.
- **Watch the index behind the lists.** It holds nothing that history does not. Run `gc-review-server reindex` to compare the two.
- **Tell who made a change, or repair one.** Keep the evidence and restore from a backup that passes `verify`.

## Set up

1. Run `gc-review-server migrate` as the schema owner, then grant `goreecloud_review_witness` to a login role used only by the witness.
2. On the witness machine, build with `go build -o gc-review-witness .` in `tools/witness`.
3. Put the database URL in a file that only the witness user can read. A remote server must use `sslmode=verify-full`; anything weaker is refused, because an impostor could show a false history.
4. Create the log once: `gc-review-witness init -log FILE`. A missing log is an error in every other command. Never recreate one to clear a failure: that forgets every checkpoint.
5. Run `gc-review-witness run -log FILE -database-url-file FILE` on a schedule, and have monitoring call `gc-review-witness status -log FILE -max-age 2h`.

The witness role cannot read names or accounts, only random actor IDs.

Back up the log. If it is lost, protection restarts from the current state of the database.

## Results

| Exit code | Meaning |
| --- | --- |
| 0 | Every history was confirmed |
| 1 | Not confirmed: an outage, a full disk, an old result or a problem with the log |
| 2 | Wrong usage |
| 3 | Integrity failure: stored history contradicts what was witnessed |

`run` saves its outcome beside the log as `FILE.status.json`. A failed run always replaces an earlier success, so an outage is never shown as protected.

## After a restore

Run `gc-review-witness verify` against the restored database before using it. It records nothing. Exit code 0 means every witnessed history is present and current to its last checkpoint. Events added after that checkpoint may still be missing.

## Log format 1

The file has one JSON object per line. The first line identifies the format. Each later line holds a repository, change, version, digest, time and the SHA-256 of the line before it. This chain shows accidental damage; it does not stop someone who controls the witness machine. If a write is interrupted, the unfinished last line is dropped on the next run.
