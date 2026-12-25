// Package policies evaluates trusted, revision-bound review snapshots offline.
// It does not authenticate principals, retrieve evidence, authorize provider
// writes, or perform merges. A ready result is advisory, not a capability.
package policies

import (
	"regexp"
	"sort"
	"time"
)

type ActorKind string

const (
	Human ActorKind = "human"
	Agent ActorKind = "agent"
)

type Revision struct {
	Repository    string
	Change        string
	Target        string
	Head          string
	Base          string
	PolicyVersion uint64
}

type Policy struct {
	Repository    string
	Target        string
	Version       uint64
	MinimumHumans int
	Reviewers     map[string]ActorKind
	// RequiredChecks maps each check name to its trusted producer identity.
	RequiredChecks map[string]string
	MaxEvidenceAge time.Duration
}

type ReviewState string

const (
	Approved         ReviewState = "approved"
	ChangesRequested ReviewState = "changes_requested"
	Revoked          ReviewState = "revoked"
)

type Review struct {
	Actor      string
	Revision   Revision
	State      ReviewState
	ObservedAt time.Time
}

type Check struct {
	Name     string
	Producer string
	Revision Revision
	// Candidate is the exact integrated candidate evaluated by the check.
	Candidate  string
	Passed     bool
	ObservedAt time.Time
}

// Snapshot is the complete latest-state projection from an authenticated,
// authoritative store. Never populate it directly from a client request.
// Duplicates are ambiguous and denied, not resolved by input order.
type Snapshot struct {
	Revision   Revision
	Author     string
	Open       bool
	Draft      bool
	Conflicted bool
	Candidate  string
	Reviews    []Review
	Checks     []Check
}

type Decision struct {
	Ready          bool
	Reasons        []string
	HumanApprovals int
}

var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,199}$`)

func validID(s string) bool { return identifier.MatchString(s) }
func validObject(s string) bool {
	if !objectID.MatchString(s) {
		return false
	}
	for _, c := range s {
		if c != '0' {
			return true
		}
	}
	return false
}

func validRevision(r Revision) bool {
	return validID(r.Repository) && validID(r.Change) && validID(r.Target) &&
		validObject(r.Head) && validObject(r.Base) && len(r.Head) == len(r.Base) && r.PolicyVersion > 0
}

func sameChange(a, b Revision) bool {
	return a.Repository == b.Repository && a.Change == b.Change && a.Target == b.Target
}

func fresh(at, now time.Time, age time.Duration) bool {
	return !at.IsZero() && !at.After(now) && now.Sub(at) <= age
}

func validPolicy(p Policy) bool {
	if !validID(p.Repository) || !validID(p.Target) || p.Version == 0 ||
		p.MinimumHumans < 1 || p.MaxEvidenceAge <= 0 || p.MaxEvidenceAge > 30*24*time.Hour ||
		len(p.RequiredChecks) == 0 || len(p.Reviewers) > 1000 || len(p.RequiredChecks) > 1000 {
		return false
	}
	humans := 0
	for id, kind := range p.Reviewers {
		if !validID(id) || (kind != Human && kind != Agent) {
			return false
		}
		if kind == Human {
			humans++
		}
	}
	if p.MinimumHumans > humans {
		return false
	}
	for name, producer := range p.RequiredChecks {
		if !validID(name) || !validID(producer) {
			return false
		}
	}
	return true
}

// Objects reports whether a review blocks the change. A human request for
// changes blocks until that reviewer supersedes or revokes it, across new
// revisions and after approval evidence expires. Otherwise an author could
// discard an objection by pushing any commit.
func Objects(p Policy, s Snapshot, r Review) bool {
	return r.State == ChangesRequested && p.Reviewers[r.Actor] == Human && sameChange(r.Revision, s.Revision)
}

// Approves reports whether a review counts toward the required humans now.
func Approves(p Policy, s Snapshot, r Review, now time.Time) bool {
	return r.State == Approved && p.Reviewers[r.Actor] == Human && r.Actor != s.Author && r.Revision == s.Revision &&
		fresh(r.ObservedAt, now, p.MaxEvidenceAge)
}

// Proves reports whether a check satisfies its requirement now.
func Proves(p Policy, s Snapshot, c Check, now time.Time) bool {
	producer, required := p.RequiredChecks[c.Name]
	return required && c.Passed && c.Producer == producer && c.Revision == s.Revision && s.Candidate != "" && c.Candidate == s.Candidate &&
		fresh(c.ObservedAt, now, p.MaxEvidenceAge)
}

// Evaluate never performs I/O. The caller must supply a fresh, complete,
// server-owned snapshot and a trusted clock. Provider enforcement, authorization,
// and atomic compare-and-set must be implemented separately before any live write.
func Evaluate(p Policy, s Snapshot, now time.Time) Decision {
	reasons := map[string]bool{}
	deny := func(code string) { reasons[code] = true }
	finish := func(n int) Decision {
		list := make([]string, 0, len(reasons))
		for code := range reasons {
			list = append(list, code)
		}
		sort.Strings(list)
		return Decision{Ready: len(list) == 0, Reasons: list, HumanApprovals: n}
	}
	if now.IsZero() || !validPolicy(p) {
		deny("invalid_policy_or_clock")
		return finish(0)
	}
	r := s.Revision
	if !validRevision(r) || !validID(s.Author) || len(s.Reviews) > 1000 || len(s.Checks) > 1000 ||
		s.Candidate != "" && (!validObject(s.Candidate) || len(s.Candidate) != len(r.Head)) {
		deny("invalid_snapshot")
		return finish(0)
	}
	if r.Repository != p.Repository || r.Target != p.Target || r.PolicyVersion != p.Version {
		deny("policy_context_mismatch")
		return finish(0)
	}
	if !s.Open || s.Draft {
		deny("change_not_ready")
	}
	if s.Conflicted {
		deny("change_conflicted")
	}
	// Normal for a new or changed revision until an observer reports one.
	if s.Candidate == "" {
		deny("merge_candidate_missing")
	}
	seen := map[string]bool{}
	humans := 0
	for _, review := range s.Reviews {
		_, known := p.Reviewers[review.Actor]
		// A review carried from an earlier revision by someone the current policy
		// no longer lists has no authority. Roster edits change the policy version,
		// so every such review is necessarily bound to an older revision.
		if !known && validID(review.Actor) && !seen[review.Actor] && validRevision(review.Revision) &&
			review.Revision.PolicyVersion < r.PolicyVersion && sameChange(review.Revision, r) {
			seen[review.Actor] = true
			continue
		}
		if !known || !validID(review.Actor) || seen[review.Actor] {
			deny("ambiguous_or_unknown_review")
			continue
		}
		seen[review.Actor] = true
		if review.State != Approved && review.State != ChangesRequested && review.State != Revoked {
			deny("invalid_review_state")
			continue
		}
		if !validRevision(review.Revision) || review.ObservedAt.IsZero() || review.ObservedAt.After(now) {
			deny("invalid_review_evidence")
			continue
		}
		if Objects(p, s, review) {
			deny("changes_requested")
		}
		if Approves(p, s, review, now) {
			humans++
		}
	}
	if humans < p.MinimumHumans {
		deny("insufficient_independent_humans")
	}
	seenChecks := map[string]bool{}
	for _, check := range s.Checks {
		_, required := p.RequiredChecks[check.Name]
		if !required || seenChecks[check.Name] {
			deny("ambiguous_or_unknown_check")
			continue
		}
		seenChecks[check.Name] = true
		if !Proves(p, s, check, now) {
			deny("required_check_invalid:" + check.Name)
		}
	}
	for name := range p.RequiredChecks {
		if !seenChecks[name] {
			deny("required_check_missing:" + name)
		}
	}
	return finish(humans)
}

// ValidIdentifier checks the bounded opaque identifier format used by the evaluator.
func ValidIdentifier(s string) bool { return validID(s) }

// ValidObjectID checks a full, nonzero Git object ID, not its existence.
func ValidObjectID(s string) bool { return validObject(s) }

// ValidRevision checks structural validity, not authenticity or freshness.
func ValidRevision(r Revision) bool { return validRevision(r) }

// ValidPolicy checks that a policy is complete, bounded and satisfiable, not
// that its author was allowed to write it.
func ValidPolicy(p Policy) bool { return validPolicy(p) }
