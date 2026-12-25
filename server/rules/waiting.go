package rules

import (
	"time"

	"github.com/GoreeCloud/review/server/policies"
)

// What a change may be waiting for someone to do.
const (
	TaskReview  = "review"  // decide, or answer your own earlier request for changes
	TaskRevise  = "revise"  // as author: address an objection, a conflict or a failed check
	TaskCheck   = "check"   // as check producer: report a result
	TaskObserve = "observe" // as observer: report the current revision or a merge candidate
)

// Waiting lists what a change needs from one actor now, in a fixed order; it is
// never nil. It uses the same tests as policies.Evaluate, so a change that is
// ready waits for no person. A draft asks nobody for anything.
//
// It is a hint about whose turn it is. It grants nothing, and package ingest
// still decides whether the actor may do it.
func (r Rule) Waiting(s policies.Snapshot, actor string, now time.Time) []string {
	tasks := []string{}
	if !s.Open || s.Draft {
		return tasks
	}
	p := r.Policy
	if s.Revision.PolicyVersion != p.Version {
		// No evidence can be recorded until the change follows this version.
		if r.Observers[actor] {
			tasks = append(tasks, TaskObserve)
		}
		return tasks
	}
	approvals := 0
	objected := false // against the commits as they are now
	var mine *policies.Review
	for i, review := range s.Reviews {
		if policies.Approves(p, s, review, now) {
			approvals++
		}
		if policies.Objects(p, s, review) && review.Revision.Head == s.Revision.Head {
			objected = true
		}
		if review.Actor == actor {
			mine = &s.Reviews[i]
		}
	}
	results := map[string]policies.Check{}
	failed := false
	for _, check := range s.Checks {
		results[check.Name] = check
		_, required := p.RequiredChecks[check.Name]
		failed = failed || required && !check.Passed
	}

	if !s.Conflicted {
		// The reviewer looked at these exact commits; the next move is not theirs.
		answered := mine != nil && mine.State == policies.ChangesRequested && mine.Revision.Head == s.Revision.Head
		switch p.Reviewers[actor] {
		case policies.Human:
			objects := mine != nil && policies.Objects(p, s, *mine)
			needed := approvals < p.MinimumHumans && actor != s.Author && (mine == nil || !policies.Approves(p, s, *mine, now))
			if !answered && (objects || needed) {
				tasks = append(tasks, TaskReview)
			}
		case policies.Agent:
			if actor != s.Author && (mine == nil || mine.Revision.Head != s.Revision.Head) {
				tasks = append(tasks, TaskReview)
			}
		}
	}
	if actor == s.Author && (s.Conflicted || objected || failed) {
		tasks = append(tasks, TaskRevise)
	}
	if s.Conflicted {
		return tasks
	}
	if s.Candidate == "" {
		if r.Observers[actor] {
			tasks = append(tasks, TaskObserve)
		}
		return tasks
	}
	for name, producer := range p.RequiredChecks {
		result, reported := results[name]
		// A failed result is an answer; an expired one is not.
		if producer == actor && (!reported || result.Passed && !policies.Proves(p, s, result, now)) {
			return append(tasks, TaskCheck)
		}
	}
	return tasks
}
