// Package postgres stores review histories durably in PostgreSQL.
//
// It uses only database/sql; the program that opens the pool chooses and pins
// the driver. The store authenticates nobody: callers must establish actor
// identity and evidence provenance before Append, exactly as for package reviews.
// A stored history is evidence for a decision, never a merge capability.
package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
)

var (
	ErrNotFound = errors.New("review history not found")
	// ErrOutcomeUnknown means the commit was sent but not confirmed. Retry the
	// identical event: Append recognizes it if it was stored.
	ErrOutcomeUnknown = errors.New("append outcome unknown")
)

// Store is safe for concurrent use by any number of processes.
type Store struct{ db *sql.DB }

// Result describes a stored event.
type Result struct {
	Head reviews.Checkpoint
	// AlreadyRecorded reports that this exact event was stored by an earlier
	// call. Head is then the position of that event, not necessarily the latest.
	AlreadyRecorded bool
}

// New refuses a database whose schema is not exactly the one this build expects.
func New(ctx context.Context, db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("nil database")
	}
	list, err := loadMigrations(migrationFiles)
	if err != nil {
		return nil, err
	}
	n, err := checkApplied(ctx, db, list)
	if err != nil {
		return nil, err
	}
	if n != len(list) {
		return nil, fmt.Errorf("%w: %d of %d migrations applied", ErrSchema, n, len(list))
	}
	return &Store{db}, nil
}

// Append durably records one event if it is valid at exactly its expected
// version. Writers of one change are serialized by a row lock. The whole stored
// history is verified first, so damage stops further writes to that change.
//
// Retrying an identical event is safe and reports AlreadyRecorded. Errors:
// reviews.ErrConflict (reload and decide again), reviews.ErrInvalid,
// ErrDuplicate, ErrLimit or ErrUnknownActor (do not retry), reviews.ErrIntegrity (stop and
// investigate), ErrNotFound, and ErrOutcomeUnknown (retry the same event).
func (s *Store) Append(ctx context.Context, e reviews.Event) (Result, error) {
	repository, change := e.Revision.Repository, e.Revision.Change
	if !policies.ValidIdentifier(repository) || !policies.ValidIdentifier(change) {
		return Result{}, reviews.ErrInvalid
	}
	payload, err := reviews.EncodeEvent(e)
	if err != nil {
		return Result{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Result{}, fmt.Errorf("begin append: %w", err)
	}
	defer tx.Rollback()
	// An acknowledged approval must survive a crash even where the server
	// default trades that away. The lock timeout bounds waiting on a stuck peer.
	if _, err := tx.ExecContext(ctx, `SELECT set_config('synchronous_commit', 'on', true), set_config('lock_timeout', '10s', true)`); err != nil {
		return Result{}, fmt.Errorf("configure append: %w", err)
	}

	var record reviews.Record
	var history *reviews.History
	created := false
	if e.Kind == reviews.Created && e.ExpectedVersion == 0 {
		if history, err = reviews.New(e); err != nil {
			return Result{}, err
		}
		if record, err = reviews.Seal(reviews.Digest{}, e); err != nil {
			return Result{}, err
		}
		// Waits for a concurrent creator, then reports zero rows if it won.
		r, err := tx.ExecContext(ctx, `INSERT INTO goreecloud_review.changes (repository, change, version, head_digest)
			VALUES ($1, $2, 1, $3) ON CONFLICT DO NOTHING`, repository, change, record.Digest[:])
		if err != nil {
			return Result{}, fmt.Errorf("create history: %w", err)
		}
		n, err := r.RowsAffected()
		if err != nil {
			return Result{}, fmt.Errorf("create history: %w", err)
		}
		created = n == 1
	}
	if !created {
		stored, records, head, err := read(ctx, tx, repository, change, true)
		if err != nil {
			return Result{}, err
		}
		if v := e.ExpectedVersion; v < uint64(len(records)) && bytes.Equal(records[v].Payload, payload) {
			head.Version, head.Digest = v+1, records[v].Digest
			return Result{Head: head, AlreadyRecorded: true}, nil
		}
		if err := stored.Append(e); err != nil {
			return Result{}, err
		}
		history = stored
		if record, err = reviews.Seal(head.Digest, e); err != nil {
			return Result{}, err
		}
	}
	// Creation names an author, a review an actor and a check a producer; other
	// events name nobody. Histories are permanent, so only registered random IDs
	// may enter.
	for _, id := range []string{e.Author, e.Actor, e.Producer} {
		if id == "" {
			continue
		}
		if err := requireActor(ctx, tx, id); err != nil {
			return Result{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO goreecloud_review.events
		(repository, change, sequence, event_id, payload, previous_digest, digest) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		repository, change, int64(record.Sequence), e.ID, record.Payload, record.Previous[:], record.Digest[:]); err != nil {
		return Result{}, fmt.Errorf("store event: %w", err)
	}
	if !created {
		if _, err := tx.ExecContext(ctx, `UPDATE goreecloud_review.changes SET version = $3, head_digest = $4
			WHERE repository = $1 AND change = $2`, repository, change, int64(record.Sequence), record.Digest[:]); err != nil {
			return Result{}, fmt.Errorf("advance history: %w", err)
		}
	}
	if _, err := writeIndex(ctx, tx, history); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(); err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
	}
	return Result{Head: reviews.Checkpoint{Repository: repository, Change: change, Version: record.Sequence, Digest: record.Digest}}, nil
}

// Load returns a verified history and its head. Each anchor must be a checkpoint
// for this change that the stored history still contains; pass checkpoints kept
// outside this database to detect rewritten or truncated histories, for example
// after a restore.
func (s *Store) Load(ctx context.Context, repository, change string, anchors ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint, error) {
	fail := func(err error) (*reviews.History, reviews.Checkpoint, error) {
		return nil, reviews.Checkpoint{}, err
	}
	// One snapshot covers the head and its events without blocking writers.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fail(fmt.Errorf("begin load: %w", err))
	}
	defer tx.Rollback()
	history, records, head, err := read(ctx, tx, repository, change, false)
	if err != nil {
		return fail(err)
	}
	for _, a := range anchors {
		if a.Repository != repository || a.Change != change || a.Version == 0 {
			return fail(reviews.ErrInvalid)
		}
		if a.Version > uint64(len(records)) || records[a.Version-1].Digest != a.Digest {
			return fail(fmt.Errorf("%w: checkpoint %d is not in the stored history", reviews.ErrIntegrity, a.Version))
		}
	}
	return history, head, nil
}

// Changes lists up to limit stored histories that sort after the given key.
// Start with the zero Key and continue from the last key returned.
func (s *Store) Changes(ctx context.Context, after reviews.Key, limit int) ([]reviews.Key, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT repository, change FROM goreecloud_review.changes
		WHERE (repository, change) > ($1, $2) ORDER BY repository, change LIMIT $3`, after.Repository, after.Change, limit)
	if err != nil {
		return nil, fmt.Errorf("list histories: %w", err)
	}
	defer rows.Close()
	var keys []reviews.Key
	for rows.Next() {
		var k reviews.Key
		if err := rows.Scan(&k.Repository, &k.Change); err != nil {
			return nil, fmt.Errorf("list histories: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list histories: %w", err)
	}
	return keys, nil
}

func read(ctx context.Context, tx *sql.Tx, repository, change string, lock bool) (*reviews.History, []reviews.Record, reviews.Checkpoint, error) {
	fail := func(err error) (*reviews.History, []reviews.Record, reviews.Checkpoint, error) {
		return nil, nil, reviews.Checkpoint{}, err
	}
	query := `SELECT version, head_digest FROM goreecloud_review.changes WHERE repository = $1 AND change = $2`
	if lock {
		query += ` FOR UPDATE`
	}
	var version int64
	var digest []byte
	if err := tx.QueryRowContext(ctx, query, repository, change).Scan(&version, &digest); errors.Is(err, sql.ErrNoRows) {
		return fail(ErrNotFound)
	} else if err != nil {
		return fail(fmt.Errorf("read history head: %w", err))
	}
	rows, err := tx.QueryContext(ctx, `SELECT sequence, event_id, payload, previous_digest, digest FROM goreecloud_review.events
		WHERE repository = $1 AND change = $2 ORDER BY sequence LIMIT $3`, repository, change, reviews.MaxEvents+1)
	if err != nil {
		return fail(fmt.Errorf("read history: %w", err))
	}
	defer rows.Close()
	var records []reviews.Record
	var ids []string
	for rows.Next() {
		var sequence int64
		var id string
		var payload, previous, sum []byte
		if err := rows.Scan(&sequence, &id, &payload, &previous, &sum); err != nil {
			return fail(fmt.Errorf("read history: %w", err))
		}
		if sequence < 1 || len(previous) != len(reviews.Digest{}) || len(sum) != len(reviews.Digest{}) {
			return fail(fmt.Errorf("%w: malformed row", reviews.ErrIntegrity))
		}
		records = append(records, reviews.Record{Sequence: uint64(sequence), Previous: reviews.Digest(previous), Digest: reviews.Digest(sum), Payload: payload})
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return fail(fmt.Errorf("read history: %w", err))
	}
	history, head, err := reviews.Open(repository, change, records)
	if err != nil {
		return fail(err)
	}
	for i, e := range history.Events() {
		if e.ID != ids[i] {
			return fail(fmt.Errorf("%w: record %d: event ID column differs from payload", reviews.ErrIntegrity, i+1))
		}
	}
	if version != int64(head.Version) || !bytes.Equal(digest, head.Digest[:]) {
		return fail(fmt.Errorf("%w: head does not match stored events", reviews.ErrIntegrity))
	}
	return history, records, head, nil
}
