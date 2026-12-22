package reviews

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// goldenDigest was also computed independently of this package, from the
// documented prefix, a zero previous digest and the payload below.
const goldenDigest = "688ff16a05866cdb648a541d3739e48714046bd2cd0a9ace8af91199e98fdb1a"

func seal(t *testing.T, events []Event) []Record {
	t.Helper()
	var previous Digest
	records := make([]Record, 0, len(events))
	for _, e := range events {
		r, err := Seal(previous, e)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
		previous = r.Digest
	}
	return records
}

func sealedReady(t *testing.T) (*History, []Record) {
	t.Helper()
	h := newHistory(t)
	ready(t, h)
	return h, seal(t, h.Events())
}

// The expected bytes and digest are the persisted format. If this test fails,
// introduce a new format; do not update the constants.
func TestRecordFormatIsStable(t *testing.T) {
	r, err := Seal(Digest{}, initial())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"format":1,"id":"create","expected_version":0,"evidence_epoch":0,"kind":"created","at":"2026-12-13T12:00:00Z",` +
		`"revision":{"repository":"repo","change":"change","target":"refs/heads/main","head":"` + strings.Repeat("a", 40) +
		`","base":"` + strings.Repeat("b", 40) + `","policy_version":1},"author":"author","open":true,"draft":false,` +
		`"conflicted":false,"candidate":"","actor":"","review_state":"","check_name":"","producer":"","passed":false}`
	if string(r.Payload) != want {
		t.Fatalf("payload changed:\n%s", r.Payload)
	}
	if got := r.Digest.String(); got != goldenDigest {
		t.Fatalf("digest changed: %s", got)
	}
}

func TestOpenRoundTrip(t *testing.T) {
	h, records := sealedReady(t)
	got, head, err := Open("repo", "change", records)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Events(), h.Events()) || !isReady(got) {
		t.Fatal("history changed by storage format")
	}
	want := Checkpoint{"repo", "change", 4, records[3].Digest}
	if head != want {
		t.Fatalf("head %+v", head)
	}
}

func TestEncodeNormalizesTimeWithoutLoss(t *testing.T) {
	e := initial()
	e.At = now.Add(123456789 * time.Nanosecond).In(time.FixedZone("x", -6*3600))
	p, err := EncodeEvent(e)
	if err != nil {
		t.Fatal(err)
	}
	d, err := DecodeEvent(p)
	if err != nil || !d.At.Equal(e.At) || d.At.Location() != time.UTC || d.At.Nanosecond() != 123456789 {
		t.Fatalf("%v %v", d.At, err)
	}
}

func TestEncodeRefusesLoss(t *testing.T) {
	cases := map[string]func(*Event){
		"invalid UTF-8":    func(e *Event) { e.Author = "\xff" },
		"unencodable year": func(e *Event) { e.At = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
		"oversized":        func(e *Event) { e.Author = strings.Repeat("a", MaxPayload) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			e := initial()
			change(&e)
			if _, err := Seal(Digest{}, e); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestDecodeRefusesNonCanonical(t *testing.T) {
	p, err := EncodeEvent(initial())
	if err != nil {
		t.Fatal(err)
	}
	s := string(p)
	cases := map[string]string{
		"empty":          "",
		"not JSON":       "nope",
		"trailing space": s + " ",
		"second value":   s + "{}",
		"unknown field":  strings.Replace(s, `{"format"`, `{"extra":1,"format"`, 1),
		"duplicate":      strings.Replace(s, `"open":true`, `"open":false,"open":true`, 1),
		"missing field":  strings.Replace(s, `,"passed":false`, "", 1),
		"field case":     strings.Replace(s, `"open"`, `"Open"`, 1),
		"other format":   strings.Replace(s, `"format":1`, `"format":2`, 1),
		"local time":     strings.Replace(s, "12:00:00Z", "06:00:00-06:00", 1),
		"oversized":      s + strings.Repeat(" ", MaxPayload),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeEvent([]byte(payload)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestOpenDetectsTampering(t *testing.T) {
	reseal := func(records []Record) {
		var previous Digest
		for i := range records {
			records[i].Previous = previous
			records[i].Digest = link(previous, records[i].Payload)
			previous = records[i].Digest
		}
	}
	cases := map[string]func([]Record) []Record{
		"none":    func([]Record) []Record { return nil },
		"dropped": func(r []Record) []Record { return append(r[:1:1], r[2:]...) },
		"swapped": func(r []Record) []Record { r[1], r[2] = r[2], r[1]; return r },
		"edited payload": func(r []Record) []Record {
			r[3].Payload = bytes.Replace(r[3].Payload, []byte("producer"), []byte("impostor"), 1)
			return r
		},
		"edited digest":   func(r []Record) []Record { r[3].Digest[0] ^= 1; return r },
		"edited previous": func(r []Record) []Record { r[0].Previous[0] = 1; return r },
		"resealed noncanonical": func(r []Record) []Record {
			r[1].Payload = append(r[1].Payload, ' ')
			reseal(r)
			return r
		},
		// Correct digests do not excuse a history the domain rules would refuse.
		"resealed wrong candidate": func(r []Record) []Record {
			r[3].Payload = bytes.Replace(r[3].Payload, []byte(strings.Repeat("c", 40)), []byte(strings.Repeat("d", 40)), 1)
			reseal(r)
			return r
		},
		// Replay reports this one as a version conflict; storage must not.
		"resealed wrong version": func(r []Record) []Record {
			r[3].Payload = bytes.Replace(r[3].Payload, []byte(`"expected_version":3`), []byte(`"expected_version":2`), 1)
			reseal(r)
			return r
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, records := sealedReady(t)
			h, head, err := Open("repo", "change", change(records))
			if !errors.Is(err, ErrIntegrity) || h != nil || head != (Checkpoint{}) {
				t.Fatalf("got %v %v %v", h, head, err)
			}
			if errors.Is(err, ErrConflict) {
				t.Fatal("damage reported as a retryable conflict")
			}
		})
	}
	_, records := sealedReady(t)
	for _, key := range [][2]string{{"other", "change"}, {"repo", "other"}} {
		if _, _, err := Open(key[0], key[1], records); !errors.Is(err, ErrIntegrity) {
			t.Fatalf("history accepted for %v: %v", key, err)
		}
	}
}

func FuzzDecodeEvent(f *testing.F) {
	p, err := EncodeEvent(initial())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(p)
	f.Add([]byte(`{"format":1}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		e, err := DecodeEvent(payload)
		if err != nil {
			return
		}
		again, err := marshalEvent(e)
		if err != nil || !bytes.Equal(again, payload) {
			t.Fatalf("two encodings for one event: %q", payload)
		}
	})
}
