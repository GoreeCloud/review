package ingest

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
)

// add stores a change by the author and returns its history.
func (w *world) add(t *testing.T, ref Ref, target string, at time.Time) *reviews.History {
	t.Helper()
	h, err := reviews.New(reviews.Event{ID: "e1", Kind: reviews.Created, At: at, Author: actor("author"), Open: true, Revision: policies.Revision{
		Repository: ref.Repository, Change: ref.Change, Target: target, Head: headA, Base: base, PolicyVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	w.store.histories[ref] = h
	return h
}

func (w *world) apply(t *testing.T, h *reviews.History, kind reviews.Kind, edit func(*reviews.Event)) {
	t.Helper()
	v, reviewEpoch, checkEpoch, s := h.Context()
	events := h.Events()
	e := reviews.Event{ID: fmt.Sprint("e", v+1), Kind: kind, At: events[len(events)-1].At, ExpectedVersion: v, Revision: s.Revision}
	switch kind {
	case reviews.ReviewRecorded:
		e.EvidenceEpoch, e.Actor = reviewEpoch, actor("reviewer")
	case reviews.CheckRecorded:
		e.EvidenceEpoch, e.Candidate, e.CheckName, e.Producer = checkEpoch, s.Candidate, "tests", actor("ci")
	}
	edit(&e)
	if err := h.Append(e); err != nil {
		t.Fatal(err)
	}
}

func approve(e *reviews.Event)   { e.ReviewState = policies.Approved }
func closeIt(e *reviews.Event)   { e.Open = false }
func draft(e *reviews.Event)     { e.Open, e.Draft = true, true }
func candidate(e *reviews.Event) { e.Candidate = merge }
func pass(e *reviews.Event)      { e.Passed = true }

// all reads every page of a list.
func (w *world) all(t *testing.T, token string, kind ListKind) []Listed {
	t.Helper()
	var out []Listed
	q := ListRequest{List: kind}
	for range 1000 {
		w.store.loads = 0
		p, err := w.List(t.Context(), token, q)
		if err != nil {
			t.Fatal(err)
		}
		if p.Changes == nil || len(p.Changes) > pageSize || w.store.loads > maxReads {
			t.Fatalf("page of %d after %d reads", len(p.Changes), w.store.loads)
		}
		out = append(out, p.Changes...)
		if p.Next == "" {
			return out
		}
		q.After = p.Next
	}
	t.Fatal("the list never ends")
	return nil
}

func TestListShowsOnlyChangesTheCallerHasAPartIn(t *testing.T) {
	w := newWorld()
	w.add(t, ref, target, start)
	w.add(t, Ref{"repo-2", "secret"}, target, start) // governed, but by a rule without them
	other := w.rule(1)
	other.Policy.Repository = "repo-2"
	other.Policy.Reviewers = map[string]policies.ActorKind{actor("outsider"): policies.Human}
	other.Policy.RequiredChecks = map[string]string{"tests": actor("outsider")}
	other.Authors, other.Observers, other.Readers = nil, nil, nil
	w.rules["repo-2 "+target] = other
	w.add(t, Ref{"repo-3", "ungoverned"}, target, start)
	w.add(t, Ref{ref.Repository, "other-branch"}, "refs/heads/private", start)

	seen := func(token string) (out []string) {
		for _, kind := range []ListKind{ListWaiting, ListOthers, ListClosed} {
			for _, c := range w.all(t, token, kind) {
				out = append(out, c.Repository+"/"+c.Change)
			}
		}
		return out
	}
	for _, token := range []string{author, reviewer, agent, ci, watcher, reader} {
		if got := seen(token); !slices.Equal(got, []string{"repo-1/change-1"}) {
			t.Errorf("%s: %v", token, got)
		}
	}
	if got := seen(outsider); !slices.Equal(got, []string{"repo-2/secret"}) {
		t.Errorf("outsider: %v", got)
	}
	// Losing one's part takes effect at once.
	rule := w.rule(2)
	delete(rule.Policy.Reviewers, actor("agent"))
	w.rules[ref.Repository+" "+target] = rule
	if got := seen(agent); len(got) != 0 {
		t.Errorf("after removal: %v", got)
	}
	// A store that selects too much is not believed.
	w.Service.Rules = tooWide{w.rules}
	if got := seen(agent); len(got) != 0 {
		t.Errorf("a rule without the caller was used: %v", got)
	}
}

type tooWide struct{ ruleSet }

func (r tooWide) RulesInvolving(ctx context.Context, _ string) ([]Rule, error) {
	var out []Rule
	for _, rule := range r.ruleSet {
		out = append(out, rule)
	}
	return out, nil
}

func TestListNeedsALogin(t *testing.T) {
	for _, want := range []error{ErrUnauthenticated, ErrInsufficientScope, ErrUnavailable} {
		w := newWorld()
		w.login.err = want
		if p, err := w.List(t.Context(), reader, ListRequest{List: ListOthers}); !errors.Is(err, want) || p.Changes != nil || w.login.scope != ScopeRead {
			t.Errorf("%v: %v %+v, asked for %s", want, err, p, w.login.scope)
		}
	}
	w := newWorld()
	if _, err := w.List(t.Context(), stranger, ListRequest{List: ListOthers}); !errors.Is(err, ErrForbidden) {
		t.Error(err)
	}
}

// Every change must be in exactly one list, in order, and must look the same as
// when it is opened.
func TestListsAreCompleteAndAgreeWithView(t *testing.T) {
	w := newWorld()
	random := rand.New(rand.NewPCG(3, 5))
	const total = 450 // more than one scan
	readyCount := 0
	for i := range total {
		// Many share a time, so ties must page correctly too.
		h := w.add(t, Ref{ref.Repository, fmt.Sprintf("c%03d", i)}, target, start.Add(-time.Duration(random.IntN(80))*time.Minute))
		switch random.IntN(6) {
		case 0:
			w.apply(t, h, reviews.StatusChanged, closeIt)
		case 1:
			w.apply(t, h, reviews.StatusChanged, draft)
		case 2:
			w.apply(t, h, reviews.ReviewRecorded, approve)
		case 3, 4:
			w.apply(t, h, reviews.CandidateChanged, candidate)
			w.apply(t, h, reviews.ReviewRecorded, approve)
			w.apply(t, h, reviews.CheckRecorded, pass)
		}
		if random.IntN(3) == 0 { // the index does not know
			if w.store.indexed == nil {
				w.store.indexed = map[Ref]*policies.Snapshot{}
			}
			w.store.indexed[Ref{ref.Repository, fmt.Sprintf("c%03d", i)}] = nil
		}
	}
	for _, token := range []string{reviewer, author, ci, watcher, reader} {
		found := map[string]ListKind{}
		for _, kind := range []ListKind{ListWaiting, ListOthers, ListClosed} {
			var last time.Time
			for i, c := range w.all(t, token, kind) {
				if _, twice := found[c.Change]; twice {
					t.Fatalf("%s: %s is listed twice", token, c.Change)
				}
				found[c.Change] = kind
				if i > 0 && c.UpdatedAt.After(last) {
					t.Fatalf("%s: %s is out of order", token, c.Change)
				}
				last = c.UpdatedAt
				if (kind == ListWaiting) != (len(c.Waiting) > 0) || (kind == ListClosed) != !c.Snapshot.Open {
					t.Fatalf("%s: %+v is in %s", token, c, kind)
				}
				v, err := w.View(t.Context(), token, c.Ref)
				if err != nil || !reflect.DeepEqual(v.Decision, c.Decision) || !reflect.DeepEqual(v.Snapshot, c.Snapshot) || v.Version != c.Version ||
					c.AuthorName != v.Names[c.Snapshot.Author] {
					t.Fatalf("%s: listed %+v, viewed %+v (%v)", token, c, v, err)
				}
				if c.Decision.Ready {
					readyCount++
				}
			}
		}
		if len(found) != total {
			t.Fatalf("%s: %d of %d changes are listed", token, len(found), total)
		}
	}
	if readyCount == 0 {
		t.Fatal("no ready change was tested")
	}
}

// The index only selects. Whatever it claims, people see the verified history.
func TestWrongIndexCannotMislead(t *testing.T) {
	w := newWorld()
	h := w.add(t, ref, target, start)
	_, waiting := h.Snapshot()
	w.apply(t, h, reviews.CandidateChanged, candidate)
	w.apply(t, h, reviews.ReviewRecorded, approve)
	w.apply(t, h, reviews.CheckRecorded, pass)
	_, ready := h.Snapshot()
	w.apply(t, h, reviews.ReviewRecorded, func(e *reviews.Event) { e.ReviewState = policies.ChangesRequested })

	w.store.indexed = map[Ref]*policies.Snapshot{ref: &ready}
	if got := w.all(t, reviewer, ListOthers); len(got) != 1 || got[0].Decision.Ready || !slices.Contains(got[0].Decision.Reasons, "changes_requested") {
		t.Fatalf("the index was believed: %+v", got)
	}
	w.store.indexed[ref] = &waiting
	if got := w.all(t, reviewer, ListWaiting); len(got) != 0 {
		t.Fatalf("the index was believed: %+v", got)
	}

	w.store.damaged = map[Ref]bool{ref: true}
	w.add(t, Ref{ref.Repository, "healthy"}, target, start)
	got := w.all(t, reviewer, ListWaiting)
	if len(got) != 2 || !got[1].Damaged && !got[0].Damaged {
		t.Fatalf("damage must be shown and must not hide the rest: %+v", got)
	}
	for _, c := range got {
		if c.Damaged && (c.Decision.Ready || c.Waiting == nil || c.Ref != ref) {
			t.Fatalf("%+v", c)
		}
	}
}

// A change that waits behind many that do not must still be found, across pages
// that hold nothing.
func TestListReachesChangesBehindManyOthers(t *testing.T) {
	w := newWorld()
	for i := range 2*maxScan + 1 {
		h := w.add(t, Ref{ref.Repository, fmt.Sprintf("draft-%d", i)}, target, start)
		w.apply(t, h, reviews.StatusChanged, draft)
	}
	w.add(t, ref, target, start.Add(-time.Hour))
	first, err := w.List(t.Context(), reviewer, ListRequest{List: ListWaiting})
	if err != nil || len(first.Changes) != 0 || first.Next == "" {
		t.Fatalf("%+v %v", first, err)
	}
	if got := w.all(t, reviewer, ListWaiting); len(got) != 1 || got[0].Ref != ref {
		t.Fatalf("%+v", got)
	}
}

// justClosed returns closed changes as open ones, like an index read a moment
// before they closed.
type justClosed struct{ *memory }

func (m justClosed) List(ctx context.Context, targets []postgres.Target, open bool, after postgres.Position, limit int) ([]postgres.Indexed, error) {
	list, err := m.memory.List(ctx, targets, false, after, limit)
	for i := range list {
		list[i].Snapshot = nil
	}
	return list, err
}

func TestChangeThatJustClosedIsNotListedAsOpen(t *testing.T) {
	w := newWorld()
	w.apply(t, w.add(t, ref, target, start), reviews.StatusChanged, closeIt)
	w.Service.Store = justClosed{w.store}
	for _, kind := range []ListKind{ListWaiting, ListOthers} {
		if got := w.all(t, reviewer, kind); len(got) != 0 {
			t.Fatalf("%s: %+v", kind, got)
		}
	}
}

// movedTarget claims that a change belongs to a branch the caller may see.
type movedTarget struct{ *memory }

func (m movedTarget) List(ctx context.Context, targets []postgres.Target, open bool, after postgres.Position, limit int) ([]postgres.Indexed, error) {
	list, err := m.memory.List(ctx, []postgres.Target{{Repository: ref.Repository, Name: "refs/heads/private"}}, open, after, limit)
	for i := range list {
		list[i].Target = target
	}
	return list, err
}

func TestIndexCannotMoveAChangeToAnotherRule(t *testing.T) {
	w := newWorld()
	w.add(t, Ref{ref.Repository, "private"}, "refs/heads/private", start)
	w.Service.Store = movedTarget{w.store}
	for _, kind := range []ListKind{ListWaiting, ListOthers} {
		if got := w.all(t, reviewer, kind); len(got) != 0 {
			t.Fatalf("shown under another rule: %+v", got)
		}
	}
}

func TestPositions(t *testing.T) {
	w := newWorld()
	good := postgres.Position{UpdatedAt: start.Add(123456 * time.Microsecond), Repository: "repo", Change: "c"}
	if got, ok := parsePosition(formatPosition(good)); !ok || got != good {
		t.Fatalf("%+v", got)
	}
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for _, bad := range []string{"x", "!", encode("1 repo"), encode("1 repo c d"), encode("x repo c"), encode("-1 repo c"),
		encode("253402300800000000 repo c"), encode("1 re\x00po c"), encode("1  c"), encode("1 repo ")} {
		if _, err := w.List(t.Context(), reader, ListRequest{ListOthers, bad}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, kind := range []ListKind{"", "all", "Waiting"} {
		if _, err := w.List(t.Context(), reader, ListRequest{List: kind}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", kind, err)
		}
	}
}
