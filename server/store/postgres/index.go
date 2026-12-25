package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
)

// Target is one repository and target branch, which one rule governs.
type Target struct {
	Repository string `json:"repository"`
	Name       string `json:"target"`
}

// Position is a place in a list ordered by latest activity, newest first.
type Position struct {
	UpdatedAt          time.Time
	Repository, Change string
}

// Indexed is a candidate for a list. Snapshot comes from the index, which is
// derived and unverified: use it to skip a change, never to describe one. It is
// nil if only the history can tell.
type Indexed struct {
	Position
	Target   string
	Snapshot *policies.Snapshot
}

const (
	indexFormat = 1
	// maxSnapshot matches the schema and bounds the memory that a page needs.
	maxSnapshot = 65536
)

// indexed is the stored form of a snapshot. If policies.Snapshot changes, raise
// indexFormat: entries in another format are read from the history instead, and
// Reindex replaces them.
type indexed struct {
	Format   int
	Snapshot policies.Snapshot
}

func encodeSnapshot(s policies.Snapshot) []byte {
	b, err := json.Marshal(indexed{indexFormat, s})
	if err != nil || len(b) > maxSnapshot {
		return nil
	}
	return b
}

func decodeSnapshot(b []byte) *policies.Snapshot {
	var stored indexed
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&stored) != nil || stored.Format != indexFormat {
		return nil
	}
	return &stored.Snapshot
}

// writeIndex brings the entry of one change up to date with its history and
// reports whether it differed. The caller holds the lock on the change.
func writeIndex(ctx context.Context, tx *sql.Tx, h *reviews.History) (bool, error) {
	version, s := h.Snapshot()
	events := h.Events()
	r, err := tx.ExecContext(ctx, `INSERT INTO goreecloud_review.change_index AS i (repository, change, version, target, open, updated_at, snapshot)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (repository, change) DO UPDATE
		SET version = EXCLUDED.version, target = EXCLUDED.target, open = EXCLUDED.open, updated_at = EXCLUDED.updated_at, snapshot = EXCLUDED.snapshot
		WHERE (i.version, i.target, i.open, i.updated_at, i.snapshot)
			IS DISTINCT FROM (EXCLUDED.version, EXCLUDED.target, EXCLUDED.open, EXCLUDED.updated_at, EXCLUDED.snapshot)`,
		s.Revision.Repository, s.Revision.Change, int64(version), s.Revision.Target, s.Open,
		events[len(events)-1].At.Truncate(time.Microsecond), encodeSnapshot(s))
	if err != nil {
		return false, fmt.Errorf("index change: %w", err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("index change: %w", err)
	}
	return n == 1, nil
}

// List returns up to limit changes in the given targets, open or closed, after
// a position. Start with the zero Position.
func (s *Store) List(ctx context.Context, targets []Target, open bool, after Position, limit int) ([]Indexed, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(targets)
	if err != nil {
		return nil, fmt.Errorf("list changes: %w", err)
	}
	from := "infinity"
	if after != (Position{}) {
		from = after.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	// Each target reads only its own newest entries from the index.
	rows, err := s.db.QueryContext(ctx, `SELECT i.repository, i.change, i.target, i.updated_at, i.snapshot
		FROM json_to_recordset($1::text::json) AS t (repository text, target text)
		CROSS JOIN LATERAL (
			SELECT * FROM goreecloud_review.change_index c
			WHERE c.repository = t.repository AND c.target = t.target AND c.open = $2
				AND (c.updated_at, c.repository, c.change) < ($3::text::timestamptz, $4::text, $5::text)
			ORDER BY c.updated_at DESC, c.change DESC LIMIT $6
		) i ORDER BY i.updated_at DESC, i.repository DESC, i.change DESC LIMIT $6`,
		string(list), open, from, after.Repository, after.Change, limit)
	if err != nil {
		return nil, fmt.Errorf("list changes: %w", err)
	}
	defer rows.Close()
	var out []Indexed
	for rows.Next() {
		var e Indexed
		var snapshot []byte
		if err := rows.Scan(&e.Repository, &e.Change, &e.Target, &e.UpdatedAt, &snapshot); err != nil {
			return nil, fmt.Errorf("list changes: %w", err)
		}
		e.UpdatedAt = e.UpdatedAt.UTC()
		if snapshot != nil {
			e.Snapshot = decodeSnapshot(snapshot)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list changes: %w", err)
	}
	return out, nil
}

// RulesInvolving returns every current rule in which an actor has a part. A
// damaged rule that names the actor is ErrIntegrity: leaving it out would hide
// its changes without a word.
func (s *Store) RulesInvolving(ctx context.Context, actor string) ([]rules.Rule, error) {
	if !actorID.MatchString(actor) {
		return nil, ErrUnknownActor
	}
	rows, err := s.db.QueryContext(ctx, `SELECT repository, target, version, document FROM (
			SELECT DISTINCT ON (repository, target) repository, target, version, document
			FROM goreecloud_review.rules ORDER BY repository, target, version DESC
		) latest WHERE position(convert_to($1::text, 'UTF8') IN document) > 0 ORDER BY repository, target`, actor)
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	defer rows.Close()
	var out []rules.Rule
	for rows.Next() {
		var repository, target string
		var version int64
		var document []byte
		if err := rows.Scan(&repository, &target, &version, &document); err != nil {
			return nil, fmt.Errorf("list rules: %w", err)
		}
		r, err := rules.Decode(repository, target, uint64(version), document)
		if err != nil {
			return nil, fmt.Errorf("%w: rule version %d", reviews.ErrIntegrity, version)
		}
		if r.Involves(actor) {
			out = append(out, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	return out, nil
}

// Rebuilt is the result of Reindex.
type Rebuilt struct {
	Checked, Corrected int
	// Damaged histories keep their old entry, so that they stay visible.
	Damaged []reviews.Key
}

// Reindex verifies every history and rewrites each index entry that differs
// from it. It is safe to repeat and to run beside the service.
func (s *Store) Reindex(ctx context.Context) (Rebuilt, error) {
	const page = 500
	var out Rebuilt
	var after reviews.Key
	for {
		keys, err := s.Changes(ctx, after, page)
		if err != nil {
			return out, err
		}
		for _, k := range keys {
			corrected, err := s.reindex(ctx, k)
			switch {
			case errors.Is(err, reviews.ErrIntegrity):
				out.Damaged = append(out.Damaged, k)
			case err != nil:
				return out, err
			case corrected:
				out.Corrected++
			}
			out.Checked++
		}
		if len(keys) < page {
			return out, nil
		}
		after = keys[len(keys)-1]
	}
}

func (s *Store) reindex(ctx context.Context, k reviews.Key) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, fmt.Errorf("begin index: %w", err)
	}
	defer tx.Rollback()
	h, _, _, err := read(ctx, tx, k.Repository, k.Change, true)
	if err != nil {
		return false, err
	}
	corrected, err := writeIndex(ctx, tx, h)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit index: %w", err)
	}
	return corrected, nil
}
