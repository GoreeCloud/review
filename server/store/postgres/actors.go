package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GoreeCloud/review/server/reviews"
)

var (
	// ErrUnknownActor means an event names someone who is not registered or was
	// erased. Events never contain names, accounts or addresses, only actor IDs.
	ErrUnknownActor = errors.New("actor is not registered")
	ErrInvalidActor = errors.New("invalid actor details")
)

var actorID = regexp.MustCompile(`^actor-[a-z2-7]{26}$`)

// Actor is a person or agent. Issuer and Subject come from a verified identity
// token, never from a request body. An erased actor has only ID and ErasedAt.
type Actor struct {
	ID          string
	Issuer      string
	Subject     string
	DisplayName string
	ErasedAt    time.Time
}

func validDetail(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// RegisterActor returns the actor ID for an identity, creating a random one the
// first time and updating the display name afterwards. The ID carries no
// information about the person. Someone who was erased gets a new ID, which has
// no standing in any policy until a policy version lists it.
func (s *Store) RegisterActor(ctx context.Context, issuer, subject, displayName string) (string, error) {
	if !validDetail(issuer, 500) || !validDetail(subject, 500) || !validDetail(displayName, 200) {
		return "", ErrInvalidActor
	}
	var id string
	// The candidate ID has 130 random bits and is discarded for a known identity.
	err := s.db.QueryRowContext(ctx, `INSERT INTO goreecloud_review.actors AS a (actor_id, issuer, subject, display_name)
		VALUES ($1, $2, $3, $4) ON CONFLICT (issuer, subject) DO UPDATE SET display_name = EXCLUDED.display_name
		RETURNING a.actor_id`, "actor-"+strings.ToLower(rand.Text()), issuer, subject, displayName).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("register actor: %w", err)
	}
	return id, nil
}

// FindActor returns the actor ID of a registered identity, or ErrUnknownActor.
// Unlike RegisterActor it stores nothing about an identity it does not know.
func (s *Store) FindActor(ctx context.Context, issuer, subject string) (string, error) {
	if !validDetail(issuer, 500) || !validDetail(subject, 500) {
		return "", ErrUnknownActor
	}
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT actor_id FROM goreecloud_review.actors WHERE issuer = $1 AND subject = $2`, issuer, subject).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnknownActor
	}
	if err != nil {
		return "", fmt.Errorf("find actor: %w", err)
	}
	return id, nil
}

// Actor returns the details behind an actor ID, for display or export.
func (s *Store) Actor(ctx context.Context, id string) (Actor, error) {
	var issuer, subject, name sql.NullString
	var erased sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT issuer, subject, display_name, erased_at FROM goreecloud_review.actors WHERE actor_id = $1`, id).
		Scan(&issuer, &subject, &name, &erased)
	if errors.Is(err, sql.ErrNoRows) {
		return Actor{}, ErrUnknownActor
	}
	if err != nil {
		return Actor{}, fmt.Errorf("read actor: %w", err)
	}
	return Actor{id, issuer.String, subject.String, name.String, erased.Time.UTC()}, nil
}

// EraseActor permanently removes the details behind an actor ID from the live
// table; histories keep the ID and still verify. It needs the privacy role and
// is safe to repeat. It does not reach backups, write-ahead logs or dead rows,
// so it must not be reported as complete until those have expired.
// See docs/PRIVACY.md.
func (s *Store) EraseActor(ctx context.Context, id string) error {
	r, err := s.db.ExecContext(ctx, `UPDATE goreecloud_review.actors
		SET issuer = NULL, subject = NULL, display_name = NULL, erased_at = clock_timestamp()
		WHERE actor_id = $1 AND erased_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("erase actor: %w", err)
	}
	if n, err := r.RowsAffected(); err != nil {
		return fmt.Errorf("erase actor: %w", err)
	} else if n == 1 {
		return nil
	}
	_, err = s.Actor(ctx, id) // already erased, or never existed
	return err
}

// ErasedActors lists every erased actor ID. Keep the list outside the database:
// after restoring an older backup, each of them must be erased again.
func (s *Store) ErasedActors(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT actor_id FROM goreecloud_review.actors WHERE erased_at IS NOT NULL ORDER BY actor_id`)
	if err != nil {
		return nil, fmt.Errorf("list erased actors: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list erased actors: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list erased actors: %w", err)
	}
	return ids, nil
}

// ActorEvents passes every event that an actor authored, decided or produced to visit,
// so that a person can receive a copy of their data. It reads and verifies every
// history, so it is slow by design and meant for rare use.
func (s *Store) ActorEvents(ctx context.Context, id string, visit func(reviews.Event) error) error {
	const page = 500
	var after reviews.Key
	for {
		keys, err := s.Changes(ctx, after, page)
		if err != nil {
			return err
		}
		for _, k := range keys {
			h, _, err := s.Load(ctx, k.Repository, k.Change)
			if err != nil {
				return err
			}
			for _, e := range h.Events() {
				if e.Author != id && e.Actor != id && e.Producer != id {
					continue
				}
				if err := visit(e); err != nil {
					return err
				}
			}
		}
		if len(keys) < page {
			return nil
		}
		after = keys[len(keys)-1]
	}
}

// requireActor holds a share lock so that an actor cannot be erased between this
// check and the commit of an event that names them.
func requireActor(ctx context.Context, tx *sql.Tx, id string) error {
	if !actorID.MatchString(id) {
		return ErrUnknownActor
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM goreecloud_review.actors WHERE actor_id = $1 AND erased_at IS NULL FOR SHARE`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnknownActor
	}
	if err != nil {
		return fmt.Errorf("check actor: %w", err)
	}
	return nil
}
