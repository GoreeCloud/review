// Package rules defines who may do what in one repository and target branch,
// and the canonical form in which a rule is stored.
package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/GoreeCloud/review/server/policies"
)

// ErrInvalid means a rule could never work or cannot be stored exactly.
var ErrInvalid = errors.New("invalid rule")

const (
	format = 1
	// MaxDocument bounds a stored rule and matches the database schema.
	MaxDocument = 65536
	maxActors   = 500
)

// Rule is the server-owned configuration for one repository and target branch.
// Every map is keyed by actor ID.
type Rule struct {
	// Policy lists the reviewers and, for each required check, the one actor
	// whose results count. Its version is the version of the whole rule.
	Policy policies.Policy
	// Authors may open changes.
	Authors map[string]bool
	// Observers are services that report what the repository contains: new
	// commits, status and merge candidates.
	Observers map[string]bool
	// Readers may read without any other part in the change.
	Readers map[string]bool
}

// Involves reports whether an actor has any part in changes under this rule.
func (r Rule) Involves(actor string) bool {
	_, reviewer := r.Policy.Reviewers[actor]
	return reviewer || r.Authors[actor] || r.Observers[actor] || r.Readers[actor] ||
		slices.Contains(slices.Collect(maps.Values(r.Policy.RequiredChecks)), actor)
}

// Actors returns every actor ID in the rule once, in order.
func (r Rule) Actors() []string {
	ids := slices.Collect(maps.Keys(r.Policy.Reviewers))
	ids = slices.AppendSeq(ids, maps.Values(r.Policy.RequiredChecks))
	for _, set := range []map[string]bool{r.Authors, r.Observers, r.Readers} {
		ids = append(ids, Members(set)...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// Members lists a set in order; the result is never nil.
func Members(set map[string]bool) []string {
	list := []string{}
	for id, in := range set {
		if in {
			list = append(list, id)
		}
	}
	slices.Sort(list)
	return list
}

// Set builds a set from a list.
func Set(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, id := range list {
		m[id] = true
	}
	return m
}

type document struct {
	Format                int                           `json:"format"`
	MinimumHumans         int                           `json:"minimum_humans"`
	MaxEvidenceAgeSeconds int64                         `json:"max_evidence_age_seconds"`
	Reviewers             map[string]policies.ActorKind `json:"reviewers"`
	RequiredChecks        map[string]string             `json:"required_checks"`
	Authors               []string                      `json:"authors"`
	Observers             []string                      `json:"observers"`
	Readers               []string                      `json:"readers"`
}

// Encode validates a rule and returns its canonical bytes. The repository,
// target and version are stored beside the document, not inside it.
func Encode(r Rule) ([]byte, error) {
	p := r.Policy
	p.Version = max(p.Version, 1) // assigned by the store
	if !policies.ValidPolicy(p) || p.MaxEvidenceAge%time.Second != 0 || len(r.Actors()) > maxActors {
		return nil, ErrInvalid
	}
	for _, id := range r.Actors() {
		if !policies.ValidIdentifier(id) {
			return nil, ErrInvalid
		}
	}
	b, err := json.Marshal(document{format, p.MinimumHumans, int64(p.MaxEvidenceAge / time.Second), p.Reviewers, p.RequiredChecks,
		Members(r.Authors), Members(r.Observers), Members(r.Readers)})
	if err != nil || len(b) > MaxDocument {
		return nil, ErrInvalid
	}
	return b, nil
}

// Decode restores a stored rule and refuses anything that Encode would not have
// written.
func Decode(repository, target string, version uint64, b []byte) (Rule, error) {
	var d document
	if len(b) > MaxDocument || json.Unmarshal(b, &d) != nil || d.Format != format ||
		d.MaxEvidenceAgeSeconds > int64(30*24*time.Hour/time.Second) {
		return Rule{}, ErrInvalid
	}
	r := Rule{Policy: policies.Policy{Repository: repository, Target: target, Version: version, MinimumHumans: d.MinimumHumans,
		Reviewers: d.Reviewers, RequiredChecks: d.RequiredChecks, MaxEvidenceAge: time.Duration(d.MaxEvidenceAgeSeconds) * time.Second},
		Authors: Set(d.Authors), Observers: Set(d.Observers), Readers: Set(d.Readers)}
	if again, err := Encode(r); version == 0 || err != nil || !bytes.Equal(again, b) {
		return Rule{}, ErrInvalid
	}
	return r, nil
}
