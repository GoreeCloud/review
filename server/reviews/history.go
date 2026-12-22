// Package reviews implements an offline, replayable review aggregate.
// Callers must authenticate actors and evidence before recording events.
// It has no provider, database, network, or merge privileges.
package reviews

import (
	"errors"
	"sync"
	"time"

	"github.com/GoreeCloud/review/server/policies"
)

type Kind string

const (
	Created          Kind = "created"
	RevisionChanged  Kind = "revision_changed"
	CandidateChanged Kind = "candidate_changed"
	StatusChanged    Kind = "status_changed"
	ReviewRecorded   Kind = "review_recorded"
	CheckRecorded    Kind = "check_recorded"
)

const MaxEvents = 10000

var (
	ErrConflict  = errors.New("history version conflict")
	ErrInvalid   = errors.New("invalid review event")
	ErrDuplicate = errors.New("duplicate event ID")
	ErrLimit     = errors.New("history event limit")
)

// Event represents a trusted observation, not an externally authenticated request.
// Each event has exactly one kind-specific payload. ExpectedVersion is zero for
// creation and otherwise equals the previous event count.
type Event struct {
	ID              string
	ExpectedVersion uint64
	// EvidenceEpoch identifies the review or check observation context.
	// Preserve the original epoch when evidence arrives or is retried.
	EvidenceEpoch uint64
	Kind          Kind
	At            time.Time
	Revision      policies.Revision
	Author        string
	Open          bool
	Draft         bool
	Conflicted    bool
	Candidate     string
	Actor         string
	ReviewState   policies.ReviewState
	CheckName     string
	Producer      string
	Passed        bool
}

// History is a single-change in-memory aggregate. The mutex only serializes
// callers inside this process. Persisted replay requires a trusted event stream;
// it is not a durable transaction, signature, or protection against deletion.
type History struct {
	mu          sync.RWMutex
	events      []Event
	ids         map[string]struct{}
	snapshot    policies.Snapshot
	reviews     map[string]policies.Review
	checks      map[string]policies.Check
	reviewEpoch uint64
	checkEpoch  uint64
}

func New(created Event) (*History, error) {
	h := &History{ids: map[string]struct{}{}, reviews: map[string]policies.Review{}, checks: map[string]policies.Check{}}
	if created.Kind != Created {
		return nil, ErrInvalid
	}
	if err := h.Append(created); err != nil {
		return nil, err
	}
	return h, nil
}

// Replay validates the complete ordered sequence; on failure no aggregate is returned.
func Replay(events []Event) (*History, error) {
	if len(events) == 0 {
		return nil, ErrInvalid
	}
	if len(events) > MaxEvents {
		return nil, ErrLimit
	}
	h, err := New(events[0])
	if err != nil {
		return nil, err
	}
	for _, e := range events[1:] {
		if err = h.Append(e); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// clearEvidence drops approvals and checks. Requests for changes are retained,
// bound to the revision they were made on, until their reviewer answers them.
func (h *History) clearEvidence() {
	for actor, r := range h.reviews {
		if r.State != policies.ChangesRequested {
			delete(h.reviews, actor)
		}
	}
	clear(h.checks)
	h.snapshot.Candidate = ""
	h.reviewEpoch = uint64(len(h.events)) + 1
	h.checkEpoch = h.reviewEpoch
}

// Append applies one event iff the expected version matches. Events are never
// modified or removed. The exact current revision is required for every event
// except an explicit revision transition. Switching away and back invalidates
// prior approvals; changing candidate invalidates all prior check evidence.
// Requests for changes survive every transition until their reviewer responds.
func (h *History) Append(e Event) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil {
		return ErrInvalid
	}
	if e.ExpectedVersion != uint64(len(h.events)) {
		return ErrConflict
	}
	if len(h.events) >= MaxEvents {
		return ErrLimit
	}
	if _, ok := h.ids[e.ID]; ok {
		return ErrDuplicate
	}
	if !policies.ValidIdentifier(e.ID) || e.At.IsZero() || !policies.ValidRevision(e.Revision) {
		return ErrInvalid
	}
	if len(h.events) > 0 && e.At.Before(h.events[len(h.events)-1].At) {
		return ErrInvalid
	}
	// Normalize timestamps so replay/export do not retain caller-specific location
	// or monotonic clock metadata.
	e.At = e.At.UTC()
	base := Event{ID: e.ID, ExpectedVersion: e.ExpectedVersion, Kind: e.Kind, At: e.At, Revision: e.Revision}
	s := &h.snapshot
	if len(h.events) == 0 && e.Kind != Created {
		return ErrInvalid
	}
	if e.Kind != Created && e.Kind != RevisionChanged && e.Revision != s.Revision {
		return ErrInvalid
	}
	switch e.Kind {
	case Created:
		base.Author = e.Author
		base.Open = e.Open
		base.Draft = e.Draft
		base.Conflicted = e.Conflicted
		if e != base || len(h.events) != 0 || !policies.ValidIdentifier(e.Author) || !e.Open {
			return ErrInvalid
		}
		*s = policies.Snapshot{Revision: e.Revision, Author: e.Author, Open: e.Open, Draft: e.Draft, Conflicted: e.Conflicted}
		h.reviewEpoch = 1
		h.checkEpoch = 1
	case RevisionChanged:
		r := s.Revision
		if e != base || !s.Open || e.Revision == r || e.Revision.Repository != r.Repository || e.Revision.Change != r.Change ||
			e.Revision.Target != r.Target || len(e.Revision.Head) != len(r.Head) || e.Revision.PolicyVersion < r.PolicyVersion {
			return ErrInvalid
		}
		s.Revision = e.Revision
		h.clearEvidence()
	case CandidateChanged:
		base.Candidate = e.Candidate
		if e != base || !s.Open || s.Draft || s.Conflicted || !policies.ValidObjectID(e.Candidate) ||
			len(e.Candidate) != len(s.Revision.Head) || e.Candidate == s.Candidate {
			return ErrInvalid
		}
		s.Candidate = e.Candidate
		clear(h.checks)
		h.checkEpoch = uint64(len(h.events)) + 1
	case StatusChanged:
		base.Open = e.Open
		base.Draft = e.Draft
		base.Conflicted = e.Conflicted
		if e != base || (!e.Open && (e.Draft || e.Conflicted)) || (e.Open == s.Open && e.Draft == s.Draft && e.Conflicted == s.Conflicted) {
			return ErrInvalid
		}
		s.Open = e.Open
		s.Draft = e.Draft
		s.Conflicted = e.Conflicted
		h.clearEvidence()
	case ReviewRecorded:
		base.EvidenceEpoch = h.reviewEpoch
		base.Actor = e.Actor
		base.ReviewState = e.ReviewState
		if e != base || !s.Open || !policies.ValidIdentifier(e.Actor) || (e.ReviewState != policies.Approved && e.ReviewState != policies.ChangesRequested && e.ReviewState != policies.Revoked) {
			return ErrInvalid
		}
		if _, ok := h.reviews[e.Actor]; !ok && len(h.reviews) >= 1000 {
			return ErrLimit
		}
		h.reviews[e.Actor] = policies.Review{Actor: e.Actor, Revision: e.Revision, State: e.ReviewState, ObservedAt: e.At}
	case CheckRecorded:
		base.EvidenceEpoch = h.checkEpoch
		base.CheckName = e.CheckName
		base.Producer = e.Producer
		base.Candidate = e.Candidate
		base.Passed = e.Passed
		if e != base || !s.Open || s.Draft || s.Conflicted || s.Candidate == "" || e.Candidate != s.Candidate ||
			!policies.ValidIdentifier(e.CheckName) || !policies.ValidIdentifier(e.Producer) {
			return ErrInvalid
		}
		if _, ok := h.checks[e.CheckName]; !ok && len(h.checks) >= 1000 {
			return ErrLimit
		}
		h.checks[e.CheckName] = policies.Check{Name: e.CheckName, Producer: e.Producer, Revision: e.Revision, Candidate: e.Candidate, Passed: e.Passed, ObservedAt: e.At}
	default:
		return ErrInvalid
	}
	h.ids[e.ID] = struct{}{}
	h.events = append(h.events, e)
	return nil
}

// Events returns a defensive copy, in append order, suitable for trusted replay.
func (h *History) Events() []Event {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]Event(nil), h.events...)
}

// Snapshot returns a consistent version and defensive copy of the latest
// projection. A successful evaluation remains advisory.
func (h *History) Snapshot() (uint64, policies.Snapshot) {
	v, _, _, s := h.Context()
	return v, s
}

// Context returns version, review epoch, check epoch and projection atomically.
// Trusted evidence producers must bind the applicable epoch when observing
// evidence, not look it up and relabel old observations at ingestion.
func (h *History) Context() (uint64, uint64, uint64, policies.Snapshot) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s := h.snapshot
	// Emit evidence in a deterministic order by walking the history backward
	// is unnecessary: sorting the bounded current keys is sufficient.
	for _, v := range h.reviews {
		s.Reviews = append(s.Reviews, v)
	}
	for _, v := range h.checks {
		s.Checks = append(s.Checks, v)
	}
	sortReviews(&s)
	return uint64(len(h.events)), h.reviewEpoch, h.checkEpoch, s
}
