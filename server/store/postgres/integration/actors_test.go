package integration

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
)

const issuer = "https://issuer.example"

func privacy(t *testing.T, database string, owner *sql.DB) *postgres.Store {
	t.Helper()
	grants, err := os.ReadFile("../privacy-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	exe(t, owner, string(grants))
	s, err := postgres.New(t.Context(), open(t, database, "goreecloud_review_privacy"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func register(t *testing.T, s *postgres.Store, subject, name string) string {
	t.Helper()
	id, err := s.RegisterActor(t.Context(), issuer, subject, name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestActorIDsAreRandomAndStable(t *testing.T) {
	_, _, s := setup(t)
	id := register(t, s, "jordan@example.test", "Jordan")
	if !regexp.MustCompile(`^actor-[a-z2-7]{26}$`).MatchString(id) {
		t.Fatal(id)
	}
	if again := register(t, s, "jordan@example.test", "Jordan Renamed"); again != id {
		t.Fatal("same identity received a second ID")
	}
	want := postgres.Actor{ID: id, Issuer: issuer, Subject: "jordan@example.test", DisplayName: "Jordan Renamed"}
	if got, err := s.Actor(t.Context(), id); err != nil || got != want {
		t.Fatalf("%+v %v", got, err)
	}
	if found, err := s.FindActor(t.Context(), issuer, "jordan@example.test"); err != nil || found != id {
		t.Fatalf("%s %v", found, err)
	}
	for _, unknown := range [][2]string{{issuer, "nobody"}, {"https://other.example", "jordan@example.test"}, {issuer, ""}, {issuer, "a\x00"}} {
		if _, err := s.FindActor(t.Context(), unknown[0], unknown[1]); !errors.Is(err, postgres.ErrUnknownActor) {
			t.Errorf("%q: %v", unknown, err)
		}
	}
	other, err := s.RegisterActor(t.Context(), "https://other.example", "jordan@example.test", "Jordan")
	if err != nil || other == id {
		t.Fatalf("same subject at another issuer shares an ID: %v", err)
	}
	if _, err := s.RegisterActor(t.Context(), "same", "same", "same"); err != nil {
		t.Fatalf("equal details: %v", err)
	}
	for _, bad := range [][3]string{{"", "s", "n"}, {"i", "", "n"}, {"i", "s", ""}, {"i", "s", "a\x00b"}, {"i", "s", "\xff"},
		{strings.Repeat("i", 501), "s", "n"}, {"i", strings.Repeat("s", 501), "n"}, {"i", "s", strings.Repeat("n", 201)}} {
		if _, err := s.RegisterActor(t.Context(), bad[0], bad[1], bad[2]); !errors.Is(err, postgres.ErrInvalidActor) {
			t.Errorf("%.20q: %v", bad, err)
		}
	}
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() { ids[i], _ = s.RegisterActor(t.Context(), issuer, "racer", "Racer") })
	}
	wg.Wait()
	for _, got := range ids {
		if got == "" || got != ids[0] {
			t.Fatalf("concurrent registration: %v", ids)
		}
	}
}

func TestOnlyRegisteredActorsEnterHistory(t *testing.T) {
	_, _, s := setup(t)
	unregistered := "actor-" + strings.Repeat("z", 26)
	for _, author := range []string{"jordan@example.test", "jordan", unregistered, "actor-short"} {
		e := created()
		e.Author = author
		if _, err := s.Append(t.Context(), e); !errors.Is(err, postgres.ErrUnknownActor) {
			t.Errorf("author %s: %v", author, err)
		}
	}
	if _, _, err := s.Load(t.Context(), repo, change); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("refused creation left a history: %v", err)
	}
	head := record(t, s, created())
	h, _ := load(t, s)
	e := next(h, "approve", reviews.ReviewRecorded)
	e.Actor = "jordan"
	if _, err := s.Append(t.Context(), e); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatal(err)
	}
	if _, now := load(t, s); now != head {
		t.Fatal("refused review changed the history")
	}
	record(t, s, next(h, "candidate", reviews.CandidateChanged))
	h, _ = load(t, s)
	check := next(h, "check", reviews.CheckRecorded)
	check.Producer = "jordans-laptop"
	if _, err := s.Append(t.Context(), check); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatalf("unregistered producer: %v", err)
	}
}

func TestErasureRemovesDetailsAndKeepsHistory(t *testing.T) {
	name, owner, s := setup(t)
	p := privacy(t, name, owner)
	id := register(t, s, "jordan@example.test", "Jordan Example")
	record(t, s, created())
	h, _ := load(t, s)
	review := next(h, "approve", reviews.ReviewRecorded)
	review.Actor = id
	head := record(t, s, review)

	var exported []reviews.Event
	if err := p.ActorEvents(t.Context(), id, func(e reviews.Event) error { exported = append(exported, e); return nil }); err != nil ||
		!reflect.DeepEqual(exported, []reviews.Event{review}) {
		t.Fatalf("export: %+v %v", exported, err)
	}
	if err := s.EraseActor(t.Context(), id); err == nil || !strings.Contains(err.Error(), "42501") {
		t.Fatalf("service role erased an actor: %v", err)
	}
	if err := p.EraseActor(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	gone, err := s.Actor(t.Context(), id)
	if err != nil || gone.ErasedAt.IsZero() || gone != (postgres.Actor{ID: id, ErasedAt: gone.ErasedAt}) {
		t.Fatalf("%+v %v", gone, err)
	}
	// Repeating keeps the original time; an unknown ID is not reported as done.
	if err := p.EraseActor(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Actor(t.Context(), id); again != gone {
		t.Fatal("repeated erasure changed the record")
	}
	if err := p.EraseActor(t.Context(), "actor-"+strings.Repeat("z", 26)); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatal(err)
	}
	if ids, err := p.ErasedActors(t.Context()); err != nil || !reflect.DeepEqual(ids, []string{id}) {
		t.Fatalf("%v %v", ids, err)
	}
	// The history still verifies against the checkpoint taken before erasure.
	h, _ = load(t, s, head)
	// Nothing in any column of the database still holds the details.
	client := strings.Fields(env(t, "REVIEW_TEST_PG_CLIENT"))
	dump := command(t, nil, client, "pg_dump", "-U", "postgres", "-d", name)
	if !strings.Contains(string(dump), id) || strings.Contains(string(dump), "jordan@example") || strings.Contains(string(dump), "Jordan") {
		t.Fatal("details remain in the live database")
	}
	// An erased actor cannot act, but an unconfirmed earlier write still resolves.
	later := next(h, "later", reviews.ReviewRecorded)
	later.Actor = id
	if _, err := s.Append(t.Context(), later); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatal(err)
	}
	if r, err := s.Append(t.Context(), review); err != nil || !r.AlreadyRecorded {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.FindActor(t.Context(), issuer, "jordan@example.test"); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatalf("an erased login is still recognized: %v", err)
	}
	if fresh := register(t, s, "jordan@example.test", "Jordan Example"); fresh == id {
		t.Fatal("a returning person was linked to their erased history")
	}
}

func TestActorRowsCannotBeRelinked(t *testing.T) {
	name, owner, s := setup(t)
	p := privacy(t, name, owner)
	id := register(t, s, "erased", "Erased")
	if err := p.EraseActor(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	denied := func(role string, statements ...string) {
		t.Helper()
		db := open(t, name, role)
		for _, q := range statements {
			if _, err := db.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "42501") {
				t.Errorf("%s: %s: %v", role, q, err)
			}
		}
	}
	denied("goreecloud_review_service", `UPDATE goreecloud_review.actors SET subject = 'x'`, `UPDATE goreecloud_review.actors SET erased_at = now()`,
		`DELETE FROM goreecloud_review.actors`)
	denied("goreecloud_review_privacy", `UPDATE goreecloud_review.actors SET actor_id = 'x'`, `DELETE FROM goreecloud_review.actors`,
		`INSERT INTO goreecloud_review.actors (actor_id) VALUES ('x')`, `UPDATE goreecloud_review.changes SET version = 1`, `DELETE FROM goreecloud_review.events`)
	// Even the owner cannot do these by accident.
	for _, q := range []string{
		`UPDATE goreecloud_review.actors SET subject = 'x' WHERE actor_id = '` + humanID + `'`,
		`UPDATE goreecloud_review.actors SET erased_at = NULL, issuer = 'i', subject = 's', display_name = 'n' WHERE actor_id = '` + id + `'`,
		`UPDATE goreecloud_review.actors SET erased_at = now() WHERE actor_id = '` + id + `'`,
		`UPDATE goreecloud_review.actors SET erased_at = now() WHERE actor_id = '` + humanID + `'`, // details left behind
		`UPDATE goreecloud_review.actors SET issuer = NULL WHERE actor_id = '` + humanID + `'`,
		`DELETE FROM goreecloud_review.actors`,
		`TRUNCATE goreecloud_review.actors`,
	} {
		if _, err := owner.ExecContext(t.Context(), q); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
}

func TestErasureWaitsForWriteInProgress(t *testing.T) {
	name, owner, s := setup(t)
	p := privacy(t, name, owner)
	record(t, s, created())
	h, _ := load(t, s)
	e := next(h, "approve", reviews.ReviewRecorded)
	// Hold the actor as an unfinished erasure would.
	tx, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `UPDATE goreecloud_review.actors SET issuer = NULL, subject = NULL, display_name = NULL,
		erased_at = now() WHERE actor_id = $1`, humanID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.Append(ctx, e); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("append ignored an erasure in progress: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatalf("event recorded for an actor erased first: %v", err)
	}
	if err := p.EraseActor(t.Context(), humanID); err != nil {
		t.Fatal(err)
	}
}

func TestErasureIsRepeatedAfterRestore(t *testing.T) {
	client := strings.Fields(env(t, "REVIEW_TEST_PG_CLIENT"))
	name, owner, s := setup(t)
	id := register(t, s, "jordan@example.test", "Jordan")
	record(t, s, created())
	backup := command(t, nil, client, "pg_dump", "-U", "postgres", "-d", name)
	p := privacy(t, name, owner)
	if err := p.EraseActor(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	erased, err := p.ErasedActors(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target := createDatabase(t)
	command(t, backup, client, "psql", "-U", "postgres", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-d", target)
	restored := privacy(t, target, open(t, target, ""))
	if a, err := restored.Actor(t.Context(), id); err != nil || a.DisplayName != "Jordan" {
		t.Fatalf("this test needs a backup that brings the details back: %+v %v", a, err)
	}
	for _, id := range erased {
		if err := restored.EraseActor(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if a, _ := restored.Actor(t.Context(), id); a.Subject != "" || a.ErasedAt.IsZero() {
		t.Fatalf("%+v", a)
	}
}

// A database that holds histories from migration 0001 keeps them.
func TestUpgradeKeepsExistingHistory(t *testing.T) {
	name := createDatabase(t)
	owner := open(t, name, "")
	first, err := os.ReadFile("../migrations/0001_review_history.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	var checksum string
	if err := owner.QueryRowContext(t.Context(), `SELECT checksum FROM goreecloud_review.schema_migrations WHERE version = 1`).Scan(&checksum); err != nil {
		t.Fatal(err)
	}
	exe(t, owner, `DROP SCHEMA goreecloud_review CASCADE`)
	exe(t, owner, `CREATE SCHEMA goreecloud_review`)
	exe(t, owner, `CREATE TABLE goreecloud_review.schema_migrations (version integer PRIMARY KEY, name text NOT NULL,
		checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT clock_timestamp())`)
	exe(t, owner, string(first))
	exe(t, owner, `INSERT INTO goreecloud_review.schema_migrations (version, name, checksum) VALUES (1, '0001_review_history.sql', $1)`, checksum)
	old := created()
	old.Author = "legacy-author"
	r, err := reviews.Seal(reviews.Digest{}, old)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO goreecloud_review.changes VALUES ($1, $2, 1, $3)`, repo, change, r.Digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO goreecloud_review.events (repository, change, sequence, event_id, payload, previous_digest, digest)
		VALUES ($1, $2, 1, $3, $4, $5, $6)`, repo, change, old.ID, r.Payload, r.Previous[:], r.Digest[:]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.New(t.Context(), owner); !errors.Is(err, postgres.ErrSchema) {
		t.Fatalf("half-migrated database accepted: %v", err)
	}
	if err := postgres.Migrate(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	s, err := postgres.New(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := load(t, s); h.Events()[0].Author != "legacy-author" {
		t.Fatal("history changed")
	}
}
