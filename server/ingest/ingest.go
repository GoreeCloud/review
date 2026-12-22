// Package ingest is the only intended way to add events to a review history on
// behalf of someone else. Who is acting always comes from a verified login; a
// request can say what was decided, never who decided it.
//
// It performs no merge and holds no provider credential. A stored event is
// evidence for package policies, not permission to change a repository.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
)

// Scopes a login must carry, one per operation. They are exact.
const (
	ScopeRead    = "review.change.read"
	ScopeAuthor  = "review.change.open"
	ScopeObserve = "review.change.observe"
	ScopeReview  = "review.decision.write"
	ScopeCheck   = "review.check.write"
)

var (
	// ErrUnauthenticated means the login was missing, invalid, expired or revoked.
	ErrUnauthenticated = errors.New("login refused")
	// ErrUnavailable means the login could not be checked. It is never treated
	// as acceptance.
	ErrUnavailable = errors.New("login cannot be checked right now")
	// ErrForbidden means a known caller may not do this.
	ErrForbidden = errors.New("not allowed")
	// ErrNotFound also covers changes the caller has no part in, so that asking
	// does not reveal that they exist.
	ErrNotFound = errors.New("change not found")
	// ErrStale means the change moved on since the caller looked. Read it again
	// and decide again; do not resend old evidence with a new epoch.
	ErrStale = errors.New("the change has moved on")
	// ErrInvalid means the request can never succeed as written, or does not
	// apply to the change's current state.
	ErrInvalid = errors.New("invalid request")
	// ErrConflict means the event ID was used for something else.
	ErrConflict = errors.New("event ID already used")
	// ErrBusy means other writers kept winning. Resend the same request.
	ErrBusy = errors.New("too many concurrent changes")
	// ErrMisconfigured means the server's own rules are unusable.
	ErrMisconfigured = errors.New("review rules are misconfigured")
)

// Caller is a verified login. Issuer and Subject together identify the caller;
// ClientID is the application used. Person is decided from the server's own
// client list, not from anything the caller sends.
type Caller struct {
	Issuer, Subject, ClientID string
	Person                    bool
}

// Authenticator verifies an access token for one exact scope and asks the
// issuer whether it is still live. It returns ErrUnauthenticated, ErrForbidden
// for a missing scope, or ErrUnavailable.
type Authenticator interface {
	Authenticate(ctx context.Context, token, scope string) (Caller, error)
}

// Rule is the server-owned configuration for one repository and target branch.
// Every map is keyed by actor ID.
type Rule struct {
	// Policy lists the reviewers and, for each required check, the one actor
	// whose results count.
	Policy policies.Policy
	// Authors may open changes.
	Authors map[string]bool
	// Observers are services that report what the repository contains: new
	// commits, status and merge candidates.
	Observers map[string]bool
	// Readers may read without any other part in the change.
	Readers map[string]bool
}

func (r Rule) involves(actor string) bool {
	_, reviewer := r.Policy.Reviewers[actor]
	for _, producer := range r.Policy.RequiredChecks {
		if producer == actor {
			return true
		}
	}
	return reviewer || r.Authors[actor] || r.Observers[actor] || r.Readers[actor]
}

// Rules finds the current rule. It returns ErrNotFound for an unmanaged target.
type Rules interface {
	Rule(ctx context.Context, repository, target string) (Rule, error)
}

// Store is implemented by *postgres.Store.
type Store interface {
	FindActor(ctx context.Context, issuer, subject string) (string, error)
	Load(ctx context.Context, repository, change string, anchors ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint, error)
	Append(ctx context.Context, e reviews.Event) (postgres.Result, error)
}

// Service applies the rules. All fields are required.
type Service struct {
	Logins Authenticator
	Rules  Rules
	Store  Store
	// HumanClients are applications that only a person operates, such as the
	// Review app. A person's login from any other client, for example one used
	// by an AI agent on their behalf, cannot record a human decision.
	HumanClients map[string]bool
	Now          func() time.Time
}

// Receipt says where an event is stored. A repeated request returns the same
// receipt with AlreadyRecorded set and changes nothing.
type Receipt struct {
	EventID         string
	Version         uint64
	AlreadyRecorded bool
}

// Ref names an existing change.
type Ref struct{ Repository, Change string }

// EventID must be a random UUID chosen by the client and reused when it resends
// the same request. The format keeps names and titles out of permanent history.
var eventID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// login verifies the token and finds the enrolled actor. Someone with a valid
// login who was never enrolled is refused and nothing about them is stored.
func (s *Service) login(ctx context.Context, token, scope string) (Caller, string, error) {
	caller, err := s.Logins.Authenticate(ctx, token, scope)
	if err != nil {
		return Caller{}, "", err
	}
	if caller.Issuer == "" || caller.Subject == "" || caller.ClientID == "" {
		return Caller{}, "", ErrUnauthenticated
	}
	actor, err := s.Store.FindActor(ctx, caller.Issuer, caller.Subject)
	if errors.Is(err, postgres.ErrUnknownActor) {
		return Caller{}, "", ErrForbidden
	}
	return caller, actor, err
}

func (s *Service) rule(ctx context.Context, repository, target string) (Rule, error) {
	rule, err := s.Rules.Rule(ctx, repository, target)
	if err != nil {
		return Rule{}, err
	}
	if rule.Policy.Repository != repository || rule.Policy.Target != target || rule.Policy.Version == 0 {
		return Rule{}, ErrMisconfigured
	}
	return rule, nil
}

// OpenRequest starts a review. The caller becomes the author.
type OpenRequest struct {
	EventID string
	Ref
	Target, Head, Base string
	Draft              bool
}

// Open creates a history. People and agents may both be authors.
func (s *Service) Open(ctx context.Context, token string, q OpenRequest) (Receipt, error) {
	_, actor, err := s.login(ctx, token, ScopeAuthor)
	if err != nil {
		return Receipt{}, err
	}
	if !eventID.MatchString(q.EventID) {
		return Receipt{}, ErrInvalid
	}
	rule, err := s.rule(ctx, q.Repository, q.Target)
	if err != nil {
		return Receipt{}, err
	}
	if !rule.Authors[actor] {
		if rule.involves(actor) {
			return Receipt{}, ErrForbidden
		}
		return Receipt{}, ErrNotFound
	}
	e := reviews.Event{ID: q.EventID, Kind: reviews.Created, At: s.Now().UTC(), Author: actor, Open: true, Draft: q.Draft,
		Revision: policies.Revision{Repository: q.Repository, Change: q.Change, Target: q.Target, Head: q.Head, Base: q.Base, PolicyVersion: rule.Policy.Version}}
	if !policies.ValidRevision(e.Revision) {
		return Receipt{}, ErrInvalid
	}
	for range attempts {
		h, _, err := s.Store.Load(ctx, q.Repository, q.Change)
		repeated := err == nil
		if repeated {
			first := h.Events()[0]
			if first.ID != e.ID {
				return Receipt{}, ErrConflict
			}
			// The server chose these the first time.
			e.At, e.Revision.PolicyVersion = first.At, first.Revision.PolicyVersion
		} else if !errors.Is(err, postgres.ErrNotFound) {
			return Receipt{}, err
		}
		r, err := s.Store.Append(ctx, e)
		if errors.Is(err, reviews.ErrConflict) {
			if repeated {
				return Receipt{}, ErrConflict
			}
			continue // Someone created it meanwhile, perhaps this same request.
		}
		return receipt(e, r, err)
	}
	return Receipt{}, ErrBusy
}

// DecisionRequest is a review. Epoch and Head identify exactly what the reviewer
// looked at, as returned by View.
type DecisionRequest struct {
	EventID string
	Ref
	Epoch uint64
	Head  string
	State policies.ReviewState
}

// Decide records a review by the caller. A person's decision counts as human
// only from a client that a person operates; an agent is always an agent.
func (s *Service) Decide(ctx context.Context, token string, q DecisionRequest) (Receipt, error) {
	return s.write(ctx, token, ScopeReview, q.Ref, q.EventID, func(c *attempt) error {
		kind, listed := c.rule.Policy.Reviewers[c.actor]
		switch {
		case !listed:
			return ErrForbidden
		case kind == policies.Human && (!c.caller.Person || !s.HumanClients[c.caller.ClientID]):
			return ErrForbidden
		case kind == policies.Agent && c.caller.Person:
			return ErrForbidden
		case kind != policies.Human && kind != policies.Agent:
			return ErrMisconfigured
		}
		if err := c.unchanged(q.Epoch, c.reviewEpoch, q.Head); err != nil {
			return err
		}
		c.event.Kind, c.event.EvidenceEpoch = reviews.ReviewRecorded, q.Epoch
		c.event.Actor, c.event.ReviewState = c.actor, q.State
		return nil
	})
}

// CheckRequest is a test result for one exact candidate.
type CheckRequest struct {
	EventID string
	Ref
	Epoch           uint64
	Head, Candidate string
	Name            string
	Passed          bool
}

// RecordCheck stores a result from the one service that the policy trusts for
// that check. The producer is the caller, whatever the request says.
func (s *Service) RecordCheck(ctx context.Context, token string, q CheckRequest) (Receipt, error) {
	return s.write(ctx, token, ScopeCheck, q.Ref, q.EventID, func(c *attempt) error {
		if producer, required := c.rule.Policy.RequiredChecks[q.Name]; c.caller.Person || !required || producer != c.actor {
			return ErrForbidden
		}
		if err := c.unchanged(q.Epoch, c.checkEpoch, q.Head); err != nil {
			return err
		}
		c.event.Kind, c.event.EvidenceEpoch = reviews.CheckRecorded, q.Epoch
		c.event.CheckName, c.event.Producer, c.event.Candidate, c.event.Passed = q.Name, c.actor, q.Candidate, q.Passed
		return nil
	})
}

// ObserveRevisionRequest reports new commits, or adopts a new policy version if
// the commits are the same. Epoch is the ReviewEpoch the observer last saw.
type ObserveRevisionRequest struct {
	EventID string
	Ref
	Epoch      uint64
	Head, Base string
}

// ObserveRevision records what the repository contains now.
func (s *Service) ObserveRevision(ctx context.Context, token string, q ObserveRevisionRequest) (Receipt, error) {
	return s.observe(ctx, token, q.Ref, q.EventID, func(c *attempt) error {
		if c.prior == nil {
			if q.Epoch != c.reviewEpoch {
				return ErrStale
			}
			c.event.Revision.PolicyVersion = c.rule.Policy.Version
		}
		c.event.Kind = reviews.RevisionChanged
		c.event.Revision.Head, c.event.Revision.Base = q.Head, q.Base
		return nil
	})
}

// ObserveStatusRequest reports whether a change is open, a draft or conflicted.
type ObserveStatusRequest struct {
	EventID string
	Ref
	Epoch                   uint64
	Open, Draft, Conflicted bool
}

// ObserveStatus records the provider's status for a change.
func (s *Service) ObserveStatus(ctx context.Context, token string, q ObserveStatusRequest) (Receipt, error) {
	return s.observe(ctx, token, q.Ref, q.EventID, func(c *attempt) error {
		if c.prior == nil && q.Epoch != c.reviewEpoch {
			return ErrStale
		}
		c.event.Kind = reviews.StatusChanged
		c.event.Open, c.event.Draft, c.event.Conflicted = q.Open, q.Draft, q.Conflicted
		return nil
	})
}

// ObserveCandidateRequest reports the merge result that checks must test. Epoch
// is the CheckEpoch the observer last saw.
type ObserveCandidateRequest struct {
	EventID string
	Ref
	Epoch           uint64
	Head, Candidate string
}

// ObserveCandidate records a merge candidate built from the current revision.
func (s *Service) ObserveCandidate(ctx context.Context, token string, q ObserveCandidateRequest) (Receipt, error) {
	return s.observe(ctx, token, q.Ref, q.EventID, func(c *attempt) error {
		if err := c.unchanged(q.Epoch, c.checkEpoch, q.Head); err != nil {
			return err
		}
		c.event.Kind, c.event.Candidate = reviews.CandidateChanged, q.Candidate
		return nil
	})
}

func (s *Service) observe(ctx context.Context, token string, ref Ref, id string, build func(*attempt) error) (Receipt, error) {
	return s.write(ctx, token, ScopeObserve, ref, id, func(c *attempt) error {
		if c.caller.Person || !c.rule.Observers[c.actor] {
			return ErrForbidden
		}
		return build(c)
	})
}

// attempt is everything one attempt to write knows about the change.
type attempt struct {
	caller                  Caller
	actor                   string
	rule                    Rule
	reviewEpoch, checkEpoch uint64
	event                   reviews.Event
	// prior is the event already stored under this event ID, if any.
	prior *reviews.Event
}

// unchanged checks that evidence belongs to the current state of the change and
// that the change already follows the current policy. A repeated request is
// compared with what it stored the first time instead.
func (c *attempt) unchanged(seen, current uint64, head string) error {
	if head != c.event.Revision.Head || c.prior == nil && (seen != current || c.event.Revision.PolicyVersion != c.rule.Policy.Version) {
		return ErrStale
	}
	return nil
}

const attempts = 10

// write adds one event. The epoch in each request already ties it to what the
// caller saw, so losing a race to an unrelated event is retried here.
func (s *Service) write(ctx context.Context, token, scope string, ref Ref, id string, build func(*attempt) error) (Receipt, error) {
	caller, actor, err := s.login(ctx, token, scope)
	if err != nil {
		return Receipt{}, err
	}
	if !eventID.MatchString(id) {
		return Receipt{}, ErrInvalid
	}
	for range attempts {
		h, rule, err := s.load(ctx, ref, actor)
		if err != nil {
			return Receipt{}, err
		}
		version, reviewEpoch, checkEpoch, snapshot := h.Context()
		events := h.Events()
		c := attempt{caller: caller, actor: actor, rule: rule, reviewEpoch: reviewEpoch, checkEpoch: checkEpoch,
			event: reviews.Event{ID: id, ExpectedVersion: version, At: s.Now().UTC(), Revision: snapshot.Revision}}
		// Server clocks can differ slightly; history never runs backward.
		if last := events[len(events)-1].At; c.event.At.Before(last) {
			c.event.At = last
		}
		for i := range events {
			if events[i].ID == id {
				c.prior = &events[i]
				c.event.ExpectedVersion, c.event.At, c.event.Revision = c.prior.ExpectedVersion, c.prior.At, c.prior.Revision
			}
		}
		if err := build(&c); err != nil {
			return Receipt{}, err
		}
		r, err := s.Store.Append(ctx, c.event)
		if errors.Is(err, reviews.ErrConflict) {
			if c.prior != nil {
				return Receipt{}, ErrConflict
			}
			continue
		}
		return receipt(c.event, r, err)
	}
	return Receipt{}, ErrBusy
}

func (s *Service) load(ctx context.Context, ref Ref, actor string) (*reviews.History, Rule, error) {
	h, _, err := s.Store.Load(ctx, ref.Repository, ref.Change)
	if errors.Is(err, postgres.ErrNotFound) {
		return nil, Rule{}, ErrNotFound
	}
	if err != nil {
		return nil, Rule{}, err
	}
	_, snapshot := h.Snapshot()
	rule, err := s.rule(ctx, ref.Repository, snapshot.Revision.Target)
	if err != nil {
		return nil, Rule{}, err
	}
	if !rule.involves(actor) {
		return nil, Rule{}, ErrNotFound
	}
	return h, rule, nil
}

func receipt(e reviews.Event, r postgres.Result, err error) (Receipt, error) {
	switch {
	case err == nil:
		return Receipt{e.ID, r.Head.Version, r.AlreadyRecorded}, nil
	case errors.Is(err, reviews.ErrInvalid):
		return Receipt{}, ErrInvalid
	case errors.Is(err, reviews.ErrDuplicate):
		return Receipt{}, ErrConflict
	case errors.Is(err, postgres.ErrUnknownActor):
		return Receipt{}, ErrForbidden // erased since the login was checked
	}
	return Receipt{}, fmt.Errorf("record event: %w", err)
}

// View is a change as its participants see it, with the epochs that new
// evidence must carry. Ready is advice; it does not permit a merge.
type View struct {
	Version, ReviewEpoch, CheckEpoch uint64
	Snapshot                         policies.Snapshot
	Decision                         policies.Decision
}

// View returns a change and evaluates it against the current policy.
func (s *Service) View(ctx context.Context, token string, ref Ref) (View, error) {
	_, actor, err := s.login(ctx, token, ScopeRead)
	if err != nil {
		return View{}, err
	}
	h, rule, err := s.load(ctx, ref, actor)
	if err != nil {
		return View{}, err
	}
	var v View
	v.Version, v.ReviewEpoch, v.CheckEpoch, v.Snapshot = h.Context()
	v.Decision = policies.Evaluate(rule.Policy, v.Snapshot, s.Now())
	return v, nil
}
