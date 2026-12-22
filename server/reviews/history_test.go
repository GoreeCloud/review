package reviews

import (
	"errors"
	"github.com/GoreeCloud/review/server/policies"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func rev() policies.Revision {
	return policies.Revision{Repository: "repo", Change: "change", Target: "refs/heads/main", Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), PolicyVersion: 1}
}
func initial() Event {
	return Event{ID: "create", Kind: Created, At: now, Revision: rev(), Author: "author", Open: true}
}
func event(h *History, id string, k Kind) Event {
	v, reviewEpoch, checkEpoch, s := h.Context()
	e := Event{ID: id, Kind: k, At: now, Revision: s.Revision, ExpectedVersion: v}
	if k == ReviewRecorded {
		e.EvidenceEpoch = reviewEpoch
	}
	if k == CheckRecorded {
		e.EvidenceEpoch = checkEpoch
	}
	return e
}
func appendOK(t *testing.T, h *History, e Event) {
	t.Helper()
	if err := h.Append(e); err != nil {
		t.Fatal(err)
	}
}
func newHistory(t *testing.T) *History {
	t.Helper()
	h, e := New(initial())
	if e != nil {
		t.Fatal(e)
	}
	return h
}
func policy() policies.Policy {
	return policies.Policy{Repository: "repo", Target: "refs/heads/main", Version: 1, MinimumHumans: 1, Reviewers: map[string]policies.ActorKind{"human": policies.Human}, RequiredChecks: map[string]string{"ci": "producer"}, MaxEvidenceAge: time.Hour}
}
func ready(t *testing.T, h *History) {
	t.Helper()
	e := event(h, "candidate", CandidateChanged)
	e.Candidate = strings.Repeat("c", 40)
	appendOK(t, h, e)
	e = event(h, "approve", ReviewRecorded)
	e.Actor = "human"
	e.ReviewState = policies.Approved
	appendOK(t, h, e)
	e = event(h, "check", CheckRecorded)
	e.CheckName = "ci"
	e.Producer = "producer"
	e.Candidate = strings.Repeat("c", 40)
	e.Passed = true
	appendOK(t, h, e)
}
func isReady(h *History) bool { _, s := h.Snapshot(); return policies.Evaluate(policy(), s, now).Ready }
func TestReplayAndDefensiveCopies(t *testing.T) {
	h := newHistory(t)
	ready(t, h)
	if !isReady(h) {
		t.Fatal("expected ready")
	}
	events := h.Events()
	other, err := Replay(events)
	if err != nil {
		t.Fatal(err)
	}
	v, s := h.Snapshot()
	v2, s2 := other.Snapshot()
	if v != 4 || v2 != v || !reflect.DeepEqual(s, s2) {
		t.Fatal("replay mismatch")
	}
	events[0].Author = "changed"
	s.Reviews[0].Actor = "changed"
	s.Checks[0].Passed = false
	if !isReady(h) || h.Events()[0].Author != "author" {
		t.Fatal("alias")
	}
}
func TestInvalidation(t *testing.T) {
	cases := []struct {
		name   string
		kind   Kind
		change func(*Event)
	}{
		{"head", RevisionChanged, func(e *Event) { e.Revision.Head = strings.Repeat("d", 40) }},
		{"base", RevisionChanged, func(e *Event) { e.Revision.Base = strings.Repeat("d", 40) }},
		{"policy", RevisionChanged, func(e *Event) { e.Revision.PolicyVersion++ }},
		{"candidate", CandidateChanged, func(e *Event) { e.Candidate = strings.Repeat("d", 40) }},
		{"closed", StatusChanged, func(e *Event) { e.Open = false }},
		{"draft", StatusChanged, func(e *Event) { e.Open = true; e.Draft = true }},
		{"conflict", StatusChanged, func(e *Event) { e.Open = true; e.Conflicted = true }},
		{"revocation", ReviewRecorded, func(e *Event) { e.Actor = "human"; e.ReviewState = policies.Revoked }},
		{"change request", ReviewRecorded, func(e *Event) { e.Actor = "human"; e.ReviewState = policies.ChangesRequested }},
		{"failed rerun", CheckRecorded, func(e *Event) { e.CheckName = "ci"; e.Producer = "producer"; e.Candidate = strings.Repeat("c", 40) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHistory(t)
			ready(t, h)
			e := event(h, "invalidate", tc.kind)
			tc.change(&e)
			appendOK(t, h, e)
			if isReady(h) {
				t.Fatal("stale readiness")
			}
			if len(h.Events()) != 5 {
				t.Fatal("history lost")
			}
		})
	}
}
func TestRevisionRoundTrip(t *testing.T) {
	h := newHistory(t)
	ready(t, h)
	e := event(h, "move", RevisionChanged)
	e.Revision.Head = strings.Repeat("d", 40)
	appendOK(t, h, e)
	e = event(h, "back", RevisionChanged)
	e.Revision = rev()
	appendOK(t, h, e)
	e = event(h, "newcandidate", CandidateChanged)
	e.Candidate = strings.Repeat("c", 40)
	appendOK(t, h, e)
	_, s := h.Snapshot()
	if len(s.Reviews) != 0 || len(s.Checks) != 0 || isReady(h) {
		t.Fatal("resurrected evidence")
	}
}
func TestRejectWithoutMutation(t *testing.T) {
	cases := []struct {
		name   string
		kind   Kind
		change func(*Event)
		want   error
	}{
		{"stale version", ReviewRecorded, func(e *Event) { e.ExpectedVersion-- }, ErrConflict},
		{"duplicate ID", ReviewRecorded, func(e *Event) { e.ID = "approve" }, ErrDuplicate},
		{"old time", ReviewRecorded, func(e *Event) { e.At = now.Add(-time.Second) }, ErrInvalid},
		{"invalid id", ReviewRecorded, func(e *Event) { e.ID = "" }, ErrInvalid},
		{"wrong revision", ReviewRecorded, func(e *Event) { e.Revision.Head = strings.Repeat("d", 40) }, ErrInvalid},
		{"unknown kind", "unknown", func(*Event) {}, ErrInvalid},
		{"extraneous field", ReviewRecorded, func(e *Event) { e.Actor = "human"; e.ReviewState = policies.Approved; e.Author = "author" }, ErrInvalid},
		{"invalid state", ReviewRecorded, func(e *Event) { e.Actor = "human"; e.ReviewState = "unknown" }, ErrInvalid},
		{"wrong candidate", CheckRecorded, func(e *Event) { e.CheckName = "ci"; e.Producer = "producer"; e.Candidate = strings.Repeat("d", 40) }, ErrInvalid},
		{"cross repo", RevisionChanged, func(e *Event) { e.Revision.Repository = "other" }, ErrInvalid},
		{"cross change", RevisionChanged, func(e *Event) { e.Revision.Change = "other" }, ErrInvalid},
		{"cross target", RevisionChanged, func(e *Event) { e.Revision.Target = "other" }, ErrInvalid},
		{"no revision change", RevisionChanged, func(*Event) {}, ErrInvalid},
		{"no candidate change", CandidateChanged, func(e *Event) { e.Candidate = strings.Repeat("c", 40) }, ErrInvalid},
		{"invalid status", StatusChanged, func(e *Event) { e.Draft = true }, ErrInvalid},
		{"no status change", StatusChanged, func(e *Event) { e.Open = true }, ErrInvalid},
		{"duplicate create", Created, func(e *Event) { e.Author = "author"; e.Open = true }, ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHistory(t)
			ready(t, h)
			before := h.Events()
			e := event(h, "reject", tc.kind)
			tc.change(&e)
			if err := h.Append(e); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if !reflect.DeepEqual(before, h.Events()) || !isReady(h) {
				t.Fatal("mutation on failure")
			}
		})
	}
}
func TestConcurrentAppend(t *testing.T) {
	h := newHistory(t)
	a := event(h, "a", ReviewRecorded)
	a.Actor = "human"
	a.ReviewState = policies.Approved
	b := a
	b.ID = "b"
	var wg sync.WaitGroup
	out := make(chan error, 2)
	for _, e := range []Event{a, b} {
		wg.Add(1)
		go func(e Event) { defer wg.Done(); out <- h.Append(e) }(e)
	}
	wg.Wait()
	close(out)
	ok, conflict := 0, 0
	for err := range out {
		if err == nil {
			ok++
		} else if errors.Is(err, ErrConflict) {
			conflict++
		}
	}
	if ok != 1 || conflict != 1 || len(h.Events()) != 2 {
		t.Fatal("concurrent version check failed")
	}
}
func TestMalformedReplay(t *testing.T) {
	if _, err := Replay(nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	e := initial()
	e.Kind = StatusChanged
	if _, err := New(e); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	h := newHistory(t)
	ready(t, h)
	events := h.Events()
	events[2].ExpectedVersion = 0
	if got, err := Replay(events); got != nil || !errors.Is(err, ErrConflict) {
		t.Fatalf("%v %v", got, err)
	}
}
func TestReopenNoEvidence(t *testing.T) {
	h := newHistory(t)
	ready(t, h)
	appendOK(t, h, event(h, "close", StatusChanged))
	e := event(h, "reopen", StatusChanged)
	e.Open = true
	appendOK(t, h, e)
	_, s := h.Snapshot()
	if !s.Open || s.Candidate != "" || len(s.Reviews) > 0 || len(s.Checks) > 0 {
		t.Fatal("reopened evidence")
	}
}

func TestPolicyVersionCannotGoBack(t *testing.T) {
	h := newHistory(t)
	e := event(h, "nextpolicy", RevisionChanged)
	e.Revision.PolicyVersion = 2
	appendOK(t, h, e)
	e = event(h, "oldpolicy", RevisionChanged)
	e.Revision.PolicyVersion = 1
	if !errors.Is(h.Append(e), ErrInvalid) {
		t.Fatal("policy rollback accepted")
	}
}
func TestCandidateRoundTrip(t *testing.T) {
	h := newHistory(t)
	ready(t, h)
	e := event(h, "nextcandidate", CandidateChanged)
	e.Candidate = strings.Repeat("d", 40)
	appendOK(t, h, e)
	e = event(h, "oldcandidate", CandidateChanged)
	e.Candidate = strings.Repeat("c", 40)
	appendOK(t, h, e)
	_, s := h.Snapshot()
	if len(s.Checks) != 0 || isReady(h) {
		t.Fatal("candidate checks resurrected")
	}
}
func TestSortedLatestProjection(t *testing.T) {
	h := newHistory(t)
	ready(t, h)
	e := event(h, "review2", ReviewRecorded)
	e.Actor = "aaa"
	e.ReviewState = policies.Approved
	appendOK(t, h, e)
	e = event(h, "check2", CheckRecorded)
	e.CheckName = "aaa"
	e.Producer = "producer"
	e.Candidate = strings.Repeat("c", 40)
	e.Passed = true
	appendOK(t, h, e)
	_, s := h.Snapshot()
	if len(s.Reviews) != 2 || s.Reviews[0].Actor != "aaa" || len(s.Checks) != 2 || s.Checks[0].Name != "aaa" {
		t.Fatal("nondeterministic projection")
	}
}
func TestBounds(t *testing.T) {
	if _, err := Replay(make([]Event, MaxEvents+1)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	var zero History
	if !errors.Is(zero.Append(initial()), ErrInvalid) {
		t.Fatal("zero value accepted")
	}
	e := initial()
	e.Author = ""
	if _, err := New(e); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := Replay([]Event{e}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestEvidenceEpochRoundTrips(t *testing.T) {
	for _, kind := range []Kind{RevisionChanged, StatusChanged, CandidateChanged} {
		t.Run(string(kind), func(t *testing.T) {
			h := newHistory(t)
			ready(t, h)
			oldReview := event(h, "late-review", ReviewRecorded)
			oldReview.Actor = "human"
			oldReview.ReviewState = policies.Approved
			oldCheck := event(h, "late-check", CheckRecorded)
			oldCheck.CheckName = "ci"
			oldCheck.Producer = "producer"
			oldCheck.Candidate = strings.Repeat("c", 40)
			oldCheck.Passed = true
			switch kind {
			case RevisionChanged:
				e := event(h, "away", kind)
				e.Revision.Head = strings.Repeat("d", 40)
				appendOK(t, h, e)
				e = event(h, "back", kind)
				e.Revision = rev()
				appendOK(t, h, e)
			case StatusChanged:
				appendOK(t, h, event(h, "close", kind))
				e := event(h, "reopen", kind)
				e.Open = true
				appendOK(t, h, e)
			case CandidateChanged:
				e := event(h, "away", kind)
				e.Candidate = strings.Repeat("d", 40)
				appendOK(t, h, e)
			}
			e := event(h, "new-candidate", CandidateChanged)
			e.Candidate = strings.Repeat("c", 40)
			appendOK(t, h, e)
			v, reviewEpoch, checkEpoch, _ := h.Context()
			oldReview.ExpectedVersion = v
			oldCheck.ExpectedVersion = v
			before := h.Events()
			if kind != CandidateChanged {
				if !errors.Is(h.Append(oldReview), ErrInvalid) {
					t.Fatal("old review epoch accepted")
				}
			} else if reviewEpoch != oldReview.EvidenceEpoch {
				t.Fatal("candidate change reset review epoch")
			}
			if !errors.Is(h.Append(oldCheck), ErrInvalid) {
				t.Fatal("old check epoch accepted")
			}
			if !reflect.DeepEqual(before, h.Events()) || isReady(h) {
				t.Fatal("invalid observation changed state")
			}
			if kind != CandidateChanged {
				oldReview.EvidenceEpoch = reviewEpoch
				appendOK(t, h, oldReview)
			}
			oldCheck.ExpectedVersion, _, _, _ = h.Context()
			oldCheck.EvidenceEpoch = checkEpoch
			appendOK(t, h, oldCheck)
			if !isReady(h) {
				t.Fatal("fresh observations refused")
			}
			replayed, err := Replay(h.Events())
			if err != nil {
				t.Fatal(err)
			}
			v1, r1, c1, s1 := h.Context()
			v2, r2, c2, s2 := replayed.Context()
			if v1 != v2 || r1 != r2 || c1 != c2 || !reflect.DeepEqual(s1, s2) {
				t.Fatal("epoch replay mismatch")
			}
		})
	}
}
func TestMissingEvidenceEpoch(t *testing.T) {
	h := newHistory(t)
	ready(t, h)
	e := event(h, "missing-epoch", ReviewRecorded)
	e.Actor = "human"
	e.ReviewState = policies.Approved
	e.EvidenceEpoch = 0
	if !errors.Is(h.Append(e), ErrInvalid) {
		t.Fatal("missing epoch accepted")
	}
}

func TestObjectionSurvivesTransitions(t *testing.T) {
	transitions := map[string]func(*testing.T, *History){
		"push": func(t *testing.T, h *History) {
			e := event(h, "push", RevisionChanged)
			e.Revision.Head = strings.Repeat("d", 40)
			appendOK(t, h, e)
		},
		"reopen": func(t *testing.T, h *History) {
			appendOK(t, h, event(h, "close", StatusChanged))
			e := event(h, "reopen", StatusChanged)
			e.Open = true
			appendOK(t, h, e)
		},
	}
	for name, transition := range transitions {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			p := policy()
			p.Reviewers["objector"] = policies.Human
			evaluate := func() policies.Decision {
				_, s := h.Snapshot()
				return policies.Evaluate(p, s, now)
			}
			e := event(h, "object", ReviewRecorded)
			e.Actor, e.ReviewState = "objector", policies.ChangesRequested
			appendOK(t, h, e)
			transition(t, h)
			ready(t, h)
			if d := evaluate(); d.Ready || !reflect.DeepEqual(d.Reasons, []string{"changes_requested"}) {
				t.Fatalf("objection lost: %#v", d)
			}
			e = event(h, "answer", ReviewRecorded)
			e.Actor, e.ReviewState = "objector", policies.Revoked
			appendOK(t, h, e)
			if d := evaluate(); !d.Ready {
				t.Fatalf("withdrawn objection still blocks: %#v", d)
			}
		})
	}
}
