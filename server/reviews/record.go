package reviews

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/GoreeCloud/review/server/policies"
)

// ErrIntegrity means stored records do not form the history they claim to be.
// It is never retryable and must not be resolved by discarding records.
var ErrIntegrity = errors.New("review history integrity failure")

const (
	recordFormat = 1
	// MaxPayload bounds one canonical event. Identifiers are at most 200 bytes.
	MaxPayload = 4096
	// digestDomain separates event digests from any other SHA-256 use. The
	// PostgreSQL schema independently recomputes digests with the same prefix.
	digestDomain = "goreecloud-review/event/v1\x00"
)

// Digest is a SHA-256 link in one change's history chain.
type Digest [sha256.Size]byte

func (d Digest) String() string { return hex.EncodeToString(d[:]) }

// Record is one event in canonical form, linked to the record before it.
type Record struct {
	Sequence uint64
	Previous Digest
	Digest   Digest
	Payload  []byte
}

// Checkpoint names an exact history prefix. The chain alone cannot expose an
// attacker who rewrites every record or drops the newest ones; comparing with a
// checkpoint kept outside the database can.
type Checkpoint struct {
	Repository string
	Change     string
	Version    uint64
	Digest     Digest
}

type wireRevision struct {
	Repository    string `json:"repository"`
	Change        string `json:"change"`
	Target        string `json:"target"`
	Head          string `json:"head"`
	Base          string `json:"base"`
	PolicyVersion uint64 `json:"policy_version"`
}

// wireEvent fixes the persisted field names and order. Any change to it needs a
// new recordFormat, because existing digests cover these exact bytes.
type wireEvent struct {
	Format          int                  `json:"format"`
	ID              string               `json:"id"`
	ExpectedVersion uint64               `json:"expected_version"`
	EvidenceEpoch   uint64               `json:"evidence_epoch"`
	Kind            Kind                 `json:"kind"`
	At              time.Time            `json:"at"`
	Revision        wireRevision         `json:"revision"`
	Author          string               `json:"author"`
	Open            bool                 `json:"open"`
	Draft           bool                 `json:"draft"`
	Conflicted      bool                 `json:"conflicted"`
	Candidate       string               `json:"candidate"`
	Actor           string               `json:"actor"`
	ReviewState     policies.ReviewState `json:"review_state"`
	CheckName       string               `json:"check_name"`
	Producer        string               `json:"producer"`
	Passed          bool                 `json:"passed"`
}

// EncodeEvent returns the canonical bytes of an event, or ErrInvalid if the
// event cannot be represented without loss. It does not apply history rules.
func EncodeEvent(e Event) ([]byte, error) {
	e.At = e.At.UTC()
	payload, err := marshalEvent(e)
	if err != nil || len(payload) > MaxPayload {
		return nil, ErrInvalid
	}
	if decoded, err := DecodeEvent(payload); err != nil || decoded != e {
		return nil, ErrInvalid
	}
	return payload, nil
}

func marshalEvent(e Event) ([]byte, error) {
	return json.Marshal(wireEvent{
		Format: recordFormat, ID: e.ID, ExpectedVersion: e.ExpectedVersion,
		EvidenceEpoch: e.EvidenceEpoch, Kind: e.Kind, At: e.At,
		Revision: wireRevision(e.Revision), Author: e.Author, Open: e.Open,
		Draft: e.Draft, Conflicted: e.Conflicted, Candidate: e.Candidate,
		Actor: e.Actor, ReviewState: e.ReviewState, CheckName: e.CheckName,
		Producer: e.Producer, Passed: e.Passed,
	})
}

// DecodeEvent accepts only canonical bytes: unknown, duplicate, reordered or
// trailing content is refused, so one event has exactly one representation.
func DecodeEvent(payload []byte) (Event, error) {
	if len(payload) > MaxPayload {
		return Event{}, ErrInvalid
	}
	var w wireEvent
	if err := json.Unmarshal(payload, &w); err != nil || w.Format != recordFormat {
		return Event{}, ErrInvalid
	}
	e := Event{
		ID: w.ID, ExpectedVersion: w.ExpectedVersion, EvidenceEpoch: w.EvidenceEpoch,
		Kind: w.Kind, At: w.At.UTC(), Revision: policies.Revision(w.Revision),
		Author: w.Author, Open: w.Open, Draft: w.Draft, Conflicted: w.Conflicted,
		Candidate: w.Candidate, Actor: w.Actor, ReviewState: w.ReviewState,
		CheckName: w.CheckName, Producer: w.Producer, Passed: w.Passed,
	}
	canonical, err := marshalEvent(e)
	if err != nil || !bytes.Equal(canonical, payload) {
		return Event{}, ErrInvalid
	}
	return e, nil
}

func link(previous Digest, payload []byte) Digest {
	h := sha256.New()
	h.Write([]byte(digestDomain))
	h.Write(previous[:])
	h.Write(payload)
	return Digest(h.Sum(nil))
}

// Seal links an event to the digest before it. Creation uses the zero digest.
func Seal(previous Digest, e Event) (Record, error) {
	payload, err := EncodeEvent(e)
	if err != nil {
		return Record{}, err
	}
	return Record{Sequence: e.ExpectedVersion + 1, Previous: previous, Digest: link(previous, payload), Payload: payload}, nil
}

// Open verifies a complete record sequence for one change and replays it. Every
// failure is ErrIntegrity: a stored history that no longer replays is damaged,
// and must not look like a retryable version conflict to a caller.
func Open(repository, change string, records []Record) (*History, Checkpoint, error) {
	fail := func(sequence int, reason string) (*History, Checkpoint, error) {
		return nil, Checkpoint{}, fmt.Errorf("%w: record %d: %s", ErrIntegrity, sequence, reason)
	}
	if len(records) == 0 || len(records) > MaxEvents {
		return fail(len(records), "record count out of range")
	}
	events := make([]Event, len(records))
	var previous Digest
	for i, r := range records {
		n := i + 1
		if r.Sequence != uint64(n) {
			return fail(n, "sequence gap")
		}
		if r.Previous != previous || r.Digest != link(previous, r.Payload) {
			return fail(n, "digest mismatch")
		}
		e, err := DecodeEvent(r.Payload)
		if err != nil {
			return fail(n, "payload is not canonical")
		}
		if e.Revision.Repository != repository || e.Revision.Change != change {
			return fail(n, "belongs to another change")
		}
		events[i] = e
		previous = r.Digest
	}
	h, err := Replay(events)
	if err != nil {
		return fail(len(records), "does not replay: "+err.Error())
	}
	return h, Checkpoint{Repository: repository, Change: change, Version: uint64(len(records)), Digest: previous}, nil
}

// Key identifies one change's history.
type Key struct {
	Repository string
	Change     string
}

// Key returns the history this checkpoint belongs to.
func (c Checkpoint) Key() Key { return Key{c.Repository, c.Change} }
