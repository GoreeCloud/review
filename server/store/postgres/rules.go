package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
)

// Rule returns the current rule for a repository and target branch, or
// ErrNotFound. A stored rule that is not valid is ErrIntegrity, never a default.
func (s *Store) Rule(ctx context.Context, repository, target string) (rules.Rule, error) {
	version, document, _, err := s.currentRule(ctx, s.db, repository, target)
	if err != nil {
		return rules.Rule{}, err
	}
	if version == 0 {
		return rules.Rule{}, ErrNotFound
	}
	r, err := rules.Decode(repository, target, version, document)
	if err != nil {
		return rules.Rule{}, fmt.Errorf("%w: rule version %d", reviews.ErrIntegrity, version)
	}
	return r, nil
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) currentRule(ctx context.Context, q rowQuerier, repository, target string) (version uint64, document []byte, by string, err error) {
	var v int64
	err = q.QueryRowContext(ctx, `SELECT version, document, changed_by FROM goreecloud_review.rules
		WHERE repository = $1 AND target = $2 ORDER BY version DESC LIMIT 1`, repository, target).Scan(&v, &document, &by)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, "", nil
	}
	if err != nil {
		return 0, nil, "", fmt.Errorf("read rule: %w", err)
	}
	return uint64(v), document, by, nil
}

// PutRule stores the next version of a rule if expected is still the current
// version; use zero to create it. Everyone it names must be registered. It
// returns the new version. Repeating an identical call is safe and reports
// already. The caller must have verified that by is an administrator.
//
// Errors: rules.ErrInvalid, ErrUnknownActor, reviews.ErrConflict (read the rule
// again) and ErrOutcomeUnknown (repeat the same call).
func (s *Store) PutRule(ctx context.Context, rule rules.Rule, expected uint64, by string) (version uint64, already bool, err error) {
	document, err := rules.Encode(rule)
	if err != nil {
		return 0, false, err
	}
	repository, target := rule.Policy.Repository, rule.Policy.Target
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, fmt.Errorf("begin rule: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('synchronous_commit', 'on', true), set_config('lock_timeout', '10s', true)`); err != nil {
		return 0, false, fmt.Errorf("configure rule: %w", err)
	}
	current, stored, author, err := s.currentRule(ctx, tx, repository, target)
	if err != nil {
		return 0, false, err
	}
	if current == expected+1 && author == by && bytes.Equal(stored, document) {
		return current, true, nil
	}
	if current != expected {
		return 0, false, reviews.ErrConflict
	}
	for _, id := range append(rule.Actors(), by) {
		if err := requireActor(ctx, tx, id); err != nil {
			return 0, false, err
		}
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO goreecloud_review.rules (repository, target, version, document, changed_by)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, repository, target, int64(expected+1), document, by)
	if err != nil {
		return 0, false, fmt.Errorf("store rule: %w", err)
	}
	if n, err := r.RowsAffected(); err != nil {
		return 0, false, fmt.Errorf("store rule: %w", err)
	} else if n == 0 {
		return 0, false, reviews.ErrConflict
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
	}
	return expected + 1, false, nil
}

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
}
