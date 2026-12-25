package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
	"github.com/GoreeCloud/review/server/store/postgres"
)

const (
	issuer = "https://identity.example/realms/personal"
	target = "refs/heads/main"
)

var (
	start = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ref   = Ref{"repo-1", "change-1"}
	headA = strings.Repeat("a", 40)
	headB = strings.Repeat("b", 40)
	base  = strings.Repeat("c", 40)
	merge = strings.Repeat("d", 40)
)

func id(n int) string       { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
func actor(s string) string { return "actor-" + s }

// memory is a Store with the real history rules but no database. before runs
// once just before an Append, to simulate a competing writer.
type memory struct {
	mu        sync.Mutex
	actors    map[[2]string]string
	histories map[Ref]*reviews.History
	before    func()
	appendErr error
	// indexed overrides what the index says; a nil snapshot means unknown.
	indexed map[Ref]*policies.Snapshot
	damaged map[Ref]bool
	loads   int
}

// List reads the true state of every history, ordered as the database does.
func (m *memory) List(_ context.Context, targets []postgres.Target, open bool, after postgres.Position, limit int) ([]postgres.Indexed, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	order := func(a, b postgres.Position) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), strings.Compare(b.Repository, a.Repository), strings.Compare(b.Change, a.Change))
	}
	var out []postgres.Indexed
	for ref, h := range m.histories {
		_, s := h.Snapshot()
		events := h.Events()
		e := postgres.Indexed{Position: postgres.Position{UpdatedAt: events[len(events)-1].At, Repository: ref.Repository, Change: ref.Change},
			Target: s.Revision.Target, Snapshot: &s}
		if claimed, ok := m.indexed[ref]; ok {
			e.Snapshot = claimed
		}
		if slices.Contains(targets, postgres.Target{Repository: ref.Repository, Name: e.Target}) && s.Open == open &&
			(after == postgres.Position{} || order(after, e.Position) < 0) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b postgres.Indexed) int { return order(a.Position, b.Position) })
	return out[:min(limit, len(out))], nil
}

func (m *memory) FindActor(_ context.Context, issuer, subject string) (string, error) {
	if id, ok := m.actors[[2]string{issuer, subject}]; ok {
		return id, nil
	}
	return "", postgres.ErrUnknownActor
}

func (m *memory) Actor(_ context.Context, id string) (postgres.Actor, error) {
	return postgres.Actor{ID: id, DisplayName: "Name " + id}, nil
}

func (m *memory) Load(_ context.Context, repository, change string, _ ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loads++
	if m.damaged[Ref{repository, change}] {
		return nil, reviews.Checkpoint{}, fmt.Errorf("%w: record 1", reviews.ErrIntegrity)
	}
	h := m.histories[Ref{repository, change}]
	if h == nil {
		return nil, reviews.Checkpoint{}, postgres.ErrNotFound
	}
	c, err := reviews.Replay(h.Events())
	return c, reviews.Checkpoint{}, err
}

func (m *memory) Append(_ context.Context, e reviews.Event) (postgres.Result, error) {
	if f := m.before; f != nil {
		m.before = nil
		f()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.appendErr != nil {
		return postgres.Result{}, m.appendErr
	}
	k := Ref{e.Revision.Repository, e.Revision.Change}
	h := m.histories[k]
	if h == nil {
		if e.Kind != reviews.Created {
			return postgres.Result{}, postgres.ErrNotFound
		}
		h, err := reviews.New(e)
		if err == nil {
			m.histories[k] = h
		}
		return postgres.Result{Head: reviews.Checkpoint{Version: 1}}, err
	}
	if events := h.Events(); e.ExpectedVersion < uint64(len(events)) && events[e.ExpectedVersion] == e {
		return postgres.Result{Head: reviews.Checkpoint{Version: e.ExpectedVersion + 1}, AlreadyRecorded: true}, nil
	}
	err := h.Append(e)
	return postgres.Result{Head: reviews.Checkpoint{Version: e.ExpectedVersion + 1}}, err
}

// logins maps "subject client person|service" tokens to callers and records the
// scope that was asked for.
type logins struct {
	err   error
	scope string
}

func (l *logins) Authenticate(_ context.Context, token, scope string) (Caller, error) {
	l.scope = scope
	if l.err != nil {
		return Caller{}, l.err
	}
	p := strings.Fields(token)
	if len(p) != 3 {
		return Caller{}, ErrUnauthenticated
	}
	return Caller{issuer, p[0], p[1], p[2] == "person"}, nil
}

type ruleSet map[string]Rule

func (r ruleSet) PutRule(_ context.Context, rule Rule, expected uint64, _ string) (uint64, bool, error) {
	key := rule.Policy.Repository + " " + rule.Policy.Target
	if _, err := rules.Encode(rule); err != nil {
		return 0, false, err
	}
	if r[key].Policy.Version != expected {
		return 0, false, reviews.ErrConflict
	}
	rule.Policy.Version = expected + 1
	r[key] = rule
	return expected + 1, false, nil
}

func (r ruleSet) RulesInvolving(_ context.Context, id string) ([]Rule, error) {
	var out []Rule
	for _, rule := range r {
		if rule.Involves(id) {
			out = append(out, rule)
		}
	}
	return out, nil
}

func (r ruleSet) Rule(_ context.Context, repository, target string) (Rule, error) {
	if rule, ok := r[repository+" "+target]; ok {
		return rule, nil
	}
	return Rule{}, postgres.ErrNotFound
}

const (
	author   = "author app person"
	reviewer = "reviewer app person"
	agent    = "agent bot service"
	ci       = "ci runner service"
	watcher  = "watcher sync service"
	reader   = "reader app person"
	outsider = "outsider app person"
	stranger = "stranger app person" // valid login, never enrolled
)

type world struct {
	*Service
	store *memory
	login *logins
	rules ruleSet
	now   time.Time
}

func newWorld() *world {
	w := &world{now: start, login: &logins{}, store: &memory{actors: map[[2]string]string{}, histories: map[Ref]*reviews.History{}}}
	for _, s := range []string{"author", "reviewer", "agent", "ci", "watcher", "reader", "outsider", "admin"} {
		w.store.actors[[2]string{issuer, s}] = actor(s)
	}
	w.rules = ruleSet{ref.Repository + " " + target: w.rule(1)}
	w.Service = &Service{Logins: w.login, Rules: w.rules, Store: w.store, HumanClients: map[string]bool{"app": true}, Administrators: map[string]bool{actor("admin"): true}, Now: func() time.Time { return w.now }}
	return w
}

func (w *world) rule(version uint64) Rule {
	return Rule{
		Policy: policies.Policy{Repository: ref.Repository, Target: target, Version: version, MinimumHumans: 1,
			Reviewers:      map[string]policies.ActorKind{actor("reviewer"): policies.Human, actor("agent"): policies.Agent},
			RequiredChecks: map[string]string{"tests": actor("ci")}, MaxEvidenceAge: time.Hour},
		Authors: map[string]bool{actor("author"): true}, Observers: map[string]bool{actor("watcher"): true}, Readers: map[string]bool{actor("reader"): true},
	}
}

func (w *world) open(t *testing.T) {
	t.Helper()
	if _, err := w.Open(t.Context(), author, openRequest()); err != nil {
		t.Fatal(err)
	}
}

func openRequest() OpenRequest {
	return OpenRequest{EventID: id(1), Ref: ref, Target: target, Head: headA, Base: base}
}

func (w *world) view(t *testing.T) View {
	t.Helper()
	v, err := w.View(t.Context(), reader, ref)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (w *world) candidate(t *testing.T, n int) {
	t.Helper()
	v := w.view(t)
	if _, err := w.ObserveCandidate(t.Context(), watcher, ObserveCandidateRequest{id(n), ref, v.CheckEpoch, v.Snapshot.Revision.Head, merge}); err != nil {
		t.Fatal(err)
	}
}

func (w *world) decision(t *testing.T, n int, state policies.ReviewState) DecisionRequest {
	v := w.view(t)
	return DecisionRequest{id(n), ref, v.ReviewEpoch, v.Snapshot.Revision.Head, state}
}

func (w *world) check(t *testing.T, n int, passed bool) CheckRequest {
	v := w.view(t)
	return CheckRequest{id(n), ref, v.CheckEpoch, v.Snapshot.Revision.Head, merge, "tests", passed}
}

func (w *world) events() []reviews.Event {
	if h := w.store.histories[ref]; h != nil {
		return h.Events()
	}
	return nil
}

func TestWholeReview(t *testing.T) {
	w := newWorld()
	w.open(t)
	if got := w.events()[0].Author; got != actor("author") {
		t.Fatal(got)
	}
	w.candidate(t, 2)
	if r, err := w.Decide(t.Context(), reviewer, w.decision(t, 3, policies.Approved)); err != nil || r != (Receipt{id(3), 3, false}) {
		t.Fatalf("%+v %v", r, err)
	}
	if w.view(t).Decision.Ready {
		t.Fatal("ready without checks")
	}
	if _, err := w.RecordCheck(t.Context(), ci, w.check(t, 4, true)); err != nil {
		t.Fatal(err)
	}
	v := w.view(t)
	if !v.Decision.Ready || v.Snapshot.Reviews[0].Actor != actor("reviewer") || v.Snapshot.Checks[0].Producer != actor("ci") {
		t.Fatalf("%+v", v)
	}
	if want := (map[string]string{actor("author"): "Name actor-author", actor("reviewer"): "Name actor-reviewer", actor("ci"): "Name actor-ci"}); !reflect.DeepEqual(v.Names, want) {
		t.Fatalf("%v", v.Names)
	}
	if _, err := w.ObserveStatus(t.Context(), watcher, ObserveStatusRequest{id(5), ref, v.ReviewEpoch, true, true, false}); err != nil {
		t.Fatal(err)
	}
	if w.view(t).Decision.Ready {
		t.Fatal("draft is ready")
	}
}

// Every operation must ask for exactly its own scope and stop at a bad login.
func TestEveryOperationNeedsItsOwnScope(t *testing.T) {
	calls := map[string]func(*world, string) error{
		ScopeAuthor: func(w *world, k string) error { _, err := w.Open(t.Context(), k, openRequest()); return err },
		ScopeRead:   func(w *world, k string) error { _, err := w.View(t.Context(), k, ref); return err },
		ScopeReview: func(w *world, k string) error {
			_, err := w.Decide(t.Context(), k, DecisionRequest{id(9), ref, 1, headA, policies.Approved})
			return err
		},
		ScopeCheck: func(w *world, k string) error {
			_, err := w.RecordCheck(t.Context(), k, CheckRequest{id(9), ref, 1, headA, merge, "tests", true})
			return err
		},
		ScopeObserve: func(w *world, k string) error {
			_, err := w.ObserveStatus(t.Context(), k, ObserveStatusRequest{id(9), ref, 1, false, false, false})
			return errors.Join(err, func() error {
				_, err := w.ObserveRevision(t.Context(), k, ObserveRevisionRequest{id(9), ref, 1, headB, base})
				return err
			}(), func() error {
				_, err := w.ObserveCandidate(t.Context(), k, ObserveCandidateRequest{id(9), ref, 1, headA, merge})
				return err
			}())
		},
	}
	for scope, call := range calls {
		for _, want := range []error{ErrUnauthenticated, ErrForbidden, ErrUnavailable} {
			w := newWorld()
			w.open(t)
			w.login.err = want
			if err := call(w, author); !errors.Is(err, want) || w.login.scope != scope {
				t.Errorf("%s: %v, asked for %s", scope, err, w.login.scope)
			}
			if len(w.events()) != 1 {
				t.Errorf("%s: refused login wrote an event", scope)
			}
		}
		w := newWorld()
		w.open(t)
		if err := call(w, stranger); !errors.Is(err, ErrForbidden) || len(w.events()) != 1 {
			t.Errorf("%s: stranger: %v", scope, err)
		}
		// Enrolled, but with no part in this change.
		if err := call(w, outsider); !errors.Is(err, ErrNotFound) || len(w.events()) != 1 {
			t.Errorf("%s: outsider: %v", scope, err)
		}
	}
}

func TestWhoMayDecide(t *testing.T) {
	for name, c := range map[string]struct {
		token string
		want  error
	}{
		"human":                         {reviewer, nil},
		"agent as agent":                {agent, nil},
		"human through another client":  {"reviewer assistant person", ErrForbidden},
		"service holding a human's ID":  {"reviewer app service", ErrForbidden},
		"person holding an agent's ID":  {"agent app person", ErrForbidden},
		"author":                        {author, ErrForbidden},
		"check producer":                {ci, ErrForbidden},
		"observer":                      {watcher, ErrForbidden},
		"reader":                        {reader, ErrForbidden},
		"same subject at other issuers": {"", ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.open(t)
			w.candidate(t, 2)
			if _, err := w.RecordCheck(t.Context(), ci, w.check(t, 3, true)); err != nil {
				t.Fatal(err)
			}
			q := w.decision(t, 4, policies.Approved)
			if c.token == "" {
				w.Logins = foreign{}
			}
			if _, err := w.Decide(t.Context(), c.token, q); !errors.Is(err, c.want) {
				t.Fatalf("got %v", err)
			}
			w.Logins = w.login
			// Only the human's own decision satisfies the human requirement.
			if ready := w.view(t).Decision.Ready; ready != (name == "human") {
				t.Fatalf("ready = %v", ready)
			}
		})
	}
}

type foreign struct{}

func (foreign) Authenticate(context.Context, string, string) (Caller, error) {
	return Caller{"https://identity.example/realms/other", "reviewer", "app", true}, nil
}

func TestWhoMayReportChecksAndObserve(t *testing.T) {
	for _, token := range []string{author, reviewer, agent, watcher, reader, "ci runner person"} {
		w := newWorld()
		w.open(t)
		w.candidate(t, 2)
		if _, err := w.RecordCheck(t.Context(), token, w.check(t, 3, true)); !errors.Is(err, ErrForbidden) {
			t.Errorf("check by %s: %v", token, err)
		}
	}
	for _, token := range []string{author, reviewer, agent, ci, reader, "watcher sync person"} {
		w := newWorld()
		w.open(t)
		if _, err := w.ObserveRevision(t.Context(), token, ObserveRevisionRequest{id(2), ref, 1, headB, base}); !errors.Is(err, ErrForbidden) {
			t.Errorf("revision by %s: %v", token, err)
		}
	}
	w := newWorld()
	w.open(t)
	w.candidate(t, 2)
	q := w.check(t, 3, true)
	q.Name = "unlisted"
	if _, err := w.RecordCheck(t.Context(), ci, q); !errors.Is(err, ErrForbidden) {
		t.Errorf("unlisted check: %v", err)
	}
	for _, token := range []string{reviewer, agent, ci, watcher, reader} {
		if _, err := newWorld().Open(t.Context(), token, openRequest()); !errors.Is(err, ErrForbidden) {
			t.Errorf("open by %s: %v", token, err)
		}
	}
}

func TestReplayedRequestChangesNothing(t *testing.T) {
	w := newWorld()
	w.open(t)
	w.candidate(t, 2)
	approve, check := w.decision(t, 3, policies.Approved), w.check(t, 4, true)
	status := ObserveStatusRequest{id(5), ref, 1, true, false, true}
	calls := []func() (Receipt, error){
		func() (Receipt, error) { return w.Open(t.Context(), author, openRequest()) },
		func() (Receipt, error) {
			return w.ObserveCandidate(t.Context(), watcher, ObserveCandidateRequest{id(2), ref, 1, headA, merge})
		},
		func() (Receipt, error) { return w.Decide(t.Context(), reviewer, approve) },
		func() (Receipt, error) { return w.RecordCheck(t.Context(), ci, check) },
		func() (Receipt, error) { return w.ObserveStatus(t.Context(), watcher, status) },
		func() (Receipt, error) {
			return w.ObserveRevision(t.Context(), watcher, ObserveRevisionRequest{id(6), ref, 5, headB, base})
		},
	}
	for i, call := range calls {
		if _, err := call(); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	before := w.events()
	if len(before) != 6 {
		t.Fatal(len(before))
	}
	// Later, and under a newer policy, each request still resolves to the event
	// it stored and stays where it was. An old approval is not revived.
	w.now = w.now.Add(time.Minute)
	w.rules[ref.Repository+" "+target] = w.rule(2)
	for i, call := range calls {
		if r, err := call(); err != nil || r != (Receipt{id(i + 1), uint64(i + 1), true}) {
			t.Errorf("replay %d: %+v %v", i, r, err)
		}
	}
	if !reflect.DeepEqual(before, w.events()) {
		t.Fatal("replay changed the history")
	}
	if len(w.view(t).Snapshot.Reviews) != 0 {
		t.Fatal("replay revived an approval")
	}
}

func TestEventIDCannotBeReused(t *testing.T) {
	w := newWorld()
	w.open(t)
	q := w.decision(t, 3, policies.Approved)
	if _, err := w.Decide(t.Context(), reviewer, q); err != nil {
		t.Fatal(err)
	}
	before := w.events()
	changed := q
	changed.State = policies.ChangesRequested
	if _, err := w.Decide(t.Context(), reviewer, changed); !errors.Is(err, ErrConflict) {
		t.Errorf("different content: %v", err)
	}
	if _, err := w.Decide(t.Context(), agent, q); !errors.Is(err, ErrConflict) {
		t.Errorf("different caller: %v", err)
	}
	if _, err := w.ObserveStatus(t.Context(), watcher, ObserveStatusRequest{q.EventID, ref, 1, false, false, false}); !errors.Is(err, ErrConflict) {
		t.Errorf("different operation: %v", err)
	}
	again := openRequest()
	again.EventID = id(8)
	if _, err := w.Open(t.Context(), author, again); !errors.Is(err, ErrConflict) {
		t.Errorf("second open: %v", err)
	}
	again = openRequest()
	again.Head = headB
	if _, err := w.Open(t.Context(), author, again); !errors.Is(err, ErrConflict) {
		t.Errorf("altered open: %v", err)
	}
	if !reflect.DeepEqual(before, w.events()) {
		t.Fatal("history changed")
	}
}

func TestEvidenceForAnOlderStateIsRefused(t *testing.T) {
	w := newWorld()
	w.open(t)
	w.candidate(t, 2)
	approve, check := w.decision(t, 10, policies.Approved), w.check(t, 11, true)
	candidate := ObserveCandidateRequest{id(12), ref, w.view(t).CheckEpoch, headA, strings.Repeat("e", 40)}
	status := ObserveStatusRequest{id(13), ref, 1, false, false, false}
	revision := ObserveRevisionRequest{id(14), ref, 1, strings.Repeat("f", 40), base}
	if _, err := w.ObserveRevision(t.Context(), watcher, ObserveRevisionRequest{id(3), ref, 1, headB, base}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ObserveRevision(t.Context(), watcher, ObserveRevisionRequest{id(4), ref, 3, headA, base}); err != nil {
		t.Fatal(err)
	}
	// The head is back where it was, so only the epoch shows the difference.
	for name, call := range map[string]func() error{
		"approval":  func() error { _, err := w.Decide(t.Context(), reviewer, approve); return err },
		"check":     func() error { _, err := w.RecordCheck(t.Context(), ci, check); return err },
		"candidate": func() error { _, err := w.ObserveCandidate(t.Context(), watcher, candidate); return err },
		"status":    func() error { _, err := w.ObserveStatus(t.Context(), watcher, status); return err },
		"revision":  func() error { _, err := w.ObserveRevision(t.Context(), watcher, revision); return err },
	} {
		if err := call(); !errors.Is(err, ErrStale) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A current epoch does not excuse naming other commits.
	q := w.decision(t, 15, policies.Approved)
	q.Head = headB
	if _, err := w.Decide(t.Context(), reviewer, q); !errors.Is(err, ErrStale) {
		t.Errorf("wrong head: %v", err)
	}
	if len(w.events()) != 4 {
		t.Fatal("stale evidence was stored")
	}
}

func TestNewPolicyNeedsNewEvidence(t *testing.T) {
	w := newWorld()
	w.open(t)
	w.candidate(t, 9)
	w.rules[ref.Repository+" "+target] = w.rule(2)
	if _, err := w.Decide(t.Context(), reviewer, w.decision(t, 2, policies.Approved)); !errors.Is(err, ErrStale) {
		t.Fatalf("review under the old policy: %v", err)
	}
	if v := w.view(t); v.Decision.Ready || v.Decision.Reasons[0] != "policy_context_mismatch" {
		t.Fatalf("%+v", v.Decision)
	}
	if _, err := w.ObserveRevision(t.Context(), watcher, ObserveRevisionRequest{id(3), ref, 1, headA, base}); err != nil {
		t.Fatal(err)
	}
	if got := w.view(t).Snapshot.Revision.PolicyVersion; got != 2 {
		t.Fatal(got)
	}
	if _, err := w.Decide(t.Context(), reviewer, w.decision(t, 4, policies.Approved)); err != nil {
		t.Fatal(err)
	}
	// Losing a role takes effect immediately, even mid-review.
	r := w.rule(2)
	r.Policy.Reviewers = map[string]policies.ActorKind{actor("agent"): policies.Agent}
	w.rules[ref.Repository+" "+target] = r
	if _, err := w.Decide(t.Context(), reviewer, w.decision(t, 5, policies.Approved)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed reviewer: %v", err)
	}
}

func TestUnrelatedEventsDoNotDisturbADecision(t *testing.T) {
	w := newWorld()
	w.open(t)
	w.candidate(t, 2)
	check, approve := w.check(t, 3, true), w.decision(t, 4, policies.Approved)
	w.store.before = func() {
		if _, err := w.RecordCheck(t.Context(), ci, check); err != nil {
			t.Error(err)
		}
	}
	if r, err := w.Decide(t.Context(), reviewer, approve); err != nil || r.Version != 4 {
		t.Fatalf("%+v %v", r, err)
	}
	// If the competing event is a new commit, the decision must not land.
	approve = w.decision(t, 5, policies.Approved)
	w.store.before = func() {
		if _, err := w.ObserveRevision(t.Context(), watcher, ObserveRevisionRequest{id(6), ref, 1, headB, base}); err != nil {
			t.Error(err)
		}
	}
	if _, err := w.Decide(t.Context(), reviewer, approve); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	// The same creation request sent twice at once is one creation.
	w = newWorld()
	w.store.before = func() { w.now = w.now.Add(time.Second); w.open(t) }
	if r, err := w.Open(t.Context(), author, openRequest()); err != nil || !r.AlreadyRecorded || len(w.events()) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	w.store.appendErr = reviews.ErrConflict
	if _, err := w.Decide(t.Context(), reviewer, w.decision(t, 7, policies.Approved)); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}

func TestErrorsKeepTheirMeaning(t *testing.T) {
	for stored, want := range map[error]error{
		postgres.ErrOutcomeUnknown: postgres.ErrOutcomeUnknown,
		reviews.ErrIntegrity:       reviews.ErrIntegrity,
		reviews.ErrLimit:           reviews.ErrLimit,
		reviews.ErrDuplicate:       ErrConflict,
		postgres.ErrUnknownActor:   ErrForbidden,
	} {
		w := newWorld()
		w.open(t)
		w.store.appendErr = stored
		if r, err := w.Decide(t.Context(), reviewer, w.decision(t, 2, policies.Approved)); !errors.Is(err, want) || r != (Receipt{}) {
			t.Errorf("%v became %v", stored, err)
		}
	}
}

func TestInvalidRequests(t *testing.T) {
	w := newWorld()
	for _, bad := range []string{"", "Approve by Jordan", strings.ToUpper("0000000a-0000-4000-8000-000000000000"), id(1) + "\n"} {
		q := openRequest()
		q.EventID = bad
		if _, err := w.Open(t.Context(), author, q); !errors.Is(err, ErrInvalid) {
			t.Errorf("event ID %q: %v", bad, err)
		}
	}
	q := openRequest()
	q.Head = "main"
	if _, err := w.Open(t.Context(), author, q); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad head: %v", err)
	}
	q = openRequest()
	q.Target = "refs/heads/unmanaged"
	if _, err := w.Open(t.Context(), author, q); !errors.Is(err, ErrNotFound) {
		t.Errorf("unmanaged target: %v", err)
	}
	w.open(t)
	d := w.decision(t, 2, "maybe")
	if _, err := w.Decide(t.Context(), reviewer, d); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown state: %v", err)
	}
	d.EventID, d.State = "x", policies.Approved
	if _, err := w.Decide(t.Context(), reviewer, d); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad event ID: %v", err)
	}
	if _, err := w.View(t.Context(), reader, Ref{"repo-1", "missing"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing change: %v", err)
	}
	if _, err := w.View(t.Context(), "", ref); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("no login: %v", err)
	}
	broken := w.rule(1)
	broken.Policy.Target = "refs/heads/other"
	w.rules[ref.Repository+" "+target] = broken
	if _, err := w.View(t.Context(), reader, ref); !errors.Is(err, ErrMisconfigured) {
		t.Errorf("rule for another branch: %v", err)
	}
}

func TestHistoryNeverRunsBackward(t *testing.T) {
	w := newWorld()
	w.open(t)
	w.now = w.now.Add(-time.Second)
	if _, err := w.Decide(t.Context(), reviewer, w.decision(t, 2, policies.Approved)); err != nil {
		t.Fatalf("slightly slow clock: %v", err)
	}
	if e := w.events(); !e[1].At.Equal(e[0].At) {
		t.Fatal(e[1].At)
	}
}

func TestOnlyAdministratorsManageRules(t *testing.T) {
	const admin = "admin app person"
	w := newWorld()
	next := w.rule(1)
	next.Authors[actor("agent")] = true
	for _, token := range []string{author, reviewer, agent, ci, watcher, reader, outsider, stranger, "admin app service", "admin assistant person"} {
		if _, _, err := w.SetRule(t.Context(), token, next, 1); !errors.Is(err, ErrForbidden) {
			t.Errorf("rule changed by %s: %v", token, err)
		}
		if _, err := w.Rule(t.Context(), token, ref.Repository, target); !errors.Is(err, ErrForbidden) {
			t.Errorf("rule read by %s: %v", token, err)
		}
	}
	if _, _, err := w.SetRule(t.Context(), admin, next, 0); !errors.Is(err, ErrStale) {
		t.Errorf("outdated change: %v", err)
	}
	broken := next
	broken.Policy.MinimumHumans = 9
	if _, _, err := w.SetRule(t.Context(), admin, broken, 1); !errors.Is(err, ErrInvalid) {
		t.Errorf("impossible rule: %v", err)
	}
	if v, _, err := w.SetRule(t.Context(), admin, next, 1); err != nil || v != 2 || w.login.scope != ScopeWriteRule {
		t.Fatalf("%d %v %s", v, err, w.login.scope)
	}
	if r, err := w.Rule(t.Context(), admin, ref.Repository, target); err != nil || !r.Authors[actor("agent")] || r.Policy.Version != 2 || w.login.scope != ScopeReadRule {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := w.Rule(t.Context(), admin, ref.Repository, "refs/heads/other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unmanaged target: %v", err)
	}
	// An administrator has no part in reviews unless a rule says so.
	w.open(t)
	if _, err := w.View(t.Context(), admin, ref); !errors.Is(err, ErrNotFound) {
		t.Errorf("administrator reads any change: %v", err)
	}
}
