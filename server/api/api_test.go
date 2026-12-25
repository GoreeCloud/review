package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/ingest"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
	"github.com/GoreeCloud/review/server/store/postgres"
)

const issuer = "https://identity.example/realms/personal"

var (
	head  = strings.Repeat("a", 40)
	base  = strings.Repeat("b", 40)
	merge = strings.Repeat("c", 40)
)

func actor(s string) string { return "actor-" + s }
func id(n int) string       { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// fake is an Authenticator, Store and Rules in memory with the real history
// rules. A token is "subject client person|service".
type fake struct {
	mu       sync.Mutex
	history  *reviews.History
	rule     ingest.Rule
	version  uint64
	loginErr error
	storeErr error
	damaged  bool
	block    chan struct{}
	waiting  atomic.Int32
	deadline time.Time
}

func (f *fake) Authenticate(ctx context.Context, token, scope string) (ingest.Caller, error) {
	if f.block != nil {
		f.waiting.Add(1)
		<-f.block
	}
	f.mu.Lock()
	f.deadline, _ = ctx.Deadline()
	f.mu.Unlock()
	p := strings.Fields(token)
	switch {
	case f.loginErr != nil:
		return ingest.Caller{}, f.loginErr
	case len(p) != 3:
		return ingest.Caller{}, ingest.ErrUnauthenticated
	}
	return ingest.Caller{Issuer: issuer, Subject: p[0], ClientID: p[1], Person: p[2] == "person"}, nil
}

func (f *fake) FindActor(_ context.Context, _, subject string) (string, error) {
	if subject == "stranger" {
		return "", postgres.ErrUnknownActor
	}
	return actor(subject), nil
}

func (f *fake) Actor(_ context.Context, id string) (postgres.Actor, error) {
	return postgres.Actor{ID: id, DisplayName: "Name of " + id}, nil
}

func (f *fake) Load(context.Context, string, string, ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.history == nil {
		return nil, reviews.Checkpoint{}, postgres.ErrNotFound
	}
	if f.damaged {
		return nil, reviews.Checkpoint{}, fmt.Errorf("%w: record 1", reviews.ErrIntegrity)
	}
	h, err := reviews.Replay(f.history.Events())
	return h, reviews.Checkpoint{}, err
}

func (f *fake) Append(_ context.Context, e reviews.Event) (postgres.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.storeErr != nil {
		return postgres.Result{}, f.storeErr
	}
	r := postgres.Result{Head: reviews.Checkpoint{Version: e.ExpectedVersion + 1}}
	if f.history == nil {
		h, err := reviews.New(e)
		f.history = h
		return r, err
	}
	if events := f.history.Events(); e.ExpectedVersion < uint64(len(events)) && events[e.ExpectedVersion] == e {
		r.AlreadyRecorded = true
		return r, nil
	}
	return r, f.history.Append(e)
}

func (f *fake) Rule(_ context.Context, repository, target string) (ingest.Rule, error) {
	if f.version == 0 || repository != "repo" || target != "refs/heads/main" {
		return ingest.Rule{}, postgres.ErrNotFound
	}
	r := f.rule
	r.Policy.Version = f.version
	return r, nil
}

func (f *fake) RulesInvolving(_ context.Context, id string) ([]ingest.Rule, error) {
	r, err := f.Rule(context.Background(), "repo", "refs/heads/main")
	if err != nil || !r.Involves(id) {
		return nil, nil
	}
	return []ingest.Rule{r}, nil
}

func (f *fake) List(_ context.Context, targets []postgres.Target, open bool, after postgres.Position, _ int) ([]postgres.Indexed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(targets) == 0 || f.history == nil || after != (postgres.Position{}) {
		return nil, nil
	}
	_, s := f.history.Snapshot()
	if s.Open != open {
		return nil, nil
	}
	return []postgres.Indexed{{Position: postgres.Position{UpdatedAt: time.Now(), Repository: "repo", Change: "c1"}, Target: "refs/heads/main", Snapshot: &s}}, nil
}

func (f *fake) PutRule(_ context.Context, rule ingest.Rule, expected uint64, _ string) (uint64, bool, error) {
	if expected != f.version {
		return 0, false, reviews.ErrConflict
	}
	if _, err := rules.Encode(rule); err != nil {
		return 0, false, err
	}
	f.rule, f.version = rule, expected+1
	return f.version, false, nil
}

type world struct {
	*fake
	http.Handler
	limiter *Limiter
	log     *bytes.Buffer
	dbErr   error
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{fake: &fake{}, log: &bytes.Buffer{}}
	w.limiter = NewLimiter(w.fake)
	h, err := New(Config{Limiter: w.limiter, Database: func(context.Context) error { return w.dbErr }, Log: slog.New(slog.NewJSONHandler(w.log, nil)),
		Service: &ingest.Service{Logins: w.limiter, Rules: w.fake, Store: w.fake, HumanClients: map[string]bool{"app": true},
			Administrators: map[string]bool{actor("admin"): true}, Now: time.Now}})
	if err != nil {
		t.Fatal(err)
	}
	w.Handler = h
	return w
}

func (w *world) do(method, path, token string, body any) *httptest.ResponseRecorder {
	var r io.Reader = http.NoBody
	if s, ok := body.(string); ok {
		r = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	q := httptest.NewRequest(method, path, r)
	if body != nil {
		q.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		q.Header.Set("Authorization", "Bearer "+token)
	}
	out := httptest.NewRecorder()
	w.ServeHTTP(out, q)
	return out
}

type m map[string]any

func with(a m, changes m) m {
	out := m{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range changes {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

func newRule() m {
	return m{"repository": "repo", "target": "refs/heads/main", "expected_version": 0, "minimum_humans": 1, "max_evidence_age_seconds": 3600,
		"reviewers": m{actor("reviewer"): "human"}, "required_checks": m{"tests": actor("ci")}, "authors": []string{actor("author")},
		"observers": []string{actor("sync")}, "readers": []string{}}
}

func newChange() m {
	return m{"event_id": id(1), "repository": "repo", "change": "c1", "target": "refs/heads/main", "head": head, "base": base, "draft": false}
}

const (
	admin    = "admin app person"
	author   = "author app person"
	reviewer = "reviewer app person"
	ci       = "ci runner service"
	watcher  = "sync sync service"
	viewPath = "/v1/change?repository=repo&change=c1"
)

func want(t *testing.T, r *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var p problem
	if code != "" {
		if err := json.Unmarshal(r.Body.Bytes(), &p); err != nil || r.Header().Get("Content-Type") != "application/problem+json" || p.Status != status || p.Title == "" {
			t.Fatalf("not a problem answer: %s", r.Body)
		}
	}
	if r.Code != status || p.Code != code {
		t.Fatalf("got %d %s, want %d %s: %s", r.Code, p.Code, status, code, r.Body)
	}
	if r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing protective headers")
	}
}

func (w *world) start(t *testing.T) {
	t.Helper()
	want(t, w.do("PUT", "/v1/rule", admin, newRule()), 200, "")
	want(t, w.do("POST", "/v1/changes", author, newChange()), 201, "")
}

func TestWholeReviewOverHTTP(t *testing.T) {
	w := newWorld(t)
	w.start(t)
	ref := m{"repository": "repo", "change": "c1"}
	want(t, w.do("POST", "/v1/observations/candidate", watcher, with(ref, m{"event_id": id(2), "check_epoch": 1, "head": head, "candidate": merge})), 201, "")
	want(t, w.do("POST", "/v1/checks", ci, with(ref, m{"event_id": id(3), "check_epoch": 2, "head": head, "candidate": merge, "name": "tests", "passed": true})), 201, "")
	decision := with(ref, m{"event_id": id(4), "review_epoch": 1, "head": head, "state": "approved"})
	want(t, w.do("POST", "/v1/decisions", reviewer, decision), 201, "")
	again := w.do("POST", "/v1/decisions", reviewer, decision)
	want(t, again, 200, "")
	if got := strings.TrimSpace(again.Body.String()); got != `{"event_id":"`+id(4)+`","version":4,"already_recorded":true}` {
		t.Fatal(got)
	}
	r := w.do("GET", viewPath, author, nil)
	want(t, r, 200, "")
	var v changeReply
	if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil || !v.Ready || v.Approvals != 1 || len(v.Blockers) != 0 || v.Version != 4 ||
		v.Reviews[0].Name != "Name of "+actor("reviewer") || !v.Reviews[0].Current || v.AuthorName != "Name of "+actor("author") || !v.Checks[0].Passed {
		t.Fatalf("%s %v", r.Body, err)
	}
	want(t, w.do("POST", "/v1/observations/revision", watcher, with(ref, m{"event_id": id(5), "review_epoch": 1, "head": merge, "base": base})), 201, "")
	want(t, w.do("POST", "/v1/observations/status", watcher, with(ref, m{"event_id": id(6), "review_epoch": 5, "open": true, "draft": true, "conflicted": false})), 201, "")
	want(t, w.do("POST", "/v1/decisions", reviewer, with(decision, m{"event_id": id(7)})), 409, "stale")
	if strings.Contains(w.do("GET", viewPath, author, nil).Body.String(), `"reviews":null`) {
		t.Fatal("empty lists must not be null")
	}
}

func TestLists(t *testing.T) {
	w := newWorld(t)
	w.start(t)
	list := func(token, query string) listReply {
		t.Helper()
		r := w.do("GET", "/v1/changes?"+query, token, nil)
		want(t, r, 200, "")
		for _, null := range []string{`"changes":null`, `"waiting_for_you":null`, `"blockers":null`} {
			if strings.Contains(r.Body.String(), null) {
				t.Fatalf("empty lists must not be null: %s", r.Body)
			}
		}
		var out listReply
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := list(reviewer, "list=waiting")
	if len(got.Changes) != 1 || got.Next != "" {
		t.Fatalf("%+v", got)
	}
	c := got.Changes[0]
	if c.Repository != "repo" || c.Change != "c1" || c.Target != "refs/heads/main" || c.Head != head || c.Version != 1 || !c.Open || c.Draft || c.Ready || c.Damaged ||
		c.Author != actor("author") || c.AuthorName != "Name of "+actor("author") || !slices.Equal(c.Waiting, []string{"review"}) || c.UpdatedAt.IsZero() ||
		!slices.Equal(c.Blockers, []string{"insufficient_independent_humans", "merge_candidate_missing", "required_check_missing:tests"}) {
		t.Fatalf("%+v", c)
	}
	for _, empty := range []string{"list=others", "list=closed"} {
		if got := list(reviewer, empty); len(got.Changes) != 0 {
			t.Fatalf("%s: %+v", empty, got)
		}
	}
	if got := list(author, "list=others"); len(got.Changes) != 1 || len(got.Changes[0].Waiting) != 0 {
		t.Fatalf("%+v", got)
	}
	if got := list("nobody app person", "list=others"); len(got.Changes) != 0 {
		t.Fatalf("shown to someone with no part: %+v", got)
	}
	for query, code := range map[string]string{"": "malformed", "list=": "malformed", "list=waiting&list=others": "malformed", "list=waiting&after=": "malformed",
		"list=waiting&limit=5": "malformed", "list=all": "invalid", "list=waiting&after=x": "invalid"} {
		want(t, w.do("GET", "/v1/changes?"+query, reviewer, nil), map[string]int{"malformed": 400, "invalid": 422}[code], code)
	}
	w.log.Reset()
	w.damaged = true
	got = list(reviewer, "list=waiting")
	if len(got.Changes) != 1 || !got.Changes[0].Damaged || got.Changes[0].Ready || !slices.Equal(got.Changes[0].Blockers, []string{"history_damaged"}) {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(w.log.String(), `"level":"ERROR","msg":"damaged histories in a list","count":1`) || strings.Contains(w.log.String(), "repo") {
		t.Fatalf("log: %s", w.log)
	}
}

func TestRules(t *testing.T) {
	w := newWorld(t)
	path := "/v1/rule?repository=repo&target=refs/heads/main"
	want(t, w.do("GET", path, admin, nil), 404, "not_found")
	for name, token := range map[string]string{"author": author, "service": "admin app service", "another client": "admin assistant person"} {
		if r := w.do("PUT", "/v1/rule", token, newRule()); r.Code != 403 || w.version != 0 {
			t.Errorf("%s changed a rule: %d", name, r.Code)
		}
	}
	want(t, w.do("PUT", "/v1/rule", admin, newRule()), 200, "")
	want(t, w.do("GET", path, author, nil), 403, "forbidden")
	r := w.do("GET", path, admin, nil)
	want(t, r, 200, "")
	var got, expected m
	json.Unmarshal(r.Body.Bytes(), &got)
	b, _ := json.Marshal(with(newRule(), m{"expected_version": nil, "version": 1}))
	json.Unmarshal(b, &expected)
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("%v\n%v", got, expected)
	}
	want(t, w.do("PUT", "/v1/rule", admin, newRule()), 409, "stale")
	for name, change := range map[string]m{"no humans": {"minimum_humans": 0}, "impossible": {"minimum_humans": 2}, "no checks": {"required_checks": m{}},
		// 2^55 more seconds than an hour wraps around to exactly one hour.
		"overflowing age": {"max_evidence_age_seconds": 3600 + 1<<55}, "negative age": {"max_evidence_age_seconds": -1}} {
		if r := w.do("PUT", "/v1/rule", admin, with(newRule(), with(change, m{"expected_version": 1}))); r.Code != 422 {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
}

func TestLoginsOverHTTP(t *testing.T) {
	w := newWorld(t)
	w.start(t)
	r := w.do("GET", viewPath, "", nil)
	want(t, r, 401, "login_refused")
	if r.Header().Get("WWW-Authenticate") != `Bearer error="invalid_token"` {
		t.Fatal(r.Header())
	}
	want(t, w.do("GET", viewPath, "stranger app person", nil), 403, "forbidden")
	want(t, w.do("GET", viewPath, "outsider app person", nil), 404, "not_found")
	// The same answer as for a change that does not exist.
	exists, missing := w.do("GET", viewPath, "outsider app person", nil), newWorld(t).do("GET", viewPath, "outsider app person", nil)
	if exists.Code != missing.Code || exists.Body.String() != missing.Body.String() {
		t.Fatalf("an outsider can tell that a change exists: %s %s", exists.Body, missing.Body)
	}
	for name, values := range map[string][]string{"two": {"Bearer " + author, "Bearer " + author}, "basic": {"Basic " + author}, "bare": {author}} {
		q := httptest.NewRequest("GET", viewPath, nil)
		q.Header["Authorization"] = values
		out := httptest.NewRecorder()
		w.ServeHTTP(out, q)
		if out.Code != 401 {
			t.Errorf("%s: %d", name, out.Code)
		}
	}
	w.loginErr = ingest.ErrInsufficientScope
	r = w.do("GET", viewPath, author, nil)
	want(t, r, 403, "insufficient_scope")
	if r.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope"` {
		t.Fatal(r.Header())
	}
	w.loginErr = ingest.ErrUnavailable
	r = w.do("POST", "/v1/changes", author, newChange())
	want(t, r, 503, "login_unavailable")
	if r.Header().Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
}

func TestMalformedRequests(t *testing.T) {
	w := newWorld(t)
	w.start(t)
	good, _ := json.Marshal(newChange())
	cases := map[string]string{
		"empty": "", "not JSON": "x", "array": "[]", "null": "null", "two values": string(good) + "{}",
		"missing draft": strings.Replace(string(good), `"draft":false,`, "", 1),
		"null draft":    strings.Replace(string(good), `"draft":false`, `"draft":null`, 1),
		"extra field":   strings.Replace(string(good), "{", `{"author":"actor-admin",`, 1),
		"wrong case":    strings.Replace(string(good), `"draft"`, `"Draft"`, 1),
		"wrong type":    strings.Replace(string(good), `"draft":false`, `"draft":"false"`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) { want(t, w.do("POST", "/v1/changes", author, body), 400, "malformed") })
	}
	want(t, w.do("POST", "/v1/changes", author, `{"event_id":"`+strings.Repeat("x", maxBody)+`"}`), 413, "too_large")
	q := httptest.NewRequest("POST", "/v1/changes", bytes.NewReader(good))
	q.Header.Set("Content-Type", "text/plain")
	out := httptest.NewRecorder()
	w.ServeHTTP(out, q)
	want(t, out, 415, "json_required")
	for _, path := range []string{"/v1/change", "/v1/change?repository=repo", viewPath + "&change=c2", viewPath + "&extra=1", "/v1/change?repository=&change=c1"} {
		want(t, w.do("GET", path, author, nil), 400, "malformed")
	}
	want(t, w.do("DELETE", "/v1/changes", author, nil), 404, "no_such_operation")
	want(t, w.do("GET", "/", "", nil), 404, "no_such_operation")
	want(t, w.do("POST", "/v1/changes", author, with(newChange(), m{"event_id": "Fix by Jordan"})), 422, "invalid")
	want(t, w.do("POST", "/v1/changes", author, with(newChange(), m{"head": merge})), 409, "event_id_used")
}

func TestFaultsRevealNothing(t *testing.T) {
	for stored, code := range map[error]string{
		fmt.Errorf("%w: record 3: secret-detail", reviews.ErrIntegrity): "internal",
		errors.New("dial db.internal:5432: secret-detail"):              "internal",
		fmt.Errorf("%w: secret-detail", postgres.ErrOutcomeUnknown):     "outcome_unknown",
		fmt.Errorf("%w: secret-detail", reviews.ErrLimit):               "history_full",
	} {
		w := newWorld(t)
		w.start(t)
		w.storeErr = stored
		r := w.do("POST", "/v1/decisions", reviewer, m{"event_id": id(4), "repository": "repo", "change": "c1", "review_epoch": 1, "head": head, "state": "approved"})
		if !strings.Contains(r.Body.String(), `"code":"`+code+`"`) || strings.Contains(r.Body.String(), "secret-detail") {
			t.Errorf("%v: %s", stored, r.Body)
		}
		logged := w.log.String()
		if r.Code >= 500 != strings.Contains(logged, "secret-detail") {
			t.Errorf("%v: fault missing from the log, or ordinary refusal explained there", stored)
		}
		for _, private := range []string{reviewer, "Bearer", id(4), head, "repository"} {
			if strings.Contains(logged, private) {
				t.Errorf("log contains %q", private)
			}
		}
		if !strings.Contains(logged, r.Header().Get("Request-Id")) || r.Header().Get("Request-Id") == "" {
			t.Error("answer and log cannot be matched")
		}
	}
}

func TestCallersAreLimitedSeparately(t *testing.T) {
	w := newWorld(t)
	w.start(t)
	clock := time.Now()
	w.limiter.now = func() time.Time { return clock }
	refused := 0
	for range burst + 10 {
		if w.do("GET", viewPath, author, nil).Code == 429 {
			refused++
		}
	}
	if refused < 10 || refused > 11 {
		t.Fatalf("%d refused", refused)
	}
	want(t, w.do("GET", viewPath, author, nil), 429, "rate_limited")
	want(t, w.do("GET", viewPath, reviewer, nil), 200, "")
	clock = clock.Add(time.Second)
	for range perSecond {
		want(t, w.do("GET", viewPath, author, nil), 200, "")
	}
	want(t, w.do("GET", viewPath, author, nil), 429, "rate_limited")
	clock = clock.Add(-time.Hour) // A clock that steps back grants nothing.
	want(t, w.do("GET", viewPath, author, nil), 429, "rate_limited")
}

func TestMissingLoginIsRefusedWithoutAskingTheIssuer(t *testing.T) {
	f := &scopeProbe{}
	if _, err := NewLimiter(f).Authenticate(t.Context(), "", "scope"); !errors.Is(err, ingest.ErrUnauthenticated) || f.scope != "" {
		t.Fatalf("%v %q", err, f.scope)
	}
}

func TestLimiterMemoryIsBounded(t *testing.T) {
	f := &fake{}
	l := NewLimiter(f)
	clock := time.Now()
	l.now = func() time.Time { return clock }
	for i := range maxCallers {
		if _, err := l.Authenticate(t.Context(), fmt.Sprintf("s%d app person", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Authenticate(t.Context(), "one-more app person", ""); !errors.Is(err, ErrRateLimited) || len(l.callers) != maxCallers {
		t.Fatalf("%v %d", err, len(l.callers))
	}
	clock = clock.Add(time.Minute)
	if _, err := l.Authenticate(t.Context(), "one-more app person", ""); err != nil || len(l.callers) != 1 {
		t.Fatalf("%v %d", err, len(l.callers))
	}
}

func TestBusyServerRefusesInsteadOfQueueing(t *testing.T) {
	w := newWorld(t)
	w.start(t)
	w.block = make(chan struct{})
	var wg sync.WaitGroup
	for range maxInFlight {
		wg.Go(func() { w.do("GET", viewPath, author, nil) })
	}
	for limit := time.Now().Add(5 * time.Second); w.waiting.Load() < maxInFlight; time.Sleep(time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatalf("only %d of %d requests were admitted", w.waiting.Load(), maxInFlight)
		}
	}
	want(t, w.do("GET", viewPath, author, nil), 503, "busy")
	want(t, w.do("GET", "/livez", "", nil), 200, "")
	close(w.block)
	wg.Wait()
	if w.deadline.IsZero() {
		t.Fatal("requests have no deadline")
	}
	for range maxInFlight + 1 { // every slot was given back
		if r := w.do("GET", viewPath, reviewer, nil); r.Code == 503 {
			t.Fatal("slots leaked")
		}
	}
}

func TestReadiness(t *testing.T) {
	w := newWorld(t)
	want(t, w.do("GET", "/readyz", "", nil), 200, "")
	w.dbErr = errors.New("secret-detail")
	r := w.do("GET", "/readyz", "", nil)
	if r.Code != 503 || strings.TrimSpace(r.Body.String()) != `{"database":"unavailable","login":"ok"}` {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	w.dbErr = nil
	w.loginErr = ingest.ErrUnavailable
	w.do("GET", viewPath, author, nil)
	if r := w.do("GET", "/readyz", "", nil); r.Code != 503 || !strings.Contains(r.Body.String(), `"login":"unavailable"`) {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	w.loginErr = ingest.ErrUnauthenticated // a refusal neither proves nor ends an outage
	w.do("GET", viewPath, author, nil)
	want(t, w.do("GET", "/readyz", "", nil), 503, "")
	w.loginErr = nil
	w.do("GET", viewPath, author, nil)
	want(t, w.do("GET", "/readyz", "", nil), 200, "")
}

func TestConfiguration(t *testing.T) {
	f := &fake{}
	l := NewLimiter(f)
	good := Config{Service: &ingest.Service{Logins: l}, Limiter: l, Database: func(context.Context) error { return nil }, Log: slog.New(slog.DiscardHandler)}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"no service": func(c *Config) { c.Service = nil }, "no limiter": func(c *Config) { c.Limiter = nil }, "no database": func(c *Config) { c.Database = nil },
		"no log": func(c *Config) { c.Log = nil }, "limiter bypassed": func(c *Config) { c.Service = &ingest.Service{Logins: f} },
	} {
		c := good
		change(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	s := Server("127.0.0.1:0", http.NotFoundHandler())
	if s.ReadHeaderTimeout == 0 || s.ReadTimeout == 0 || s.WriteTimeout <= requestTimeout || s.IdleTimeout == 0 || s.MaxHeaderBytes == 0 {
		t.Fatalf("%+v", s)
	}
}

// The published contract and the code must describe the same interface.
func TestContractMatchesCode(t *testing.T) {
	type schema struct {
		Properties map[string]struct{ Enum []string }
		Required   []string
		Additional *bool `json:"additionalProperties"`
	}
	type content map[string]struct {
		Schema struct {
			Ref string `json:"$ref"`
		}
	}
	var doc struct {
		Paths map[string]map[string]struct {
			RequestBody *struct{ Content content }
			Parameters  []struct{ Name string }
			Responses   map[string]struct{ Content content }
			Security    []map[string][]string
		}
		Components struct{ Schemas map[string]schema }
	}
	r := newWorld(t).do("GET", "/v1/openapi.json", "", nil)
	want(t, r, 200, "")
	if err := json.Unmarshal(r.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	same := func(name string, value any) {
		t.Helper()
		s, ok := doc.Components.Schemas[strings.TrimPrefix(name, "#/components/schemas/")]
		names := fields(reflect.TypeOf(value))
		slices.Sort(names)
		slices.Sort(s.Required)
		properties := []string{}
		for p := range s.Properties {
			properties = append(properties, p)
		}
		slices.Sort(properties)
		if !ok || s.Additional == nil || *s.Additional || !slices.Equal(names, s.Required) || !slices.Equal(names, properties) {
			t.Errorf("%s: contract %v, code %v", name, properties, names)
		}
	}
	replies := map[string]any{"/v1/change GET": changeReply{}, "/v1/changes GET": listReply{}, "/v1/rule GET": ruleReply{}, "/v1/rule PUT": versionReply{}}
	operations := 0
	for path, methods := range doc.Paths {
		operations += len(methods)
		for method := range methods {
			if !slices.ContainsFunc(routes, func(r route) bool { return r.path == path && r.method == strings.ToUpper(method) }) {
				t.Errorf("contract describes %s %s, which does not exist", method, path)
			}
		}
	}
	if operations != len(routes) {
		t.Errorf("contract has %d operations, code has %d", operations, len(routes))
	}
	for _, r := range routes {
		op, ok := doc.Paths[r.path][strings.ToLower(r.method)]
		if !ok {
			t.Errorf("%s %s is not in the contract", r.method, r.path)
			continue
		}
		if (r.request == nil) != (op.RequestBody == nil) {
			t.Errorf("%s: body", r.path)
		} else if r.request != nil {
			same(op.RequestBody.Content["application/json"].Schema.Ref, r.request)
		}
		reply, ok := replies[r.path+" "+r.method]
		if !ok {
			reply = receiptReply{}
			same(op.Responses["201"].Content["application/json"].Schema.Ref, reply)
		}
		same(op.Responses["200"].Content["application/json"].Schema.Ref, reply)
	}
	same("ListedChange", listedReply{})
	same("Review", reviewReply{})
	same("CheckResult", checkReply{})
	same("Problem", problem{})
	codes := []string{"internal", "no_such_operation"}
	for _, p := range problems {
		codes = append(codes, p.Code)
	}
	slices.Sort(codes)
	if published := doc.Components.Schemas["Problem"].Properties["code"].Enum; !slices.Equal(published, slices.Compact(codes)) {
		t.Errorf("problem codes: contract %v, code %v", published, slices.Compact(codes))
	}
	// Each operation asks for the scope the contract names.
	for _, r := range routes {
		f := &scopeProbe{}
		l := NewLimiter(f)
		h, _ := New(Config{Service: &ingest.Service{Logins: l}, Limiter: l, Database: func(context.Context) error { return nil }, Log: slog.New(slog.DiscardHandler)})
		op := doc.Paths[r.path][strings.ToLower(r.method)]
		path := r.path
		body := m{}
		if r.request == nil {
			for i, p := range op.Parameters {
				path += string("?&"[min(i, 1)]) + p.Name + "=x"
			}
		} else {
			b, _ := json.Marshal(r.request)
			json.Unmarshal(b, &body)
			for k, v := range body {
				if v == nil {
					body[k] = map[bool]any{true: m{}, false: []string{}}[k == "reviewers" || k == "required_checks"]
				}
			}
			if _, ok := body["max_evidence_age_seconds"]; ok {
				body["max_evidence_age_seconds"] = 1
			}
		}
		(&world{Handler: h}).do(r.method, path, "x", body)
		if got := op.Security[0]["identity"]; len(got) != 1 || got[0] != f.scope {
			t.Errorf("%s %s: contract scope %v, code %q", r.method, r.path, got, f.scope)
		}
	}
}

type scopeProbe struct{ scope string }

func (s *scopeProbe) Authenticate(_ context.Context, _, scope string) (ingest.Caller, error) {
	s.scope = scope
	return ingest.Caller{}, ingest.ErrUnauthenticated
}
