package policies

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func fixture() (Policy, Snapshot, time.Time) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	r := Revision{"repo-1", "change-1", "refs/heads/main", strings.Repeat("a", 40), strings.Repeat("b", 40), 1}
	p := Policy{"repo-1", "refs/heads/main", 1, 1, map[string]ActorKind{"reviewer": Human, "author": Human, "bot": Agent}, map[string]string{"test": "trusted-ci"}, time.Hour}
	s := Snapshot{Revision: r, Author: "author", Open: true, Candidate: strings.Repeat("c", 40), Reviews: []Review{{"reviewer", r, Approved, now}}, Checks: []Check{{"test", "trusted-ci", r, strings.Repeat("c", 40), true, now}}}
	return p, s, now
}
func TestEvaluate(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Policy, *Snapshot, time.Time)
		reason string
	}{
		{"valid", func(*Policy, *Snapshot, time.Time) {}, ""},
		{"author cannot approve", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Actor = "author" }, "insufficient_independent_humans"},
		{"agent cannot approve", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Actor = "bot" }, "insufficient_independent_humans"},
		{"head changed", func(_ *Policy, s *Snapshot, _ time.Time) { s.Revision.Head = strings.Repeat("d", 40) }, "insufficient_independent_humans"},
		{"base changed", func(_ *Policy, s *Snapshot, _ time.Time) { s.Revision.Base = strings.Repeat("d", 40) }, "insufficient_independent_humans"},
		{"other change", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Revision.Change = "other" }, "insufficient_independent_humans"},
		{"other repo", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Revision.Repository = "other" }, "insufficient_independent_humans"},
		{"other target", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Revision.Target = "refs/heads/other" }, "insufficient_independent_humans"},
		{"policy drift", func(p *Policy, _ *Snapshot, _ time.Time) { p.Version++ }, "policy_context_mismatch"},
		{"old policy approval", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Revision.PolicyVersion++ }, "insufficient_independent_humans"},
		{"revoked", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].State = Revoked }, "insufficient_independent_humans"},
		{"requested changes", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].State = ChangesRequested }, "changes_requested"},
		{"old blocking change", func(_ *Policy, s *Snapshot, n time.Time) {
			s.Reviews[0].State = ChangesRequested
			s.Reviews[0].ObservedAt = n.Add(-2 * time.Hour)
		}, "changes_requested"},
		{"objection survives new head", func(_ *Policy, s *Snapshot, _ time.Time) {
			s.Reviews[0].State = ChangesRequested
			s.Reviews[0].Revision.Head = strings.Repeat("d", 40)
		}, "changes_requested"},
		{"objection survives policy version", func(p *Policy, s *Snapshot, _ time.Time) {
			s.Reviews[0].State = ChangesRequested
			p.Version = 2
			s.Revision.PolicyVersion = 2
		}, "changes_requested"},
		{"unknown reviewer on old head", func(_ *Policy, s *Snapshot, _ time.Time) {
			s.Reviews[0].Actor = "stranger"
			s.Reviews[0].Revision.Head = strings.Repeat("d", 40)
		}, "ambiguous_or_unknown_review"},
		{"unknown reviewer on newer policy", func(_ *Policy, s *Snapshot, _ time.Time) {
			s.Reviews[0].Actor = "stranger"
			s.Reviews[0].Revision.PolicyVersion = 9
		}, "ambiguous_or_unknown_review"},
		{"expired approval", func(_ *Policy, s *Snapshot, n time.Time) {
			s.Reviews[0].ObservedAt = n.Add(-time.Hour - time.Nanosecond)
		}, "insufficient_independent_humans"},
		{"age boundary", func(_ *Policy, s *Snapshot, n time.Time) { s.Reviews[0].ObservedAt = n.Add(-time.Hour) }, ""},
		{"future approval", func(_ *Policy, s *Snapshot, n time.Time) { s.Reviews[0].ObservedAt = n.Add(time.Nanosecond) }, "invalid_review_evidence"},
		{"duplicate reviewer", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews = append(s.Reviews, s.Reviews[0]) }, "ambiguous_or_unknown_review"},
		{"unknown reviewer", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].Actor = "stranger" }, "ambiguous_or_unknown_review"},
		{"invalid state", func(_ *Policy, s *Snapshot, _ time.Time) { s.Reviews[0].State = "unknown" }, "invalid_review_state"},
		{"draft", func(_ *Policy, s *Snapshot, _ time.Time) { s.Draft = true }, "change_not_ready"},
		{"closed", func(_ *Policy, s *Snapshot, _ time.Time) { s.Open = false }, "change_not_ready"},
		{"conflict", func(_ *Policy, s *Snapshot, _ time.Time) { s.Conflicted = true }, "change_conflicted"},
		{"candidate changed", func(_ *Policy, s *Snapshot, _ time.Time) { s.Candidate = strings.Repeat("d", 40) }, "required_check_invalid:test"},
		{"failed check", func(_ *Policy, s *Snapshot, _ time.Time) { s.Checks[0].Passed = false }, "required_check_invalid:test"},
		{"wrong producer", func(_ *Policy, s *Snapshot, _ time.Time) { s.Checks[0].Producer = "unknown" }, "required_check_invalid:test"},
		{"stale check", func(_ *Policy, s *Snapshot, n time.Time) { s.Checks[0].ObservedAt = n.Add(-2 * time.Hour) }, "required_check_invalid:test"},
		{"future check", func(_ *Policy, s *Snapshot, n time.Time) { s.Checks[0].ObservedAt = n.Add(time.Second) }, "required_check_invalid:test"},
		{"duplicate check", func(_ *Policy, s *Snapshot, _ time.Time) { s.Checks = append(s.Checks, s.Checks[0]) }, "ambiguous_or_unknown_check"},
		{"missing check", func(_ *Policy, s *Snapshot, _ time.Time) { s.Checks = nil }, "required_check_missing:test"},
		{"unexpected check", func(_ *Policy, s *Snapshot, _ time.Time) { s.Checks[0].Name = "unknown" }, "ambiguous_or_unknown_check"},
		{"zero policy quorum", func(p *Policy, _ *Snapshot, _ time.Time) { p.MinimumHumans = 0 }, "invalid_policy_or_clock"},
		{"impossible quorum", func(p *Policy, _ *Snapshot, _ time.Time) { p.MinimumHumans = 5 }, "invalid_policy_or_clock"},
		{"no checks", func(p *Policy, _ *Snapshot, _ time.Time) { p.RequiredChecks = nil }, "invalid_policy_or_clock"},
		{"unknown actor kind", func(p *Policy, _ *Snapshot, _ time.Time) { p.Reviewers["reviewer"] = "unknown" }, "invalid_policy_or_clock"},
		{"invalid lifetime", func(p *Policy, _ *Snapshot, _ time.Time) { p.MaxEvidenceAge = 0 }, "invalid_policy_or_clock"},
		{"zero object", func(_ *Policy, s *Snapshot, _ time.Time) { s.Revision.Head = strings.Repeat("0", 40) }, "invalid_snapshot"},
		{"short object", func(_ *Policy, s *Snapshot, _ time.Time) { s.Candidate = "abc" }, "invalid_snapshot"},
		{"invalid target", func(_ *Policy, s *Snapshot, _ time.Time) { s.Revision.Target = "" }, "invalid_snapshot"},
		{"no candidate", func(_ *Policy, s *Snapshot, _ time.Time) { s.Candidate = "" }, "merge_candidate_missing"},
		{"no candidate, empty check", func(_ *Policy, s *Snapshot, _ time.Time) { s.Candidate, s.Checks[0].Candidate = "", "" }, "required_check_invalid:test"},
		{"sha length mismatch", func(_ *Policy, s *Snapshot, _ time.Time) { s.Candidate = strings.Repeat("a", 64) }, "invalid_snapshot"},
		{"policy scope", func(p *Policy, _ *Snapshot, _ time.Time) { p.Repository = "other" }, "policy_context_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, s, n := fixture()
			tc.change(&p, &s, n)
			d := Evaluate(p, s, n)
			if tc.reason == "" {
				if !d.Ready || len(d.Reasons) != 0 || d.HumanApprovals != 1 {
					t.Fatalf("unexpected decision %#v", d)
				}
				return
			}
			if d.Ready {
				t.Fatal("unsafe ready")
			}
			for _, r := range d.Reasons {
				if r == tc.reason {
					return
				}
			}
			t.Fatalf("expected %s, got %#v", tc.reason, d)
		})
	}
}
func TestDeterministicReasons(t *testing.T) {
	p, s, n := fixture()
	p.RequiredChecks["second"] = "trusted-ci"
	s.Checks = nil
	s.Reviews = nil
	s.Draft = true
	want := []string{"change_not_ready", "insufficient_independent_humans", "required_check_missing:second", "required_check_missing:test"}
	for i := 0; i < 30; i++ {
		if d := Evaluate(p, s, n); !reflect.DeepEqual(d.Reasons, want) || d.Ready {
			t.Fatalf("%#v", d)
		}
	}
}
func TestDistinctHumans(t *testing.T) {
	p, s, n := fixture()
	p.Reviewers["other"] = Human
	p.MinimumHumans = 2
	if Evaluate(p, s, n).Ready {
		t.Fatal("one approval met two-person quorum")
	}
	s.Reviews = append(s.Reviews, Review{"other", s.Revision, Approved, n})
	if d := Evaluate(p, s, n); !d.Ready || d.HumanApprovals != 2 {
		t.Fatalf("%#v", d)
	}
}
func TestZeroClock(t *testing.T) {
	p, s, _ := fixture()
	if Evaluate(p, s, time.Time{}).Ready {
		t.Fatal("zero clock accepted")
	}
}
func TestSHA256(t *testing.T) {
	p, s, n := fixture()
	s.Revision.Head = strings.Repeat("a", 64)
	s.Revision.Base = strings.Repeat("b", 64)
	s.Candidate = strings.Repeat("c", 64)
	s.Reviews[0].Revision = s.Revision
	s.Checks[0].Revision = s.Revision
	s.Checks[0].Candidate = s.Candidate
	if !Evaluate(p, s, n).Ready {
		t.Fatal("valid SHA-256 rejected")
	}
}

func TestObjectionAuthority(t *testing.T) {
	setup := func() (Policy, Snapshot, time.Time) {
		p, s, n := fixture()
		p.Version = 2
		p.Reviewers["other"] = Human
		s.Revision.PolicyVersion = 2
		s.Checks[0].Revision = s.Revision
		old := s.Reviews[0]
		old.State = ChangesRequested
		s.Reviews = []Review{{"other", s.Revision, Approved, n}, old}
		return p, s, n
	}
	p, s, n := setup()
	if d := Evaluate(p, s, n); d.Ready || !reflect.DeepEqual(d.Reasons, []string{"changes_requested"}) {
		t.Fatalf("another approval cleared an objection: %#v", d)
	}
	delete(p.Reviewers, "reviewer")
	if d := Evaluate(p, s, n); !d.Ready {
		t.Fatalf("removed reviewer still blocks: %#v", d)
	}
	s.Reviews = append(s.Reviews, s.Reviews[1])
	if Evaluate(p, s, n).Ready {
		t.Fatal("duplicate removed reviewer accepted")
	}
	p, s, n = setup()
	p.Reviewers["reviewer"] = Agent
	if d := Evaluate(p, s, n); !d.Ready {
		t.Fatalf("agent objection blocks: %#v", d)
	}
	p, s, n = setup()
	s.Reviews[1].Revision.Change = "other"
	if d := Evaluate(p, s, n); !d.Ready {
		t.Fatalf("objection crossed changes: %#v", d)
	}
}
