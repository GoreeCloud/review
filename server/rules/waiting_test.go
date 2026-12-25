package rules

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
)

var began = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func object(c string) string { return strings.Repeat(c, 40) }

func waitingRule(minimum int) Rule {
	return Rule{Policy: policies.Policy{Repository: "repo", Target: "refs/heads/main", Version: 1, MinimumHumans: minimum, MaxEvidenceAge: time.Hour,
		Reviewers:      map[string]policies.ActorKind{"ann": policies.Human, "bob": policies.Human, "cat": policies.Human, "bot": policies.Agent},
		RequiredChecks: map[string]string{"tests": "ci", "lint": "ci2"}},
		Authors: map[string]bool{"author": true, "ann": true}, Observers: map[string]bool{"sync": true}, Readers: map[string]bool{"reader": true}}
}

// story builds histories with the real rules.
type story struct {
	t   *testing.T
	h   *reviews.History
	now time.Time
	n   int
}

func begin(t *testing.T, author string) *story {
	t.Helper()
	h, err := reviews.New(reviews.Event{ID: "e0", Kind: reviews.Created, At: began, Author: author, Open: true, Revision: policies.Revision{
		Repository: "repo", Change: "c", Target: "refs/heads/main", Head: object("a"), Base: object("b"), PolicyVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return &story{t: t, h: h, now: began}
}

func (s *story) try(kind reviews.Kind, edit func(*reviews.Event)) error {
	v, reviewEpoch, checkEpoch, snapshot := s.h.Context()
	s.n++
	e := reviews.Event{ID: fmt.Sprint("e", s.n), Kind: kind, At: s.now, ExpectedVersion: v, Revision: snapshot.Revision}
	switch kind {
	case reviews.ReviewRecorded:
		e.EvidenceEpoch = reviewEpoch
	case reviews.CheckRecorded:
		e.EvidenceEpoch, e.Candidate = checkEpoch, snapshot.Candidate
	}
	edit(&e)
	return s.h.Append(e)
}

func (s *story) do(kind reviews.Kind, edit func(*reviews.Event)) {
	s.t.Helper()
	if err := s.try(kind, edit); err != nil {
		s.t.Fatal(err)
	}
}

func (s *story) review(actor string, state policies.ReviewState) {
	s.t.Helper()
	s.do(reviews.ReviewRecorded, func(e *reviews.Event) { e.Actor, e.ReviewState = actor, state })
}

func (s *story) check(name, producer string, passed bool) {
	s.t.Helper()
	s.do(reviews.CheckRecorded, func(e *reviews.Event) { e.CheckName, e.Producer, e.Passed = name, producer, passed })
}

func (s *story) push(head string) {
	s.t.Helper()
	s.do(reviews.RevisionChanged, func(e *reviews.Event) { e.Revision.Head = object(head) })
}

func (s *story) candidate(c string) {
	s.t.Helper()
	s.do(reviews.CandidateChanged, func(e *reviews.Event) { e.Candidate = object(c) })
}

func (s *story) status(open, draft, conflicted bool) {
	s.t.Helper()
	s.do(reviews.StatusChanged, func(e *reviews.Event) { e.Open, e.Draft, e.Conflicted = open, draft, conflicted })
}

var everyone = []string{"ann", "author", "bob", "bot", "cat", "ci", "ci2", "reader", "stranger", "sync"}

// expect names everyone the change waits for; anyone else must have nothing to do.
func (s *story) expect(r Rule, want string) {
	s.t.Helper()
	_, snapshot := s.h.Snapshot()
	var got []string
	for _, actor := range everyone {
		tasks := r.Waiting(snapshot, actor, s.now)
		if tasks == nil {
			s.t.Fatal("nil list")
		}
		if len(tasks) > 0 {
			got = append(got, actor+":"+strings.Join(tasks, "+"))
		}
	}
	if g := strings.Join(got, " "); g != want {
		s.t.Fatalf("waiting for %q, want %q", g, want)
	}
}

func TestWhoseTurnItIs(t *testing.T) {
	r := waitingRule(1)
	s := begin(t, "author")
	s.expect(r, "ann:review bob:review bot:review cat:review sync:observe")
	s.candidate("c")
	s.expect(r, "ann:review bob:review bot:review cat:review ci:check ci2:check")
	s.review("bot", policies.Approved) // never counts as human
	s.review("ann", policies.Approved)
	s.check("lint", "ci2", true)
	s.expect(r, "ci:check")
	s.check("tests", "ci", false)
	s.expect(r, "author:revise")
	s.check("tests", "ci", true)
	s.expect(r, "")

	// An objection is the author's turn until new commits, then its reviewer's.
	s.review("bob", policies.ChangesRequested)
	s.expect(r, "author:revise")
	s.push("d")
	s.expect(r, "ann:review bob:review bot:review cat:review sync:observe")
	s.candidate("e")
	s.review("ann", policies.Approved)
	s.review("bot", policies.Approved)
	s.check("lint", "ci2", true)
	s.check("tests", "ci", true)
	s.expect(r, "bob:review") // enough approvals, but only bob can lift this
	s.review("bob", policies.ChangesRequested)
	s.expect(r, "author:revise")
	s.review("bob", policies.Revoked)
	s.expect(r, "")

	// Evidence expires.
	s.now = s.now.Add(time.Hour + 1)
	s.expect(r, "ann:review bob:review cat:review ci:check ci2:check")
}

func TestWhenNobodyIsAsked(t *testing.T) {
	r := waitingRule(1)
	s := begin(t, "author")
	s.status(true, true, false)
	s.expect(r, "")
	s.status(true, false, true)
	s.expect(r, "author:revise") // reviews of a conflicted change would be discarded
	s.status(false, false, false)
	s.expect(r, "")
}

func TestNewRuleVersionWaitsForAnObserver(t *testing.T) {
	r := waitingRule(1)
	s := begin(t, "author")
	s.review("bob", policies.ChangesRequested)
	r.Policy.Version = 2
	s.expect(r, "sync:observe")
	s.do(reviews.RevisionChanged, func(e *reviews.Event) { e.Revision.PolicyVersion = 2 })
	// The commits are the same, so bob's objection still waits for the author.
	s.expect(r, "ann:review author:revise bot:review cat:review sync:observe")
}

func TestAuthorsDoNotReviewThemselves(t *testing.T) {
	r := waitingRule(2)
	s := begin(t, "ann")
	s.candidate("c")
	s.expect(r, "bob:review bot:review cat:review ci:check ci2:check")
	// Their own request for changes still blocks, and only they can lift it.
	s.review("ann", policies.ChangesRequested)
	s.push("d")
	s.expect(r, "ann:review bob:review bot:review cat:review sync:observe")
}

// Over random histories: a ready change asks nothing of anyone who could still
// block it, and an open change that is not ready is always somebody's turn,
// unless the rule needs more humans than may review it.
func TestTurnsAgreeWithTheEvaluator(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 11))
	pick := func(list ...string) string { return list[random.IntN(len(list))] }
	ready, stuck, blocked := 0, 0, 0
	for range 10000 {
		r := waitingRule(1 + random.IntN(3))
		author := pick("author", "ann")
		s := begin(t, author)
		for range random.IntN(40) {
			s.now = s.now.Add(time.Duration(random.IntN(6)) * time.Minute)
			_, snapshot := s.h.Snapshot()
			// Refused events change nothing, like refused requests.
			switch random.IntN(36) {
			case 0:
				_ = s.try(reviews.RevisionChanged, func(e *reviews.Event) { e.Revision.Head = object(pick("a", "d", "e")) })
			case 1:
				_ = s.try(reviews.StatusChanged, func(e *reviews.Event) { e.Open, e.Draft, e.Conflicted = true, random.IntN(4) == 0, random.IntN(4) == 0 })
			case 2:
				r.Policy.Version++
			case 3, 4:
				_ = s.try(reviews.RevisionChanged, func(e *reviews.Event) { e.Revision.PolicyVersion = r.Policy.Version })
			case 5, 6, 7, 8:
				_ = s.try(reviews.CandidateChanged, func(e *reviews.Event) { e.Candidate = object(pick("c", "f")) })
			default:
				if snapshot.Revision.PolicyVersion != r.Policy.Version {
					continue // package ingest refuses this
				}
				if random.IntN(2) == 0 {
					state := []policies.ReviewState{policies.Approved, policies.Approved, policies.Approved, policies.Approved, policies.ChangesRequested, policies.Revoked}[random.IntN(6)]
					_ = s.try(reviews.ReviewRecorded, func(e *reviews.Event) { e.Actor, e.ReviewState = pick("ann", "bob", "cat", "bot"), state })
				} else {
					name := pick("tests", "lint")
					_ = s.try(reviews.CheckRecorded, func(e *reviews.Event) {
						e.CheckName, e.Producer, e.Passed = name, r.Policy.RequiredChecks[name], random.IntN(5) > 0
					})
				}
			}
		}
		_, snapshot := s.h.Snapshot()
		decision := policies.Evaluate(r.Policy, snapshot, s.now)
		var asked []string
		for _, actor := range everyone {
			if len(r.Waiting(snapshot, actor, s.now)) > 0 {
				asked = append(asked, actor)
			}
		}
		if slices.Contains(asked, "reader") || slices.Contains(asked, "stranger") {
			t.Fatalf("asked %v", asked)
		}
		eligible := 3
		if author == "ann" {
			eligible = 2
		}
		switch {
		case decision.Ready:
			ready++
			if slices.ContainsFunc(asked, func(a string) bool { return a != "bot" }) {
				t.Fatalf("ready, but waits for %v: %+v", asked, snapshot)
			}
		case snapshot.Draft:
		case len(asked) > 0:
			blocked++
		case eligible < r.Policy.MinimumHumans:
			stuck++
		default:
			t.Fatalf("blocked by %v, but nobody is asked: %+v", decision.Reasons, snapshot)
		}
	}
	t.Logf("ready %d, blocked %d, stuck %d", ready, blocked, stuck)
	if ready < 100 || blocked < 1000 || stuck < 10 {
		t.Fatalf("too few cases: ready %d, blocked %d, stuck %d", ready, blocked, stuck)
	}
}
