package rules

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
)

func sample() Rule {
	return Rule{Policy: policies.Policy{Repository: "repo", Target: "refs/heads/main", Version: 3, MinimumHumans: 1, MaxEvidenceAge: time.Hour,
		Reviewers:      map[string]policies.ActorKind{"r2": policies.Agent, "r1": policies.Human},
		RequiredChecks: map[string]string{"tests": "ci", "lint": "ci"}},
		Authors: map[string]bool{"b": true, "a": true, "left": false}, Observers: map[string]bool{"o": true}}
}

// These bytes are stored. If this fails, add a format; do not change it.
const stored = `{"format":1,"minimum_humans":1,"max_evidence_age_seconds":3600,"reviewers":{"r1":"human","r2":"agent"},` +
	`"required_checks":{"lint":"ci","tests":"ci"},"authors":["a","b"],"observers":["o"],"readers":[]}`

func TestStoredFormIsStable(t *testing.T) {
	b, err := Encode(sample())
	if err != nil || string(b) != stored {
		t.Fatalf("%s %v", b, err)
	}
	r, err := Decode("repo", "refs/heads/main", 3, b)
	want := sample()
	delete(want.Authors, "left")
	want.Readers = map[string]bool{}
	if err != nil || !reflect.DeepEqual(r, want) {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestUnusableRulesAreRefused(t *testing.T) {
	many := map[string]bool{}
	for i := range maxActors {
		many[fmt.Sprint("a", i)] = true
	}
	for name, change := range map[string]func(*Rule){
		"no repository":  func(r *Rule) { r.Policy.Repository = "" },
		"no humans":      func(r *Rule) { r.Policy.MinimumHumans = 0 },
		"too few humans": func(r *Rule) { r.Policy.MinimumHumans = 2 },
		"no checks":      func(r *Rule) { r.Policy.RequiredChecks = nil },
		"part second":    func(r *Rule) { r.Policy.MaxEvidenceAge = time.Second + 1 },
		"too long":       func(r *Rule) { r.Policy.MaxEvidenceAge = 31 * 24 * time.Hour },
		"bad author":     func(r *Rule) { r.Authors = map[string]bool{"not valid": true} },
		"too many":       func(r *Rule) { r.Readers = many },
	} {
		r := sample()
		change(&r)
		if _, err := Encode(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDamagedDocumentsAreRefused(t *testing.T) {
	for name, b := range map[string]string{
		"empty": "", "other format": strings.Replace(stored, `"format":1`, `"format":2`, 1), "space": stored + " ",
		"extra": strings.Replace(stored, "{", `{"x":1,`, 1), "order": strings.Replace(stored, `["a","b"]`, `["b","a"]`, 1),
		"repeat": strings.Replace(stored, `["a","b"]`, `["a","a"]`, 1), "null": strings.Replace(stored, `"readers":[]`, `"readers":null`, 1),
		"overflow": strings.Replace(stored, "3600", "9223372036854775807", 1), "unsafe": strings.Replace(stored, `"minimum_humans":1`, `"minimum_humans":0`, 1),
		"oversized": stored + strings.Repeat(" ", MaxDocument),
	} {
		if _, err := Decode("repo", "refs/heads/main", 1, []byte(b)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Decode("repo", "refs/heads/main", 0, []byte(stored)); !errors.Is(err, ErrInvalid) {
		t.Error("version zero accepted")
	}
}

func TestInvolvement(t *testing.T) {
	r := sample()
	r.Readers = map[string]bool{"reader": true}
	for id, want := range map[string]bool{"r1": true, "r2": true, "ci": true, "a": true, "o": true, "reader": true, "left": false, "other": false, "": false} {
		if r.Involves(id) != want {
			t.Errorf("%s: %v", id, !want)
		}
	}
	if got := r.Actors(); !reflect.DeepEqual(got, []string{"a", "b", "ci", "o", "r1", "r2", "reader"}) {
		t.Fatal(got)
	}
}
