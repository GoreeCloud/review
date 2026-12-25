package integration

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
	"github.com/GoreeCloud/review/server/store/postgres"
)

var mainBranch = []postgres.Target{{Repository: repo, Name: target}}

func list(t *testing.T, s *postgres.Store, targets []postgres.Target, open bool, after postgres.Position, limit int) []postgres.Indexed {
	t.Helper()
	out, err := s.List(t.Context(), targets, open, after, limit)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func rebuilt(t *testing.T, s *postgres.Store, checked, corrected, damaged int) {
	t.Helper()
	r, err := s.Reindex(t.Context())
	if err != nil || r.Checked != checked || r.Corrected != corrected || len(r.Damaged) != damaged {
		t.Fatalf("%+v %v, want %d checked, %d corrected, %d damaged", r, err, checked, corrected, damaged)
	}
}

func createdAs(repository, change, target string, at time.Time) reviews.Event {
	e := created()
	e.At = at
	e.Revision.Repository, e.Revision.Change, e.Revision.Target = repository, change, target
	return e
}

func TestIndexFollowsEveryEvent(t *testing.T) {
	_, _, s := setup(t)
	record(t, s, created())
	kinds := []reviews.Kind{reviews.CandidateChanged, reviews.ReviewRecorded, reviews.CheckRecorded, reviews.StatusChanged}
	for i := range kinds {
		h, _ := load(t, s)
		_, want := h.Snapshot()
		got := list(t, s, mainBranch, true, postgres.Position{}, 10)
		if len(got) != 1 || got[0].Snapshot == nil || !reflect.DeepEqual(*got[0].Snapshot, want) || got[0].Repository != repo || got[0].Change != change ||
			got[0].Target != target || !got[0].UpdatedAt.Equal(now.Truncate(time.Microsecond)) {
			t.Fatalf("after %d events: %+v", i+1, got)
		}
		record(t, s, next(h, string(kinds[i]), kinds[i])) // the last one closes it
	}
	if got := list(t, s, mainBranch, true, postgres.Position{}, 10); len(got) != 0 {
		t.Fatalf("closed change is listed as open: %+v", got)
	}
	if got := list(t, s, mainBranch, false, postgres.Position{}, 10); len(got) != 1 || got[0].Snapshot.Open {
		t.Fatalf("%+v", got)
	}
	// Rebuilding finds nothing to correct, so the two ways to build it agree.
	rebuilt(t, s, 1, 0, 0)
}

func TestRepeatedAndRefusedEventsLeaveTheIndex(t *testing.T) {
	_, _, s := setup(t)
	fill(t, s)
	h, _ := load(t, s)
	last := h.Events()[3]
	if r, err := s.Append(t.Context(), last); err != nil || !r.AlreadyRecorded {
		t.Fatalf("%+v %v", r, err)
	}
	unknown := next(h, "unknown", reviews.ReviewRecorded)
	unknown.Actor = "actor-zzzzzzzzzzzzzzzzzzzzzzzzzz"
	if _, err := s.Append(t.Context(), unknown); !errors.Is(err, postgres.ErrUnknownActor) {
		t.Fatal(err)
	}
	rebuilt(t, s, 1, 0, 0)
}

// A program from before the index, still running during an upgrade, must fail
// rather than store an event that no list would show.
func TestHistoryCannotAdvanceWithoutTheIndex(t *testing.T) {
	name, _, s := setup(t)
	fill(t, s)
	h, head := load(t, s)
	e := next(h, "from-old-program", reviews.ReviewRecorded)
	r, err := reviews.Seal(head.Digest, e)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := open(t, name, "goreecloud_review_service").BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO goreecloud_review.events (repository, change, sequence, event_id, payload, previous_digest, digest)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, repo, change, int64(r.Sequence), e.ID, r.Payload, r.Previous[:], r.Digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(t.Context(), `UPDATE goreecloud_review.changes SET version = $1, head_digest = $2`, int64(r.Sequence), r.Digest[:]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err == nil || !strings.Contains(err.Error(), "23503") {
		t.Fatalf("want a foreign key violation, got %v", err)
	}
	if _, after := load(t, s); after != head {
		t.Fatal("history moved")
	}
}

// Changes from before the index must appear in lists at once, and Reindex must
// complete their entries.
func TestUpgradeIndexesExistingChanges(t *testing.T) {
	_, owner, s := setup(t)
	fill(t, s)
	closing := createdAs(repo, "closed", target, now)
	record(t, s, closing)
	h, _, err := s.Load(t.Context(), repo, "closed")
	if err != nil {
		t.Fatal(err)
	}
	record(t, s, next(h, "close", reviews.StatusChanged))
	// Return to the schema before the index, then upgrade as an operator would.
	exe(t, owner, `ALTER TABLE goreecloud_review.changes DROP CONSTRAINT changes_repository_change_version_fkey`)
	exe(t, owner, `DROP TABLE goreecloud_review.change_index`)
	exe(t, owner, `DELETE FROM goreecloud_review.schema_migrations WHERE version = 4`)
	if err := postgres.Migrate(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	if err := postgres.GrantRoles(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	for open, want := range map[bool]string{true: change, false: "closed"} {
		if got := list(t, s, mainBranch, open, postgres.Position{}, 10); len(got) != 1 || got[0].Change != want || got[0].Snapshot != nil || got[0].Target != target {
			t.Fatalf("open %v: %+v", open, got)
		}
	}
	rebuilt(t, s, 2, 2, 0)
	rebuilt(t, s, 2, 0, 0)
	if got := list(t, s, mainBranch, true, postgres.Position{}, 10); got[0].Snapshot == nil {
		t.Fatal("still incomplete")
	}
	h, _ = load(t, s)
	record(t, s, next(h, "after-upgrade", reviews.ReviewRecorded))
}

func TestListPagesThroughSeveralTargets(t *testing.T) {
	_, _, s := setup(t)
	random := rand.New(rand.NewPCG(1, 2))
	targets := []postgres.Target{{Repository: "a-b", Name: target}, {Repository: "a.b", Name: target}, {Repository: "B", Name: target}, {Repository: "B", Name: "refs/heads/next"}}
	want := map[reviews.Key]time.Time{}
	for i := range 60 {
		where := targets[random.IntN(len(targets))]
		// Few distinct times, so that most neighbors are ties.
		at := now.Add(time.Duration(random.IntN(4)) * time.Minute)
		k := reviews.Key{Repository: where.Repository, Change: fmt.Sprintf("%c%d", "xX_y"[i%4], i)}
		if k.Change[0] == '_' {
			k.Change = "0" + k.Change
		}
		record(t, s, createdAs(k.Repository, k.Change, where.Name, at))
		want[k] = at.Truncate(time.Microsecond)
	}
	record(t, s, createdAs("a-b", "hidden", "refs/heads/other", now))
	record(t, s, createdAs("c", "hidden", target, now))
	for _, limit := range []int{1, 7, 60, 100} {
		got := map[reviews.Key]time.Time{}
		var after postgres.Position
		for {
			page := list(t, s, targets, true, after, limit)
			for _, e := range page {
				k := reviews.Key{Repository: e.Repository, Change: e.Change}
				if _, twice := got[k]; twice {
					t.Fatalf("limit %d: %v is listed twice", limit, k)
				}
				if after != (postgres.Position{}) && e.UpdatedAt.After(after.UpdatedAt) {
					t.Fatalf("limit %d: %v is out of order", limit, k)
				}
				got[k], after = e.UpdatedAt, e.Position
			}
			if len(page) < limit {
				break
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("limit %d: %d of %d changes", limit, len(got), len(want))
		}
	}
	if got := list(t, s, nil, true, postgres.Position{}, 10); len(got) != 0 {
		t.Fatalf("no targets, but %+v", got)
	}
	if got := list(t, s, []postgres.Target{{Repository: `x","target":"y`, Name: `'; --`}}, true, postgres.Position{}, 10); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestReindexCorrectsAWrongIndex(t *testing.T) {
	_, owner, s := setup(t)
	fill(t, s)
	record(t, s, createdAs(repo, "second", target, now))
	record(t, s, createdAs(repo, "third", target, now))
	for name, statement := range map[string]string{
		"target":   `UPDATE goreecloud_review.change_index SET target = 'refs/heads/other' WHERE change = 'second'`,
		"status":   `UPDATE goreecloud_review.change_index SET open = false WHERE change = 'second'`,
		"time":     `UPDATE goreecloud_review.change_index SET updated_at = 'epoch' WHERE change = 'second'`,
		"snapshot": `UPDATE goreecloud_review.change_index SET snapshot = '{}' WHERE change = 'second'`,
		"missing":  `DELETE FROM goreecloud_review.change_index WHERE change = 'second'`,
		"version":  `UPDATE goreecloud_review.change_index SET version = 7 WHERE change = 'second'`,
	} {
		tamper(t, owner, statement)
		r, err := s.Reindex(t.Context())
		if err != nil || r.Corrected != 1 {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
	if got := list(t, s, mainBranch, true, postgres.Position{}, 10); len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	// Damage is reported, never papered over, and stops nothing else.
	tamper(t, owner, `DELETE FROM goreecloud_review.events WHERE change = 'change' AND sequence = 4`,
		`UPDATE goreecloud_review.change_index SET open = false WHERE change = 'third'`)
	r, err := s.Reindex(t.Context())
	if err != nil || r.Checked != 3 || r.Corrected != 1 || !reflect.DeepEqual(r.Damaged, []reviews.Key{{Repository: repo, Change: change}}) {
		t.Fatalf("%+v %v", r, err)
	}
	if got := list(t, s, mainBranch, true, postgres.Position{}, 10); len(got) != 3 {
		t.Fatalf("a damaged change left the list: %+v", got)
	}
}

func TestReindexBesideWriters(t *testing.T) {
	_, _, s := setup(t)
	record(t, s, created())
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 25 {
			h, _, err := s.Load(t.Context(), repo, change)
			if err == nil {
				_, err = s.Append(t.Context(), next(h, fmt.Sprint("event-", i), reviews.ReviewRecorded))
			}
			if err != nil {
				t.Error(err)
			}
		}
	})
	for range 25 {
		if _, err := s.Reindex(t.Context()); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	rebuilt(t, s, 1, 0, 0)
}

// A very large state is left out of the index, so that lists stay bounded.
func TestLargeStatesAreReadFromTheHistory(t *testing.T) {
	_, owner, s := setup(t)
	long := func(c string) string { return strings.Repeat(c, 200) }
	e := createdAs(long("r"), long("c"), long("t"), now)
	record(t, s, e)
	names := make([]string, 90)
	for i := range names {
		names[i] = fmt.Sprintf("actor-%s%s", strings.Repeat("a", 24), string([]byte{"bcdefghijk"[i/10], "bcdefghijk"[i%10]}))
		exe(t, owner, `INSERT INTO goreecloud_review.actors (actor_id, issuer, subject, display_name) VALUES ($1, 'https://issuer.example', $1, 'Many')`, names[i])
	}
	where := []postgres.Target{{Repository: long("r"), Name: long("t")}}
	for i, id := range names {
		h, _, err := s.Load(t.Context(), long("r"), long("c"))
		if err != nil {
			t.Fatal(err)
		}
		review := next(h, fmt.Sprint("review-", i), reviews.ReviewRecorded)
		review.Actor = id
		record(t, s, review)
	}
	if got := list(t, s, where, true, postgres.Position{}, 10); len(got) != 1 || got[0].Snapshot != nil {
		t.Fatalf("%d entries", len(got))
	}
	rebuilt(t, s, 1, 0, 0)
}

func TestRulesInvolvingSomeone(t *testing.T) {
	_, owner, s := setup(t)
	put := func(r rules.Rule, expected uint64) {
		t.Helper()
		if _, _, err := s.PutRule(t.Context(), r, expected, humanID); err != nil {
			t.Fatal(err)
		}
	}
	find := func(id string) (out []string) {
		t.Helper()
		found, err := s.RulesInvolving(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range found {
			out = append(out, fmt.Sprintf("%s %d", r.Policy.Repository, r.Policy.Version))
		}
		return out
	}
	first := rule()
	first.Readers[humanID] = true
	put(first, 0)
	second := rule()
	second.Policy.Repository = "repo-2"
	put(second, 0)
	for _, id := range []string{authorID, humanID, ciID} {
		if got := find(id); !reflect.DeepEqual(got, []string{"repo 1", "repo-2 1"}) {
			t.Fatalf("%s: %v", id, got)
		}
	}
	// Only the current version counts.
	first.Authors = map[string]bool{humanID: true}
	put(first, 1)
	if got := find(authorID); !reflect.DeepEqual(got, []string{"repo-2 1"}) {
		t.Fatalf("%v", got)
	}
	if got := find("actor-zzzzzzzzzzzzzzzzzzzzzzzzzz"); got != nil {
		t.Fatalf("%v", got)
	}
	for _, id := range []string{"", "actor-", "human", `"`} {
		if got, err := s.RulesInvolving(t.Context(), id); !errors.Is(err, postgres.ErrUnknownActor) || got != nil {
			t.Fatalf("%q: %v %v", id, got, err)
		}
	}
	tamper(t, owner, `UPDATE goreecloud_review.rules SET document = document || ' '::bytea WHERE repository = 'repo-2'`)
	if got, err := s.RulesInvolving(t.Context(), authorID); !errors.Is(err, reviews.ErrIntegrity) || got != nil {
		t.Fatalf("damaged rule: %v %v", got, err)
	}
}

func TestIndexAccess(t *testing.T) {
	name, owner, s := setup(t)
	fill(t, s)
	if err := postgres.GrantRoles(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	denied := func(role string, statements ...string) {
		t.Helper()
		db := open(t, name, role)
		for _, q := range statements {
			if _, err := db.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "42501") {
				t.Errorf("%s: %s: want insufficient_privilege, got %v", role, q, err)
			}
		}
	}
	denied("goreecloud_review_service", `DELETE FROM goreecloud_review.change_index`, `TRUNCATE goreecloud_review.change_index CASCADE`,
		`UPDATE goreecloud_review.change_index SET change = 'x'`)
	for _, role := range []string{"goreecloud_review_witness", "goreecloud_review_privacy"} {
		denied(role, `SELECT * FROM goreecloud_review.change_index`, `UPDATE goreecloud_review.change_index SET open = false`)
	}
	if err := s.CheckServiceLogin(t.Context()); err != nil {
		t.Fatal(err)
	}
	exe(t, owner, `GRANT DELETE ON goreecloud_review.change_index TO goreecloud_review_service`)
	if err := s.CheckServiceLogin(t.Context()); !errors.Is(err, postgres.ErrExcessiveAccess) {
		t.Fatal(err)
	}
}

// Set REVIEW_TEST_LIST_SIZE to measure a page among that many changes.
func TestListTime(t *testing.T) {
	size := os.Getenv("REVIEW_TEST_LIST_SIZE")
	if size == "" {
		size = "20000"
	}
	_, owner, s := setup(t)
	tx, err := owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{`SET LOCAL session_replication_role = replica`,
		`INSERT INTO goreecloud_review.change_index (repository, change, version, target, open, updated_at, snapshot)
			SELECT 'repo-' || n % 50, 'c' || n, 1, 'refs/heads/main', n % 10 = 0, timestamptz '2026-01-01Z' + n * interval '1 second', decode(repeat('20', 900), 'hex')
			FROM generate_series(1, ` + size + `) n`} {
		if _, err := tx.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exe(t, owner, `ANALYZE goreecloud_review.change_index`)
	targets := []postgres.Target{}
	for i := range 50 {
		targets = append(targets, postgres.Target{Repository: fmt.Sprint("repo-", i), Name: target})
	}
	var after postgres.Position
	for _, page := range []string{"first", "second", "third"} {
		start := time.Now()
		got := list(t, s, targets, true, after, 200)
		took := time.Since(start)
		t.Logf("%s page of %d among %s changes took %v", page, len(got), size, took)
		if len(got) != 200 || took > 2*time.Second {
			t.Fatalf("%d in %v", len(got), took)
		}
		after = got[199].Position
	}
}
