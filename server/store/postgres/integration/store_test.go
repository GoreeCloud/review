// Package integration exercises the store against a disposable PostgreSQL
// server. Never point it at a server that holds real data: it creates and drops
// databases and creates the goreecloud_review_service role.
//
//	REVIEW_TEST_DATABASE_URL  superuser URL (required; tests fail without it)
//	REVIEW_TEST_PG_CLIENT     command prefix that runs pg_dump and psql against
//	                          the same server as that superuser (required)
package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	repo     = "repo"
	change   = "change"
	authorID = "actor-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	humanID  = "actor-bbbbbbbbbbbbbbbbbbbbbbbbbb"
	ciID     = "actor-cccccccccccccccccccccccccc"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 123456789, time.UTC)

func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is required", name)
	}
	return v
}

func databaseURL(t *testing.T, database, role string) string {
	t.Helper()
	u, err := url.Parse(env(t, "REVIEW_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("REVIEW_TEST_DATABASE_URL is not a URL")
	}
	u.Path = "/" + database
	if role != "" {
		q := u.Query()
		q.Set("role", role)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func open(t *testing.T, database, role string) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", databaseURL(t, database, role))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func exe(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func createDatabase(t *testing.T) string {
	t.Helper()
	name := "review_test_" + strings.ToLower(rand.Text())
	admin := open(t, "postgres", "")
	exe(t, admin, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	return name
}

// setup returns a migrated database: its name, an owner pool and a store that
// runs with only the service role's privileges.
func setup(t *testing.T) (string, *sql.DB, *postgres.Store) {
	t.Helper()
	name := createDatabase(t)
	owner := open(t, name, "")
	if err := postgres.Migrate(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	grants, err := os.ReadFile("../service-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	exe(t, owner, string(grants))
	exe(t, owner, `INSERT INTO goreecloud_review.actors (actor_id, issuer, subject, display_name) VALUES
		($1, 'https://issuer.example', 'subject-a', 'Test Author'), ($2, 'https://issuer.example', 'subject-b', 'Test Reviewer'),
		($3, 'https://issuer.example', 'subject-c', 'Test CI')`, authorID, humanID, ciID)
	return name, owner, service(t, name)
}

func service(t *testing.T, database string) *postgres.Store {
	t.Helper()
	s, err := postgres.New(t.Context(), open(t, database, "goreecloud_review_service"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func created() reviews.Event {
	return reviews.Event{ID: "create", Kind: reviews.Created, At: now, Author: authorID, Open: true, Revision: policies.Revision{
		Repository: repo, Change: change, Target: "refs/heads/main",
		Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), PolicyVersion: 1}}
}

func next(h *reviews.History, id string, k reviews.Kind) reviews.Event {
	v, reviewEpoch, checkEpoch, s := h.Context()
	e := reviews.Event{ID: id, Kind: k, At: now, Revision: s.Revision, ExpectedVersion: v}
	switch k {
	case reviews.ReviewRecorded:
		e.EvidenceEpoch, e.Actor, e.ReviewState = reviewEpoch, humanID, policies.Approved
	case reviews.CandidateChanged:
		e.Candidate = strings.Repeat("c", 40)
	case reviews.StatusChanged: // closes it
	case reviews.CheckRecorded:
		e.EvidenceEpoch, e.CheckName, e.Producer, e.Candidate, e.Passed = checkEpoch, "ci", ciID, s.Candidate, true
	}
	return e
}

func load(t *testing.T, s *postgres.Store, anchors ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint) {
	t.Helper()
	h, head, err := s.Load(t.Context(), repo, change, anchors...)
	if err != nil {
		t.Fatal(err)
	}
	return h, head
}

func record(t *testing.T, s *postgres.Store, e reviews.Event) reviews.Checkpoint {
	t.Helper()
	r, err := s.Append(t.Context(), e)
	if err != nil || r.AlreadyRecorded {
		t.Fatalf("%+v %v", r, err)
	}
	return r.Head
}

// fill stores a change that satisfies policy and returns its head.
func fill(t *testing.T, s *postgres.Store) reviews.Checkpoint {
	t.Helper()
	head := record(t, s, created())
	for _, k := range []reviews.Kind{reviews.CandidateChanged, reviews.ReviewRecorded, reviews.CheckRecorded} {
		h, _ := load(t, s)
		head = record(t, s, next(h, string(k), k))
	}
	return head
}

func isReady(h *reviews.History) bool {
	_, s := h.Snapshot()
	return policies.Evaluate(policies.Policy{Repository: repo, Target: "refs/heads/main", Version: 1, MinimumHumans: 1,
		Reviewers:      map[string]policies.ActorKind{humanID: policies.Human},
		RequiredChecks: map[string]string{"ci": ciID}, MaxEvidenceAge: time.Hour}, s, now).Ready
}

func TestHistorySurvivesReconnect(t *testing.T) {
	name, _, s := setup(t)
	if _, _, err := s.Load(t.Context(), repo, change); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatal(err)
	}
	e := next(mustNew(t), "early", reviews.ReviewRecorded)
	if _, err := s.Append(t.Context(), e); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatal(err)
	}
	stored := fill(t, s)
	h, head := load(t, service(t, name), stored)
	if head != stored || head.Version != 4 || !isReady(h) || !h.Events()[0].At.Equal(now) {
		t.Fatalf("%+v ready=%v", head, isReady(h))
	}
	// A second change in the same repository is independent.
	other := created()
	other.Revision.Change = "other"
	record(t, s, other)
	if _, again := load(t, s, stored); again != stored {
		t.Fatal("another change altered this history")
	}
}

func mustNew(t *testing.T) *reviews.History {
	t.Helper()
	h, err := reviews.New(created())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestIdenticalRetryIsRecordedOnce(t *testing.T) {
	_, _, s := setup(t)
	first := record(t, s, created())
	h, _ := load(t, s)
	approve := next(h, "approve", reviews.ReviewRecorded)
	second := record(t, s, approve)
	h, _ = load(t, s)
	third := record(t, s, next(h, "candidate", reviews.CandidateChanged))
	for want, e := range map[reviews.Checkpoint]reviews.Event{first: created(), second: approve} {
		r, err := s.Append(t.Context(), e)
		if err != nil || !r.AlreadyRecorded || r.Head != want {
			t.Fatalf("%+v %v", r, err)
		}
	}
	changed := approve
	changed.ReviewState = policies.ChangesRequested
	if _, err := s.Append(t.Context(), changed); !errors.Is(err, reviews.ErrConflict) {
		t.Fatalf("altered retry: %v", err)
	}
	otherCreator := created()
	otherCreator.Author = humanID
	if _, err := s.Append(t.Context(), otherCreator); !errors.Is(err, reviews.ErrConflict) {
		t.Fatalf("second creator: %v", err)
	}
	h, _ = load(t, s)
	if _, err := s.Append(t.Context(), next(h, "approve", reviews.ReviewRecorded)); !errors.Is(err, reviews.ErrDuplicate) {
		t.Fatalf("reused ID: %v", err)
	}
	invalid := next(h, "bad", reviews.ReviewRecorded)
	invalid.EvidenceEpoch = 0
	if _, err := s.Append(t.Context(), invalid); !errors.Is(err, reviews.ErrInvalid) {
		t.Fatalf("missing epoch: %v", err)
	}
	if _, head := load(t, s); head != third {
		t.Fatal("refused events changed the history")
	}
}

func TestOneWriterWinsEachVersion(t *testing.T) {
	name, _, s := setup(t)
	const writers = 12
	race := func(event func(i int) reviews.Event) {
		t.Helper()
		var wg sync.WaitGroup
		out := make([]error, writers)
		for i := range writers {
			store := service(t, name) // separate pools behave like separate processes
			wg.Go(func() { _, out[i] = store.Append(t.Context(), event(i)) })
		}
		wg.Wait()
		won := 0
		for _, err := range out {
			if err == nil {
				won++
			} else if !errors.Is(err, reviews.ErrConflict) {
				t.Errorf("unexpected error: %v", err)
			}
		}
		if won != 1 {
			t.Fatalf("%d writers won", won)
		}
	}
	race(func(i int) reviews.Event {
		e := created()
		e.ID = fmt.Sprintf("create-%d", i)
		return e
	})
	h, _ := load(t, s)
	race(func(i int) reviews.Event { return next(h, fmt.Sprintf("approve-%d", i), reviews.ReviewRecorded) })
	if _, head := load(t, s); head.Version != 2 {
		t.Fatalf("version %d", head.Version)
	}
}

func TestContendingWritersLoseNothing(t *testing.T) {
	_, _, s := setup(t)
	record(t, s, created())
	const writers, each = 6, 8
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				id := fmt.Sprintf("w%d-%d", w, i)
				for {
					h, _, err := s.Load(t.Context(), repo, change)
					if err != nil {
						t.Error(err)
						return
					}
					e := next(h, id, reviews.ReviewRecorded)
					if _, err = s.Append(t.Context(), e); err == nil {
						break
					} else if !errors.Is(err, reviews.ErrConflict) {
						t.Error(err)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	h, head := load(t, s)
	seen := map[string]bool{}
	for _, e := range h.Events() {
		seen[e.ID] = true
	}
	if head.Version != 1+writers*each || len(seen) != 1+writers*each {
		t.Fatalf("version %d, %d distinct events", head.Version, len(seen))
	}
}

func TestInterruptedAppendStoresNothing(t *testing.T) {
	name, owner, s := setup(t)
	before := record(t, s, created())
	h, _ := load(t, s)
	e := next(h, "approve", reviews.ReviewRecorded)
	blocker, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(t.Context(), `SELECT 1 FROM goreecloud_review.changes FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.Append(t.Context(), e); done <- err }()
	// Kill the server process while it waits, as a crash or failover would.
	for killed := 0; killed == 0; time.Sleep(10 * time.Millisecond) {
		if err := owner.QueryRowContext(t.Context(), `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
			WHERE datname = $1 AND wait_event_type = 'Lock'`, name).Scan(&killed); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err == nil || errors.Is(err, reviews.ErrConflict) {
		t.Fatalf("interrupted append: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := s.Append(ctx, e); err == nil {
		t.Fatal("append ignored its deadline")
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, head := load(t, s); head != before {
		t.Fatal("interrupted append left a trace")
	}
	record(t, s, e)
}

// lossy commits normally but, when armed, reports the connection as lost, as if
// the server's acknowledgement never arrived.
type lossy struct {
	driver.Connector
	armed *atomic.Bool
}

type lossyConn struct {
	*stdlib.Conn
	armed *atomic.Bool
}

type lossyTx struct {
	driver.Tx
	armed *atomic.Bool
}

func (l lossy) Connect(ctx context.Context) (driver.Conn, error) {
	c, err := l.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return lossyConn{c.(*stdlib.Conn), l.armed}, nil
}

func (c lossyConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, o)
	return lossyTx{tx, c.armed}, err
}

func (tx lossyTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil || !tx.armed.Swap(false) {
		return err
	}
	return driver.ErrBadConn
}

func TestLostAcknowledgementIsRecoverable(t *testing.T) {
	name, _, _ := setup(t)
	config, err := pgx.ParseConfig(databaseURL(t, name, "goreecloud_review_service"))
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	db := sql.OpenDB(lossy{stdlib.GetConnector(*config), &armed})
	defer db.Close()
	s, err := postgres.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	events := []reviews.Event{created(), next(mustNew(t), "approve", reviews.ReviewRecorded)}
	for i, e := range events {
		armed.Store(true)
		if _, err := s.Append(t.Context(), e); !errors.Is(err, postgres.ErrOutcomeUnknown) {
			t.Fatalf("lost acknowledgement: %v", err)
		}
		r, err := s.Append(t.Context(), e)
		if err != nil || !r.AlreadyRecorded || r.Head.Version != uint64(i+1) {
			t.Fatalf("retry: %+v %v", r, err)
		}
	}
	if h, head := load(t, s); head.Version != 2 || len(h.Events()) != 2 {
		t.Fatalf("version %d", head.Version)
	}
}

func TestServiceRoleCannotRewrite(t *testing.T) {
	name, owner, s := setup(t)
	fill(t, s)
	db := open(t, name, "goreecloud_review_service")
	statements := []string{
		`UPDATE goreecloud_review.events SET event_id = 'x'`,
		`DELETE FROM goreecloud_review.events`,
		`TRUNCATE goreecloud_review.events CASCADE`,
		`DELETE FROM goreecloud_review.changes`,
		`UPDATE goreecloud_review.changes SET repository = 'x'`,
		`ALTER TABLE goreecloud_review.events DISABLE TRIGGER ALL`,
		`UPDATE goreecloud_review.schema_migrations SET checksum = 'x'`,
		`INSERT INTO goreecloud_review.events (repository, change, sequence, event_id, payload, previous_digest, digest, recorded_at)
			SELECT repository, change, 5, 'x', payload, digest, digest, 'epoch' FROM goreecloud_review.events WHERE sequence = 4`,
	}
	for _, q := range statements {
		if _, err := db.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: want insufficient_privilege, got %v", q, err)
		}
	}
	// Permitted columns still cannot move the head anywhere but forward by one.
	for _, q := range []string{
		`UPDATE goreecloud_review.changes SET version = 3`,
		`UPDATE goreecloud_review.changes SET version = 4`,
		`UPDATE goreecloud_review.changes SET version = 5`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
	// Triggers stop accidental rewrites by the owner as well.
	for _, q := range []string{statements[0], statements[1], statements[2], statements[3]} {
		if _, err := owner.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("owner: %s: %v", q, err)
		}
	}
	load(t, s)
}

func TestDatabaseRefusesBrokenLinks(t *testing.T) {
	name, _, s := setup(t)
	head := fill(t, s)
	h, _ := load(t, s)
	good, err := reviews.Seal(head.Digest, next(h, "next", reviews.ReviewRecorded))
	if err != nil {
		t.Fatal(err)
	}
	db := open(t, name, "goreecloud_review_service")
	insert := func(sequence uint64, r reviews.Record) error {
		_, err := db.ExecContext(t.Context(), `INSERT INTO goreecloud_review.events
			(repository, change, sequence, event_id, payload, previous_digest, digest) VALUES ($1, $2, $3, 'next', $4, $5, $6)`,
			repo, change, int64(sequence), r.Payload, r.Previous[:], r.Digest[:])
		return err
	}
	wrongDigest, unlinked := good, good
	wrongDigest.Digest[0] ^= 1
	if unlinked, err = reviews.Seal(reviews.Digest{1}, next(h, "next", reviews.ReviewRecorded)); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"digest not of payload": insert(5, wrongDigest),
		"unknown predecessor":   insert(5, unlinked),
		"sequence gap":          insert(6, good),
		"occupied sequence":     insert(4, good),
	} {
		if err == nil {
			t.Errorf("database accepted: %s", name)
		}
	}
	load(t, s, head)
	// A correct link without a head update is refused by Load, not ignored.
	if err := insert(5, good); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Load(t.Context(), repo, change); !errors.Is(err, reviews.ErrIntegrity) {
		t.Fatalf("orphan event: %v", err)
	}
}

// tamper runs statements as an administrator who has disabled every trigger and
// foreign key, which is the strongest attacker inside the database.
func tamper(t *testing.T, owner *sql.DB, statements ...string) {
	t.Helper()
	tx, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range append([]string{`SET LOCAL session_replication_role = replica`}, statements...) {
		if _, err := tx.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

const redigest = `digest = sha256('goreecloud-review/event/v1'::bytea || '\x00'::bytea || previous_digest || `

func TestAdministratorTamperingIsDetected(t *testing.T) {
	forge := `convert_to(replace(convert_from(payload, 'UTF8'), '"actor":"` + humanID + `"', '"actor":"` + authorID + `"'), 'UTF8')`
	cases := map[string][]string{
		"edited approval": {`UPDATE goreecloud_review.events SET payload = ` + forge + `, ` + redigest + forge + `) WHERE sequence = 3`},
		"renamed event":   {`UPDATE goreecloud_review.events SET event_id = 'other' WHERE sequence = 2`},
		"removed middle":  {`DELETE FROM goreecloud_review.events WHERE sequence = 3`},
		"removed newest":  {`DELETE FROM goreecloud_review.events WHERE sequence = 4`},
		"removed all":     {`DELETE FROM goreecloud_review.events`},
		"moved head":      {`UPDATE goreecloud_review.changes SET version = 3`},
	}
	for name, statements := range cases {
		t.Run(name, func(t *testing.T) {
			_, owner, s := setup(t)
			fill(t, s)
			h, _ := load(t, s)
			e := next(h, "later", reviews.ReviewRecorded)
			tamper(t, owner, statements...)
			if got, head, err := s.Load(t.Context(), repo, change); !errors.Is(err, reviews.ErrIntegrity) || got != nil || head != (reviews.Checkpoint{}) {
				t.Fatalf("load: %v", err)
			}
			if _, err := s.Append(t.Context(), e); !errors.Is(err, reviews.ErrIntegrity) {
				t.Fatalf("append: %v", err)
			}
		})
	}
}

// Cutting the newest events and moving the head back leaves a valid shorter
// history. Only a checkpoint kept elsewhere reveals it.
func TestExternalCheckpointDetectsTruncation(t *testing.T) {
	_, owner, s := setup(t)
	head := fill(t, s)
	tamper(t, owner,
		`DELETE FROM goreecloud_review.events WHERE sequence = 4`,
		`UPDATE goreecloud_review.changes SET version = 3, head_digest = (SELECT digest FROM goreecloud_review.events WHERE sequence = 3)`)
	if _, short := load(t, s); short.Version != 3 {
		t.Fatalf("version %d", short.Version)
	}
	if _, _, err := s.Load(t.Context(), repo, change, head); !errors.Is(err, reviews.ErrIntegrity) {
		t.Fatalf("truncation accepted: %v", err)
	}
	h, _ := load(t, s)
	replacement := next(h, "replacement", reviews.CheckRecorded)
	replacement.Passed = false
	record(t, s, replacement)
	if _, _, err := s.Load(t.Context(), repo, change, head); !errors.Is(err, reviews.ErrIntegrity) {
		t.Fatalf("rewritten tail accepted: %v", err)
	}
	for _, bad := range []reviews.Checkpoint{{}, {Repository: "x", Change: change, Version: 1}, {Repository: repo, Change: change}} {
		if _, _, err := s.Load(t.Context(), repo, change, bad); !errors.Is(err, reviews.ErrInvalid) {
			t.Fatalf("anchor %+v: %v", bad, err)
		}
	}
}

func TestMigrationGuards(t *testing.T) {
	name := createDatabase(t)
	owner := open(t, name, "")
	if _, err := postgres.New(t.Context(), owner); err == nil {
		t.Fatal("unmigrated database accepted")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := postgres.Migrate(t.Context(), owner); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := postgres.New(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	refused := func(why string) {
		t.Helper()
		if _, err := postgres.New(t.Context(), owner); !errors.Is(err, postgres.ErrSchema) {
			t.Fatalf("New with %s: %v", why, err)
		}
		if err := postgres.Migrate(t.Context(), owner); !errors.Is(err, postgres.ErrSchema) {
			t.Fatalf("Migrate with %s: %v", why, err)
		}
	}
	exe(t, owner, `INSERT INTO goreecloud_review.schema_migrations (version, name, checksum) VALUES (9999, 'future', 'x')`)
	refused("a newer migration")
	exe(t, owner, `DELETE FROM goreecloud_review.schema_migrations WHERE version = 9999`)
	exe(t, owner, `UPDATE goreecloud_review.schema_migrations SET checksum = 'x' WHERE version = 1`)
	refused("a changed migration")
	exe(t, owner, `DELETE FROM goreecloud_review.schema_migrations`)
	if _, err := postgres.New(t.Context(), owner); !errors.Is(err, postgres.ErrSchema) {
		t.Fatalf("missing migration: %v", err)
	}
}

func command(t *testing.T, input []byte, client []string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), client[0], append(client[1:len(client):len(client)], args...)...)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v: %s", args[0], err, stderr.String())
	}
	return out
}

func TestDumpAndRestore(t *testing.T) {
	client := strings.Fields(env(t, "REVIEW_TEST_PG_CLIENT"))
	run := func(input []byte, args ...string) []byte { return command(t, input, client, args...) }
	source, _, s := setup(t)
	anchor := fill(t, s)
	want, _ := load(t, s)
	dump := run(nil, "pg_dump", "-U", "postgres", "-d", source)
	target := createDatabase(t)
	run(dump, "psql", "-U", "postgres", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-d", target)
	restored := service(t, target)
	got, head := load(t, restored, anchor)
	if head != anchor || !reflect.DeepEqual(got.Events(), want.Events()) || !isReady(got) {
		t.Fatal("restored history differs")
	}
	// The restored copy keeps its protections and accepts new events.
	if _, err := open(t, target, "").ExecContext(t.Context(), `DELETE FROM goreecloud_review.events`); err == nil {
		t.Fatal("restore lost the append-only trigger")
	}
	record(t, restored, next(got, "after-restore", reviews.ReviewRecorded))
	// A backup from before the anchor must not pass as current.
	stale := createDatabase(t)
	run(dump, "psql", "-U", "postgres", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-d", stale)
	h, _ := load(t, s)
	later := record(t, s, next(h, "after-backup", reviews.ReviewRecorded))
	if _, _, err := service(t, stale).Load(t.Context(), repo, change, later); !errors.Is(err, reviews.ErrIntegrity) {
		t.Fatalf("stale backup accepted: %v", err)
	}
}

func TestFullHistory(t *testing.T) {
	_, owner, s := setup(t)
	h := mustNew(t)
	head, err := reviews.Seal(reviews.Digest{}, created())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	insert := func(id string, r reviews.Record) {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO goreecloud_review.events
			(repository, change, sequence, event_id, payload, previous_digest, digest) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			repo, change, int64(r.Sequence), id, r.Payload, r.Previous[:], r.Digest[:]); err != nil {
			t.Fatal(err)
		}
	}
	// Built directly because Append re-verifies the whole history every time.
	const stored = reviews.MaxEvents - 1
	records := []reviews.Record{head}
	ids := []string{"create"}
	for i := 1; i < stored; i++ {
		e := next(h, fmt.Sprintf("review-%d", i), reviews.ReviewRecorded)
		if err := h.Append(e); err != nil {
			t.Fatal(err)
		}
		if head, err = reviews.Seal(head.Digest, e); err != nil {
			t.Fatal(err)
		}
		records, ids = append(records, head), append(ids, e.ID)
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO goreecloud_review.changes VALUES ($1, $2, $3, $4)`, repo, change, stored, head.Digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO goreecloud_review.change_index (repository, change, version, target, open, updated_at)
		VALUES ($1, $2, $3, 'refs/heads/main', true, $4)`, repo, change, stored, now); err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		insert(ids[i], r)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	last := next(h, "last", reviews.ReviewRecorded)
	start := time.Now()
	record(t, s, last)
	t.Logf("append at %d events took %v", stored, time.Since(start))
	h, _ = load(t, s)
	if _, err := s.Append(t.Context(), next(h, "too-many", reviews.ReviewRecorded)); !errors.Is(err, reviews.ErrLimit) {
		t.Fatalf("limit: %v", err)
	}
}

// The schema's digest rule and the Go encoding must agree for any payload.
func TestDatabaseComputesTheSameDigest(t *testing.T) {
	_, owner, s := setup(t)
	fill(t, s)
	var payload, previous, digest []byte
	if err := owner.QueryRowContext(t.Context(), `SELECT payload, previous_digest, digest FROM goreecloud_review.events WHERE sequence = 4`).
		Scan(&payload, &previous, &digest); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append(append([]byte("goreecloud-review/event/v1\x00"), previous...), payload...))
	if !bytes.Equal(sum[:], digest) {
		t.Fatal("digest differs")
	}
}

func TestChangesListsEveryHistoryOnce(t *testing.T) {
	_, _, s := setup(t)
	want := map[reviews.Key]bool{}
	// Mixed case and punctuation sort differently under database collations.
	for _, k := range []reviews.Key{{Repository: "B", Change: "1"}, {Repository: "a", Change: "2"}, {Repository: "a", Change: "10"},
		{Repository: "a-b", Change: "1"}, {Repository: "a.b", Change: "1"}, {Repository: "ab", Change: "1"}, {Repository: "A", Change: "z"}} {
		e := created()
		e.Revision.Repository, e.Revision.Change = k.Repository, k.Change
		record(t, s, e)
		want[k] = true
	}
	for _, limit := range []int{1, 2, 7, 100} {
		got := map[reviews.Key]bool{}
		var after reviews.Key
		for {
			page, err := s.Changes(t.Context(), after, limit)
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range page {
				if got[k] {
					t.Fatalf("limit %d listed %v twice", limit, k)
				}
				got[k] = true
			}
			if len(page) < limit {
				break
			}
			after = page[len(page)-1]
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("limit %d: %v", limit, got)
		}
	}
}
