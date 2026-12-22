package witness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func clock() time.Time { return now }

func newLog(t *testing.T) (string, *Log) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "witness.log")
	if err := Create(path, now); err != nil {
		t.Fatal(err)
	}
	return path, reopen(t, path)
}

func reopen(t *testing.T, path string) *Log {
	t.Helper()
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func point(change string, version uint64, digest byte) reviews.Checkpoint {
	return reviews.Checkpoint{Repository: "repo", Change: change, Version: version, Digest: reviews.Digest{digest}}
}

func record(t *testing.T, l *Log, c reviews.Checkpoint) {
	t.Helper()
	if fresh, err := l.Record(c, now); err != nil || !fresh {
		t.Fatalf("%v %v", fresh, err)
	}
}

func TestLogSurvivesReopen(t *testing.T) {
	path, l := newLog(t)
	record(t, l, point("a", 1, 1))
	record(t, l, point("b", 5, 2))
	record(t, l, point("a", 3, 3))
	if fresh, err := l.Record(point("a", 3, 3), now); fresh || err != nil {
		t.Fatalf("repeat: %v %v", fresh, err)
	}
	l.Close()
	for _, open := range []func(string) (*Log, error){OpenLog, ReadLog} {
		got, err := open(path)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := got.Latest(reviews.Key{Repository: "repo", Change: "a"})
		b, _ := got.Latest(reviews.Key{Repository: "repo", Change: "b"})
		if a != point("a", 3, 3) || b != point("b", 5, 2) || got.Len() != 2 {
			t.Fatalf("%+v %+v", a, b)
		}
		got.Close()
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info.Mode(), err)
	}
}

func TestLogRefusesContradictions(t *testing.T) {
	_, l := newLog(t)
	record(t, l, point("a", 3, 3))
	for name, c := range map[string]reviews.Checkpoint{
		"older":          point("a", 2, 2),
		"same version":   point("a", 3, 4),
		"zero version":   point("b", 0, 1),
		"beyond limit":   point("b", reviews.MaxEvents+1, 1),
		"bad identifier": point("not valid", 1, 1),
	} {
		if fresh, err := l.Record(c, now); fresh || !errors.Is(err, ErrRegression) {
			t.Errorf("%s: %v %v", name, fresh, err)
		}
	}
	if c, _ := l.Latest(point("a", 3, 3).Key()); c != point("a", 3, 3) || l.Len() != 1 {
		t.Fatal("refused checkpoint changed the log")
	}
}

func TestLogIsNeverStartedOverSilently(t *testing.T) {
	path, l := newLog(t)
	if err := Create(path, now); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrote a log: %v", err)
	}
	if _, err := OpenLog(path); !errors.Is(err, ErrLog) {
		t.Fatalf("second writer: %v", err)
	}
	l.Close()
	missing := filepath.Join(t.TempDir(), "missing.log")
	for _, open := range []func(string) (*Log, error){OpenLog, ReadLog} {
		if _, err := open(missing); !errors.Is(err, ErrLog) {
			t.Fatalf("missing log: %v", err)
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("opening created a log")
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLog(path); !errors.Is(err, ErrLog) {
		t.Fatalf("emptied log: %v", err)
	}
}

func TestReadOnlyLogCannotRecord(t *testing.T) {
	path, _ := newLog(t)
	l, err := ReadLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Record(point("a", 1, 1), now); !errors.Is(err, ErrLog) {
		t.Fatal(err)
	}
}

func TestInterruptedWriteIsRecovered(t *testing.T) {
	path, l := newLog(t)
	record(t, l, point("a", 1, 1))
	l.Close()
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l = reopen(t, path)
	record(t, l, point("a", 2, 2))
	l.Close()
	longer, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Every possible cut through the second record must lose only that record.
	for cut := len(whole); cut < len(longer); cut++ {
		if err := os.WriteFile(path, longer[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		if r, err := ReadLog(path); err != nil || r.latest[point("a", 1, 1).Key()] != point("a", 1, 1) {
			t.Fatalf("cut %d: %v", cut, err)
		}
		l, err := OpenLog(path)
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		record(t, l, point("a", 2, 2))
		l.Close()
		if got, err := os.ReadFile(path); err != nil || string(got) != string(longer) {
			t.Fatalf("cut %d: not repaired: %v", cut, err)
		}
	}
}

// The next record can be shorter than the interrupted one, so overwriting it is
// not enough: the rest must be cut off.
func TestLongInterruptedWriteLeavesNothingBehind(t *testing.T) {
	path, l := newLog(t)
	record(t, l, point(strings.Repeat("long", 50), 1, 1))
	l.Close()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content[:len(content)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	l = reopen(t, path)
	record(t, l, point("a", 1, 2))
	l.Close()
	got, err := ReadLog(path)
	if err != nil || got.Len() != 1 {
		t.Fatalf("%v", err)
	}
	if after, _ := os.ReadFile(path); !strings.HasSuffix(string(after), "\n") || strings.Contains(string(after), "long") {
		t.Fatal("part of the interrupted write remains")
	}
}

func TestFailedWriteStopsRecording(t *testing.T) {
	_, l := newLog(t)
	l.file.Close()
	if fresh, err := l.Record(point("a", 1, 1), now); fresh || !errors.Is(err, ErrLog) {
		t.Fatalf("%v %v", fresh, err)
	}
	if _, ok := l.Latest(point("a", 1, 1).Key()); ok || !l.broken {
		t.Fatal("unsaved checkpoint is treated as recorded")
	}
}

func TestDamagedLogIsRefused(t *testing.T) {
	path, l := newLog(t)
	record(t, l, point("a", 1, 1))
	record(t, l, point("b", 1, 2))
	record(t, l, point("a", 2, 3))
	l.Close()
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(strings.TrimSuffix(string(good), "\n"), "\n")
	join := func(l ...string) string { return strings.Join(l, "") + "\n" }
	for name, content := range map[string]string{
		"edited version": strings.Replace(string(good), `"change":"b","version":1`, `"change":"b","version":2`, 1),
		"removed line":   join(lines[0], lines[1], lines[3]),
		"repeated line":  join(lines[0], lines[1], lines[1], lines[2]),
		"swapped lines":  join(lines[0], lines[2], lines[1], lines[3]),
		"no header":      join(lines[1:]...),
		"other kind":     strings.Replace(string(good), logKind, "something-else", 1),
		"other format":   strings.Replace(string(good), `{"format":1`, `{"format":2`, 1),
		"added spaces":   strings.Replace(string(good), `,"change"`, `, "change"`, 1),
		"blank line":     string(good) + "\n",
		"oversized line": string(good) + strings.Repeat("x", maxLine+1) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenLog(path); !errors.Is(err, ErrLog) {
				t.Fatalf("got %v", err)
			}
			if after, _ := os.ReadFile(path); string(after) != content {
				t.Fatal("refused log was modified")
			}
		})
	}
}

// store is an in-memory Source holding sealed records, so Load applies the real
// chain verification.
type store struct {
	records  map[reviews.Key][]reviews.Record
	order    []reviews.Key
	listErr  error
	loadErrs map[reviews.Key]error
}

func (s *store) Changes(_ context.Context, after reviews.Key, limit int) ([]reviews.Key, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	start := 0
	for i, k := range s.order {
		if k == after {
			start = i + 1
		}
	}
	return s.order[start:min(start+limit, len(s.order))], nil
}

func (s *store) Load(_ context.Context, repository, change string, anchors ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint, error) {
	k := reviews.Key{Repository: repository, Change: change}
	if err := s.loadErrs[k]; err != nil {
		return nil, reviews.Checkpoint{}, err
	}
	h, head, err := reviews.Open(repository, change, s.records[k])
	for _, a := range anchors {
		if err == nil && (a.Version > head.Version || s.records[k][a.Version-1].Digest != a.Digest) {
			return nil, reviews.Checkpoint{}, reviews.ErrIntegrity
		}
	}
	return h, head, err
}

// put replaces a history with one of n events; salt varies its content.
func (s *store) put(t *testing.T, change string, n int, salt string) reviews.Key {
	t.Helper()
	k := reviews.Key{Repository: "repo", Change: change}
	e := reviews.Event{ID: "create" + salt, Kind: reviews.Created, At: now, Author: "author", Open: true, Revision: policies.Revision{
		Repository: k.Repository, Change: k.Change, Target: "refs/heads/main",
		Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), PolicyVersion: 1}}
	h, err := reviews.New(e)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < n; i++ {
		e := reviews.Event{ID: fmt.Sprintf("e%d%s", i, salt), Kind: reviews.ReviewRecorded, At: now, ExpectedVersion: uint64(i),
			EvidenceEpoch: 1, Actor: "human", ReviewState: policies.Approved, Revision: e.Revision}
		if err := h.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	var previous reviews.Digest
	var records []reviews.Record
	for _, e := range h.Events() {
		r, err := reviews.Seal(previous, e)
		if err != nil {
			t.Fatal(err)
		}
		records, previous = append(records, r), r.Digest
	}
	if _, ok := s.records[k]; !ok {
		s.order = append(s.order, k)
	}
	s.records[k] = records
	return k
}

func newStore() *store {
	return &store{records: map[reviews.Key][]reviews.Record{}, loadErrs: map[reviews.Key]error{}}
}

func check(t *testing.T, s Source, l *Log, record bool) Report {
	t.Helper()
	r, err := Check(t.Context(), s, l, record, clock)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCheckRecordsAndFollowsGrowth(t *testing.T) {
	_, l := newLog(t)
	s := newStore()
	a := s.put(t, "a", 2, "")
	s.put(t, "b", 1, "")
	if r := check(t, s, l, false); r.Checked != 2 || r.Recorded != 0 || len(r.Failures) != 0 || l.Len() != 0 {
		t.Fatalf("verify only: %+v", r)
	}
	if r := check(t, s, l, true); r.Checked != 2 || r.Recorded != 2 || len(r.Failures) != 0 {
		t.Fatalf("first: %+v", r)
	}
	if r := check(t, s, l, true); r.Recorded != 0 || len(r.Failures) != 0 {
		t.Fatalf("unchanged: %+v", r)
	}
	s.put(t, "a", 5, "")
	if r := check(t, s, l, true); r.Recorded != 1 || len(r.Failures) != 0 {
		t.Fatalf("growth: %+v", r)
	}
	if c, _ := l.Latest(a); c.Version != 5 {
		t.Fatalf("%+v", c)
	}
}

func TestCheckDetectsChangedHistory(t *testing.T) {
	cases := map[string]func(*testing.T, *store){
		"rewritten":            func(t *testing.T, s *store) { s.put(t, "a", 3, "x") },
		"rewritten and longer": func(t *testing.T, s *store) { s.put(t, "a", 9, "x") },
		"shortened":            func(t *testing.T, s *store) { s.put(t, "a", 2, "") },
		"damaged":              func(_ *testing.T, s *store) { s.records[s.order[0]][1].Digest[0] ^= 1 },
		"missing":              func(_ *testing.T, s *store) { delete(s.records, s.order[0]); s.order = s.order[1:] },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, l := newLog(t)
			s := newStore()
			a := s.put(t, "a", 3, "")
			s.put(t, "b", 1, "")
			check(t, s, l, true)
			before, _ := l.Latest(a)
			change(t, s)
			s.put(t, "b", 2, "")
			for range 2 { // It must keep failing, not be accepted the second time.
				r := check(t, s, l, true)
				if len(r.Failures) != 1 || r.Failures[0].Change != "a" || !r.Failures[0].Integrity {
					t.Fatalf("%+v", r)
				}
			}
			if after, _ := l.Latest(a); after != before {
				t.Fatal("failed history replaced its checkpoint")
			}
			if b, _ := l.Latest(reviews.Key{Repository: "repo", Change: "b"}); b.Version != 2 {
				t.Fatal("one failure stopped other histories from being recorded")
			}
		})
	}
}

func TestCheckSeparatesOutagesFromDamage(t *testing.T) {
	_, l := newLog(t)
	s := newStore()
	a := s.put(t, "a", 1, "")
	s.loadErrs[a] = errors.New("connection reset")
	if r := check(t, s, l, true); len(r.Failures) != 1 || r.Failures[0].Integrity || r.Recorded != 0 {
		t.Fatalf("%+v", r)
	}
	s.listErr = errors.New("connection refused")
	if r, err := Check(t.Context(), s, l, true, clock); err == nil || !reflect.DeepEqual(r, Report{}) {
		t.Fatalf("unfinished pass produced a report: %+v %v", r, err)
	}
	s.listErr = nil
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Check(ctx, s, l, true, clock); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	delete(s.loadErrs, a)
	l.file.Close()
	if _, err := Check(t.Context(), s, l, true, clock); !errors.Is(err, ErrLog) {
		t.Fatalf("unsaved checkpoint: %v", err)
	}
}

func TestCheckReadsEveryPage(t *testing.T) {
	_, l := newLog(t)
	s := newStore()
	for i := range pageSize + 1 {
		s.put(t, fmt.Sprintf("c%04d", i), 1, "")
	}
	if r := check(t, s, l, true); r.Checked != pageSize+1 || r.Recorded != pageSize+1 {
		t.Fatalf("%+v", r)
	}
}

type repeating struct{ *store }

func (r repeating) Changes(ctx context.Context, _ reviews.Key, limit int) ([]reviews.Key, error) {
	return r.store.Changes(ctx, reviews.Key{}, limit)
}

func TestCheckStopsOnRepeatingList(t *testing.T) {
	_, l := newLog(t)
	s := newStore()
	for i := range pageSize {
		s.put(t, fmt.Sprintf("c%04d", i), 1, "")
	}
	if _, err := Check(t.Context(), repeating{s}, l, false, clock); err == nil {
		t.Fatal("endless list accepted")
	}
}
