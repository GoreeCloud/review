package integration

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
	"github.com/GoreeCloud/review/server/store/postgres"
)

const target = "refs/heads/main"

func rule() rules.Rule {
	return rules.Rule{Policy: policies.Policy{Repository: repo, Target: target, Version: 1, MinimumHumans: 1, MaxEvidenceAge: time.Hour,
		Reviewers: map[string]policies.ActorKind{humanID: policies.Human}, RequiredChecks: map[string]string{"ci": ciID}},
		Authors: map[string]bool{authorID: true}, Observers: map[string]bool{}, Readers: map[string]bool{}}
}

func TestRulesKeepEveryVersion(t *testing.T) {
	name, owner, s := setup(t)
	if _, err := s.Rule(t.Context(), repo, target); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatal(err)
	}
	put := func(r rules.Rule, expected, want uint64) {
		t.Helper()
		if v, already, err := s.PutRule(t.Context(), r, expected, humanID); err != nil || already || v != want {
			t.Fatalf("%d %v %v", v, already, err)
		}
	}
	put(rule(), 0, 1)
	wider := rule()
	wider.Readers[ciID] = true
	put(wider, 1, 2)
	if v, already, err := s.PutRule(t.Context(), wider, 1, humanID); err != nil || !already || v != 2 {
		t.Fatalf("repeated change: %d %v %v", v, already, err)
	}
	for why, err := range map[string]error{
		"outdated":            second(s.PutRule(t.Context(), rule(), 1, humanID)),
		"same by another":     second(s.PutRule(t.Context(), wider, 1, authorID)),
		"skipping a version":  second(s.PutRule(t.Context(), rule(), 3, humanID)),
		"creating once again": second(s.PutRule(t.Context(), rule(), 0, humanID)),
	} {
		if !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("%s: %v", why, err)
		}
	}
	stranger := rule()
	stranger.Authors["actor-"+strings.Repeat("z", 26)] = true
	if err := second(s.PutRule(t.Context(), stranger, 2, humanID)); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Errorf("unregistered author: %v", err)
	}
	if err := second(s.PutRule(t.Context(), rule(), 2, "someone")); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Errorf("unregistered administrator: %v", err)
	}
	broken := rule()
	broken.Policy.MinimumHumans = 0
	if err := second(s.PutRule(t.Context(), broken, 2, humanID)); !errors.Is(err, rules.ErrInvalid) {
		t.Errorf("unusable rule: %v", err)
	}
	want := wider
	want.Policy.Version = 2
	if got, err := service(t, name).Rule(t.Context(), repo, target); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.Rule(t.Context(), repo, "refs/heads/other"); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatal(err)
	}
	var versions int
	if err := owner.QueryRowContext(t.Context(), `SELECT count(*) FROM goreecloud_review.rules WHERE changed_by = $1 AND changed_at IS NOT NULL`, humanID).
		Scan(&versions); err != nil || versions != 2 {
		t.Fatalf("%d versions kept: %v", versions, err)
	}
}

func second(_ uint64, _ bool, err error) error { return err }

func TestOneRuleChangeWinsEachVersion(t *testing.T) {
	name, _, s := setup(t)
	const writers = 8
	out := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		store := service(t, name)
		r := rule()
		r.Policy.MaxEvidenceAge = time.Duration(i+1) * time.Minute // each one different
		wg.Go(func() { out[i] = second(store.PutRule(t.Context(), r, 0, humanID)) })
	}
	wg.Wait()
	won := 0
	for _, err := range out {
		if err == nil {
			won++
		} else if !errors.Is(err, reviews.ErrConflict) {
			t.Error(err)
		}
	}
	if r, err := s.Rule(t.Context(), repo, target); won != 1 || err != nil || r.Policy.Version != 1 {
		t.Fatalf("%d won, %v", won, err)
	}
}

// The loser of a race that both sides entered with the same version gets a
// conflict it can act on, not a database error.
func TestLateRuleChangeIsAConflict(t *testing.T) {
	name, owner, s := setup(t)
	document, err := rules.Encode(rule())
	if err != nil {
		t.Fatal(err)
	}
	first, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	if _, err := first.ExecContext(t.Context(), `INSERT INTO goreecloud_review.rules (repository, target, version, document, changed_by)
		VALUES ($1, $2, 1, $3, $4)`, repo, target, document, authorID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- second(s.PutRule(t.Context(), rule(), 0, humanID)) }()
	for waiting := 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("did not wait for the first change: %v", err)
		default:
		}
		if err := owner.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND wait_event_type = 'Lock'`, name).
			Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, reviews.ErrConflict) {
		t.Fatal(err)
	}
}

func TestStoredRulesAreProtected(t *testing.T) {
	name, owner, s := setup(t)
	if err := second(s.PutRule(t.Context(), rule(), 0, humanID)); err != nil {
		t.Fatal(err)
	}
	db := open(t, name, "goreecloud_review_service")
	for _, q := range []string{
		`UPDATE goreecloud_review.rules SET document = 'x'`, `DELETE FROM goreecloud_review.rules`, `TRUNCATE goreecloud_review.rules`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("service: %s: %v", q, err)
		}
		if _, err := owner.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("owner: %s: %v", q, err)
		}
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO goreecloud_review.rules (repository, target, version, document, changed_by)
		SELECT repository, target, 3, document, changed_by FROM goreecloud_review.rules`); err == nil {
		t.Error("a version was skipped")
	}
	// A damaged rule stops everything for its target; it never falls back.
	tamper(t, owner, `UPDATE goreecloud_review.rules SET document = convert_to(replace(convert_from(document, 'UTF8'), '"minimum_humans":1', '"minimum_humans":0'), 'UTF8')`)
	if _, err := s.Rule(t.Context(), repo, target); !errors.Is(err, reviews.ErrIntegrity) {
		t.Fatalf("damaged rule: %v", err)
	}
	if err := s.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}
