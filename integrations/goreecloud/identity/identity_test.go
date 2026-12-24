package identity

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GoreeCloud/identity/integrations/oidc/accesstoken"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/GoreeCloud/review/server/api"
	"github.com/GoreeCloud/review/server/ingest"
	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
)

// issuer is a stand-in for one Identity Space. It signs real tokens over TLS
// and answers live checks. The real engine is tested in GoreeCloud/identity.
type issuer struct {
	*httptest.Server
	key     *rsa.PrivateKey
	mu      sync.Mutex
	revoked map[string]bool
	down    bool
}

const secret = "synthetic-introspection-secret"

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i := &issuer{key: key, revoked: map[string]bool{}}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /realms/personal/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]string{"issuer": i.name(), "jwks_uri": i.name() + "/certs", "introspection_endpoint": i.name() + "/introspect"})
	})
	mux.HandleFunc("GET /realms/personal/certs", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "one", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /realms/personal/introspect", func(w http.ResponseWriter, r *http.Request) {
		i.mu.Lock()
		defer i.mu.Unlock()
		if id, password, _ := r.BasicAuth(); i.down || id != Audience || password != secret {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		parsed, err := jwt.ParseSigned(r.FormValue("token"), []jose.SignatureAlgorithm{jose.RS256})
		claims := map[string]any{}
		if err != nil || parsed.Claims(&key.PublicKey, &claims) != nil || i.revoked[claims["jti"].(string)] {
			reply(w, map[string]bool{"active": false})
			return
		}
		claims["active"] = true
		reply(w, claims)
	})
	i.Server = httptest.NewTLSServer(mux)
	t.Cleanup(i.Close)
	return i
}

func (i *issuer) name() string { return i.URL + "/realms/personal" }

func (i *issuer) config() accesstoken.Config {
	pool := x509.NewCertPool()
	pool.AddCert(i.Certificate())
	return accesstoken.Config{Issuer: i.name(), Audience: Audience, Secret: secret, RootCAs: pool,
		Callers: map[string]accesstoken.CallerType{"review-app": accesstoken.Person, "assistant": accesstoken.Person, "agent": accesstoken.Service, "ci": accesstoken.Service, "sync": accesstoken.Service}}
}

func (i *issuer) connect(t *testing.T) *Authenticator {
	t.Helper()
	a, err := Connect(t.Context(), i.config())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// token signs a login. Changes override single claims; nil removes one.
func (i *issuer) token(t *testing.T, subject, client string, person bool, scope string, changes map[string]any) string {
	t.Helper()
	now := time.Now().Unix()
	claims := map[string]any{"iss": i.name(), "sub": subject, "aud": Audience, "azp": client, "client_id": client,
		"scope": scope, "jti": rand.Text(), "iat": now, "exp": now + 300}
	if person {
		claims["auth_time"] = now - 60
	}
	maps.Copy(claims, changes)
	maps.DeleteFunc(claims, func(_ string, v any) bool { return v == nil })
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key},
		(&jose.SignerOptions{}).WithType("at+jwt").WithHeader("kid", "one"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAuthenticate(t *testing.T) {
	i := newIssuer(t)
	a := i.connect(t)
	good := i.token(t, "person-1", "review-app", true, "review.decision.write openid", nil)
	want := ingest.Caller{Issuer: i.name(), Subject: "person-1", ClientID: "review-app", Person: true}
	if got, err := a.Authenticate(t.Context(), good, ingest.ScopeReview); err != nil || got != want {
		t.Fatalf("%+v %v", got, err)
	}
	service := i.token(t, "service-1", "agent", false, ingest.ScopeReview, nil)
	if got, err := a.Authenticate(t.Context(), service, ingest.ScopeReview); err != nil || got.Person {
		t.Fatalf("%+v %v", got, err)
	}
	old := time.Now().Add(-10 * time.Minute).Unix()
	parts := strings.Split(good, ".")
	for name, c := range map[string]struct {
		token string
		want  error
	}{
		"none":            {"", ingest.ErrUnauthenticated},
		"altered":         {parts[0] + "." + parts[1] + "x." + parts[2], ingest.ErrUnauthenticated},
		"expired":         {i.token(t, "p", "review-app", true, ingest.ScopeReview, map[string]any{"iat": old, "exp": old + 300}), ingest.ErrUnauthenticated},
		"other service":   {i.token(t, "p", "review-app", true, ingest.ScopeReview, map[string]any{"aud": "mesh-api"}), ingest.ErrUnauthenticated},
		"unknown client":  {i.token(t, "p", "other-app", true, ingest.ScopeReview, nil), ingest.ErrUnauthenticated},
		"agent as person": {i.token(t, "p", "agent", true, ingest.ScopeReview, nil), ingest.ErrUnauthenticated},
		"person as agent": {i.token(t, "p", "review-app", false, ingest.ScopeReview, nil), ingest.ErrUnauthenticated},
		"other scope":     {i.token(t, "p", "review-app", true, ingest.ScopeRead, nil), ingest.ErrForbidden},
		"wider scope":     {i.token(t, "p", "review-app", true, "review.decision review.decision.write.all", nil), ingest.ErrForbidden},
	} {
		if got, err := a.Authenticate(t.Context(), c.token, ingest.ScopeReview); !errors.Is(err, c.want) || got != (ingest.Caller{}) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	revoked := i.token(t, "p", "review-app", true, ingest.ScopeReview, map[string]any{"jti": "revoked"})
	i.revoked["revoked"] = true
	if _, err := a.Authenticate(t.Context(), revoked, ingest.ScopeReview); !errors.Is(err, ingest.ErrUnauthenticated) {
		t.Errorf("revoked: %v", err)
	}
	i.mu.Lock()
	i.down = true
	i.mu.Unlock()
	if _, err := a.Authenticate(t.Context(), good, ingest.ScopeReview); !errors.Is(err, ingest.ErrUnavailable) {
		t.Errorf("outage: %v", err)
	}
	// Otherwise complete, so only the audience can be the reason.
	other := i.config()
	other.Audience = "mesh-api"
	if _, err := Connect(t.Context(), other); !errors.Is(err, accesstoken.ErrConfiguration) {
		t.Errorf("another audience: %v", err)
	}
	forwarding := i.config()
	forwarding.Callers["mesh-api"] = accesstoken.Intermediary
	if _, err := Connect(t.Context(), forwarding); !errors.Is(err, accesstoken.ErrConfiguration) {
		t.Errorf("intermediary: %v", err)
	}
}

// --- the whole path: signed login, rules, PostgreSQL ---

func database(t *testing.T) (owner *sql.DB, service *postgres.Store) {
	t.Helper()
	raw := os.Getenv("REVIEW_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("REVIEW_TEST_DATABASE_URL is required; see server/store/postgres/integration")
	}
	open := func(name, role string) *sql.DB {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal("REVIEW_TEST_DATABASE_URL is not a URL")
		}
		u.Path = "/" + name
		if role != "" {
			q := u.Query()
			q.Set("role", role)
			u.RawQuery = q.Encode()
		}
		db, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	name := "review_test_" + strings.ToLower(rand.Text())
	admin := open("postgres", "")
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	owner = open(name, "")
	if err := postgres.Migrate(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	grants, err := os.ReadFile("../../../server/store/postgres/service-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ExecContext(t.Context(), string(grants)); err != nil {
		t.Fatal(err)
	}
	s, err := postgres.New(t.Context(), open(name, "goreecloud_review_service"))
	if err != nil {
		t.Fatal(err)
	}
	return owner, s
}

func TestSignedLoginToStoredReview(t *testing.T) {
	i := newIssuer(t)
	owner, store := database(t)
	ids := map[string]string{}
	for _, subject := range []string{"admin", "author", "human", "bot", "ci", "sync"} {
		id, err := store.RegisterActor(t.Context(), i.name(), subject, "Synthetic "+subject)
		if err != nil {
			t.Fatal(err)
		}
		ids[subject] = id
	}
	const target = "refs/heads/main"
	s := &ingest.Service{Logins: i.connect(t), Store: store, Rules: store, HumanClients: map[string]bool{"review-app": true},
		Administrators: map[string]bool{ids["admin"]: true}, Now: time.Now}
	if v, _, err := s.SetRule(t.Context(), i.token(t, "admin", "review-app", true, ingest.ScopeWriteRule, nil), ingest.Rule{
		Policy: policies.Policy{Repository: "repo-1", Target: target, MinimumHumans: 1, MaxEvidenceAge: time.Hour,
			Reviewers:      map[string]policies.ActorKind{ids["human"]: policies.Human, ids["bot"]: policies.Agent},
			RequiredChecks: map[string]string{"tests": ids["ci"]}},
		Authors: map[string]bool{ids["author"]: true}, Observers: map[string]bool{ids["sync"]: true}}, 0); err != nil || v != 1 {
		t.Fatalf("%d %v", v, err)
	}
	ref := ingest.Ref{Repository: "repo-1", Change: "change-1"}
	head, merge := strings.Repeat("a", 40), strings.Repeat("d", 40)
	n := 0
	id := func() string { n++; return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	person := func(subject, client, scope string) string { return i.token(t, subject, client, true, scope, nil) }
	service := func(subject, scope string) string {
		return i.token(t, subject, map[string]string{"bot": "agent"}[subject]+map[string]string{"ci": "ci", "sync": "sync"}[subject], false, scope, nil)
	}
	must := func(r ingest.Receipt, err error) {
		t.Helper()
		if err != nil || r.AlreadyRecorded {
			t.Fatalf("%+v %v", r, err)
		}
	}
	view := func() ingest.View {
		t.Helper()
		v, err := s.View(t.Context(), person("author", "review-app", ingest.ScopeRead), ref)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	must(s.Open(t.Context(), person("author", "review-app", ingest.ScopeAuthor),
		ingest.OpenRequest{EventID: id(), Ref: ref, Target: target, Head: head, Base: strings.Repeat("b", 40)}))
	must(s.ObserveCandidate(t.Context(), service("sync", ingest.ScopeObserve),
		ingest.ObserveCandidateRequest{EventID: id(), Ref: ref, Epoch: 1, Head: head, Candidate: merge}))
	must(s.RecordCheck(t.Context(), service("ci", ingest.ScopeCheck),
		ingest.CheckRequest{EventID: id(), Ref: ref, Epoch: view().CheckEpoch, Head: head, Candidate: merge, Name: "tests", Passed: true}))
	approve := func(token string) (ingest.Receipt, error) {
		return s.Decide(t.Context(), token, ingest.DecisionRequest{EventID: id(), Ref: ref, Epoch: view().ReviewEpoch, Head: head, State: policies.Approved})
	}
	must(approve(service("bot", ingest.ScopeReview)))
	if view().Decision.Ready {
		t.Fatal("an agent satisfied the human requirement")
	}
	for name, token := range map[string]string{
		"the human through an assistant": person("human", "assistant", ingest.ScopeReview),
		"the author":                     person("author", "review-app", ingest.ScopeReview),
	} {
		if _, err := approve(token); !errors.Is(err, ingest.ErrForbidden) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	login := person("human", "review-app", ingest.ScopeReview)
	q := ingest.DecisionRequest{EventID: id(), Ref: ref, Epoch: view().ReviewEpoch, Head: head, State: policies.Approved}
	must(s.Decide(t.Context(), login, q))
	if v := view(); !v.Decision.Ready || v.Decision.HumanApprovals != 1 {
		t.Fatalf("%+v", v.Decision)
	}
	before := view().Version
	if r, err := s.Decide(t.Context(), login, q); err != nil || !r.AlreadyRecorded || view().Version != before {
		t.Fatalf("captured request sent again: %+v %v", r, err)
	}

	// The stored record holds random IDs only, and still verifies.
	h, _, err := store.Load(t.Context(), ref.Repository, ref.Change)
	if err != nil {
		t.Fatal(err)
	}
	if e := h.Events()[len(h.Events())-1]; e.Actor != ids["human"] || e.Kind != reviews.ReviewRecorded {
		t.Fatalf("%+v", e)
	}
	var leaks int
	if err := owner.QueryRowContext(t.Context(), `SELECT count(*) FROM goreecloud_review.events
		WHERE convert_from(payload, 'UTF8') ~ 'human|author@|realms|review-app|Synthetic'`).Scan(&leaks); err != nil || leaks != 0 {
		t.Fatalf("%d events contain login details: %v", leaks, err)
	}

	// Signing the human out stops them at once, without waiting for expiry.
	last := i.token(t, "human", "review-app", true, ingest.ScopeReview, map[string]any{"jti": "signed-out"})
	i.mu.Lock()
	i.revoked["signed-out"] = true
	i.mu.Unlock()
	if _, err := approve(last); !errors.Is(err, ingest.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

// A person's signed login reaches PostgreSQL through the real HTTP server.
func TestSignedLoginOverHTTP(t *testing.T) {
	i := newIssuer(t)
	_, store := database(t)
	ids := map[string]string{}
	for _, subject := range []string{"admin", "author", "human", "ci"} {
		id, err := store.RegisterActor(t.Context(), i.name(), subject, "Synthetic "+subject)
		if err != nil {
			t.Fatal(err)
		}
		ids[subject] = id
	}
	limiter := api.NewLimiter(i.connect(t))
	var log bytes.Buffer
	h, err := api.New(api.Config{Limiter: limiter, Database: store.Ping, Log: slog.New(slog.NewTextHandler(&log, nil)),
		Service: &ingest.Service{Logins: limiter, Store: store, Rules: store, HumanClients: map[string]bool{"review-app": true},
			Administrators: map[string]bool{ids["admin"]: true}, Now: time.Now}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(h)
	defer server.Close()
	do := func(method, path, token string, body map[string]any, want int) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		q, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set("Authorization", "Bearer "+token)
		r, err := server.Client().Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil || r.StatusCode != want {
			t.Fatalf("%s %s: %d %v %v", method, path, r.StatusCode, out, err)
		}
		return out
	}
	person := func(subject, scope string) string { return i.token(t, subject, "review-app", true, scope, nil) }
	head := strings.Repeat("a", 40)
	rule := map[string]any{"repository": "repo-1", "target": "refs/heads/main", "expected_version": 0, "minimum_humans": 1, "max_evidence_age_seconds": 3600,
		"reviewers": map[string]string{ids["human"]: "human"}, "required_checks": map[string]string{"tests": ids["ci"]},
		"authors": []string{ids["author"]}, "observers": []string{}, "readers": []string{}}
	do("PUT", "/v1/rule", person("author", ingest.ScopeWriteRule), rule, 403)
	do("PUT", "/v1/rule", person("admin", ingest.ScopeWriteRule), rule, 200)
	do("POST", "/v1/changes", person("author", ingest.ScopeAuthor), map[string]any{"event_id": "00000000-0000-4000-8000-000000000001",
		"repository": "repo-1", "change": "change-1", "target": "refs/heads/main", "head": head, "base": strings.Repeat("b", 40), "draft": false}, 201)
	do("POST", "/v1/decisions", person("human", ingest.ScopeReview), map[string]any{"event_id": "00000000-0000-4000-8000-000000000002",
		"repository": "repo-1", "change": "change-1", "review_epoch": 1, "head": head, "state": "changes_requested"}, 201)
	view := do("GET", "/v1/change?repository=repo-1&change=change-1", person("author", ingest.ScopeRead), nil, 200)
	if view["ready"] != false || view["reviews"].([]any)[0].(map[string]any)["name"] != "Synthetic human" {
		t.Fatalf("%v", view)
	}
	do("GET", "/v1/change?repository=repo-1&change=change-1", person("author", ingest.ScopeReview), nil, 403)
	i.mu.Lock()
	i.down = true
	i.mu.Unlock()
	do("GET", "/v1/change?repository=repo-1&change=change-1", person("author", ingest.ScopeRead), nil, 503)
	if ready := do("GET", "/readyz", "", nil, 503); ready["login"] != "unavailable" || ready["database"] != "ok" {
		t.Fatalf("%v", ready)
	}
	for _, private := range []string{"Synthetic", head, ids["human"], "eyJ"} {
		if strings.Contains(log.String(), private) {
			t.Fatalf("log contains %s", private)
		}
	}
}
