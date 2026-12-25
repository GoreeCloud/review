package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run the real program against a real identity engine and a real
// PostgreSQL server, both disposable. tools/test-server.sh starts the engine.
//
//	REVIEW_TEST_DATABASE_URL        superuser URL of a disposable server
//	REVIEW_TEST_IDENTITY_URL        https address of the engine
//	REVIEW_TEST_IDENTITY_CA         its certificate
//	REVIEW_TEST_IDENTITY_PASSWORD   its bootstrap administrator's password
//	REVIEW_TEST_IDENTITY_SOURCE     checkout of GoreeCloud/identity

func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is required; see tools/test-server.sh", name)
	}
	return v
}

// --- database ---

type database struct {
	owner                            *sql.DB
	ownerURL, serviceURL, privacyURL string // files
}

func newDatabase(t *testing.T) database {
	t.Helper()
	base, err := url.Parse(env(t, "REVIEW_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("REVIEW_TEST_DATABASE_URL is not a URL")
	}
	name := "review_test_" + strings.ToLower(rand.Text())
	at := func(database string, user *url.Userinfo) string {
		u := *base
		u.Path = "/" + database
		if user != nil {
			u.User = user
		}
		return u.String()
	}
	connect := func(u string) *sql.DB {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	admin := connect(at("postgres", nil))
	exe := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exe(admin, "CREATE DATABASE "+name)
	logins := map[string]string{"service": name + "_s", "privacy": name + "_p"}
	t.Cleanup(func() {
		for _, q := range []string{"DROP DATABASE " + name + " WITH (FORCE)", "DROP ROLE IF EXISTS " + logins["service"], "DROP ROLE IF EXISTS " + logins["privacy"]} {
			if _, err := admin.ExecContext(context.Background(), q); err != nil {
				t.Error(err)
			}
		}
	})
	d := database{owner: connect(at(name, nil)), ownerURL: write(t, at(name, nil), 0o600)}
	for range 2 { // repeating is safe
		if code, out := call(t, "migrate", "-database-url-file", d.ownerURL); code != 0 {
			t.Fatal(out)
		}
	}
	files := map[string]*string{"service": &d.serviceURL, "privacy": &d.privacyURL}
	for role, login := range logins {
		password := rand.Text()
		exe(admin, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' IN ROLE goreecloud_review_%s", login, password, role))
		*files[role] = write(t, at(name, url.UserPassword(login, password)), 0o600)
	}
	return d
}

// --- identity engine ---

type engine struct {
	t      *testing.T
	client *http.Client
	base   string
	realm  string
	admin  string
	secret string // Review's own
}

func (e *engine) issuer() string { return e.base + "/realms/" + e.realm }

func (e *engine) send(method, path string, body any, want int) []byte {
	e.t.Helper()
	b, _ := json.Marshal(body)
	q, err := http.NewRequestWithContext(e.t.Context(), method, e.base+path, bytes.NewReader(b))
	if err != nil {
		e.t.Fatal(err)
	}
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("Authorization", "Bearer "+e.admin)
	r, err := e.client.Do(q)
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	out, _ := io.ReadAll(r.Body)
	if r.StatusCode != want {
		e.t.Fatalf("%s %s: %d %s", method, path, r.StatusCode, out)
	}
	return out
}

func (e *engine) form(address string, values url.Values) (int, map[string]any) {
	e.t.Helper()
	r, err := e.client.PostForm(address, values)
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	out := map[string]any{}
	json.NewDecoder(r.Body).Decode(&out)
	return r.StatusCode, out
}

// record asks Identity's own generator for a registration, so that the test
// uses exactly what an operator would.
func (e *engine) record(args ...string) m {
	e.t.Helper()
	script := filepath.Join(env(e.t, "REVIEW_TEST_IDENTITY_SOURCE"), "integrations/oidc/service_access.py")
	out, err := exec.CommandContext(e.t.Context(), "python3", append([]string{"-I", "-B", script}, args...)...).Output()
	if err != nil {
		e.t.Fatalf("%v: %v", args, err)
	}
	var v m
	if err := json.Unmarshal(out, &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

const callback = "http://127.0.0.1:18772/callback"

var scopes = []string{"review.change.open", "review.change.read", "review.change.observe", "review.check.write", "review.decision.write", "review.rule.read", "review.rule.write"}

func newEngine(t *testing.T) *engine {
	t.Helper()
	pem, err := os.ReadFile(env(t, "REVIEW_TEST_IDENTITY_CA"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	e := &engine{t: t, base: env(t, "REVIEW_TEST_IDENTITY_URL"), realm: "review-" + strings.ToLower(rand.Text()), secret: rand.Text(),
		client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	status, token := e.form(e.base+"/realms/master/protocol/openid-connect/token", url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {"test-admin"}, "password": {env(t, "REVIEW_TEST_IDENTITY_PASSWORD")}})
	if status != 200 {
		t.Fatalf("engine administrator: %d", status)
	}
	e.admin = token["access_token"].(string)
	e.send("POST", "/admin/realms", m{"realm": e.realm, "enabled": true, "sslRequired": "all"}, 201)
	t.Cleanup(func() {
		q, _ := http.NewRequest("DELETE", e.base+"/admin/realms/"+e.realm, nil)
		q.Header.Set("Authorization", "Bearer "+e.admin)
		if r, err := e.client.Do(q); err == nil {
			r.Body.Close()
		}
	})
	path := "/admin/realms/" + e.realm
	// Required by the profile: no network address in service tokens.
	var list []struct {
		ID, Name        string
		ProtocolMappers []struct {
			ID     string
			Config map[string]string
		}
	}
	json.Unmarshal(e.send("GET", path+"/client-scopes", nil, 200), &list)
	removed := 0
	for _, s := range list {
		for _, p := range s.ProtocolMappers {
			if s.Name == "service_account" && (p.Config["claim.name"] == "clientHost" || p.Config["claim.name"] == "clientAddress") {
				e.send("DELETE", path+"/client-scopes/"+s.ID+"/protocol-mappers/models/"+p.ID, nil, 204)
				removed++
			}
		}
	}
	if removed != 2 {
		t.Fatalf("removed %d network mappers", removed)
	}
	register := func(client m, secret string) {
		client["enabled"] = true
		if secret != "" {
			client["secret"] = secret
		}
		e.send("POST", path+"/clients", client, 201)
	}
	register(e.record("api", "--service", "review"), e.secret)
	for _, s := range scopes {
		e.send("POST", path+"/client-scopes", e.record("scope", "--scope", s), 201)
	}
	asked := []string{}
	for _, s := range scopes {
		asked = append(asked, "--scope", s)
	}
	for _, id := range []string{"review-app", "assistant", "unlisted"} {
		register(e.record(append([]string{"person-client", "--client-id", id, "--kind", "native", "--redirect-uri", callback}, asked...)...), "")
	}
	for _, id := range []string{"review-ci", "review-sync"} {
		register(e.record(append([]string{"service-client", "--client-id", id}, asked...)...), e.secret+id)
	}
	return e
}

// person creates an account and returns its subject.
func (e *engine) person(name string) string {
	e.t.Helper()
	path := "/admin/realms/" + e.realm + "/users"
	e.send("POST", path, m{"username": name, "enabled": true, "email": name + "@example.test", "emailVerified": true, "firstName": "Synthetic", "lastName": name,
		"credentials": []m{{"type": "password", "value": e.secret + name, "temporary": false}}}, 201)
	var found []struct{ ID string }
	json.Unmarshal(e.send("GET", path+"?exact=true&username="+name, nil, 200), &found)
	return found[0].ID
}

func (e *engine) serviceSubject(client string) string {
	e.t.Helper()
	var clients []struct{ ID string }
	json.Unmarshal(e.send("GET", "/admin/realms/"+e.realm+"/clients?clientId="+client, nil, 200), &clients)
	var user struct{ ID string }
	json.Unmarshal(e.send("GET", "/admin/realms/"+e.realm+"/clients/"+clients[0].ID+"/service-account-user", nil, 200), &user)
	return user.ID
}

var action = regexp.MustCompile(`<form[^>]*action="([^"]+)"`)

// signIn completes the browser sign-in that a person's app would start.
func (e *engine) signIn(name, client, scope string) map[string]any {
	e.t.Helper()
	verifier := rand.Text() + rand.Text()
	sum := sha256.Sum256([]byte(verifier))
	browser := *e.client
	browser.Jar, _ = cookiejar.New(nil)
	address := e.issuer() + "/protocol/openid-connect/auth?" + url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {callback},
		"scope": {strings.TrimSpace("openid " + scope)}, "state": {rand.Text()}, "nonce": {rand.Text()}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}}.Encode()
	r, err := browser.Get(address)
	if err != nil {
		e.t.Fatal(err)
	}
	for step := 0; r.StatusCode == 200 && step < 3; step++ { // sign in, then consent if asked
		page, _ := io.ReadAll(r.Body)
		r.Body.Close()
		found := action.FindSubmatch(page)
		if found == nil {
			e.t.Fatalf("no form while signing in %s", name)
		}
		if r, err = browser.PostForm(html.UnescapeString(string(found[1])), url.Values{"username": {name}, "password": {e.secret + name}, "accept": {"Yes"}}); err != nil {
			e.t.Fatal(err)
		}
	}
	r.Body.Close()
	back, err := url.Parse(r.Header.Get("Location"))
	if err != nil || back.Query().Get("code") == "" {
		e.t.Fatalf("%s could not sign in: %d %s", name, r.StatusCode, back)
	}
	status, tokens := e.form(e.issuer()+"/protocol/openid-connect/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {client},
		"redirect_uri": {callback}, "code": {back.Query().Get("code")}, "code_verifier": {verifier}})
	if status != 200 {
		e.t.Fatalf("%s: %d %v", name, status, tokens)
	}
	return tokens
}

func (e *engine) personToken(name, client, scope string) string {
	e.t.Helper()
	return e.signIn(name, client, scope)["access_token"].(string)
}

func (e *engine) serviceToken(client, scope string) string {
	e.t.Helper()
	status, tokens := e.form(e.issuer()+"/protocol/openid-connect/token", url.Values{"grant_type": {"client_credentials"}, "client_id": {client},
		"client_secret": {e.secret + client}, "scope": {scope}})
	if status != 200 {
		e.t.Fatalf("%s: %d %v", client, status, tokens)
	}
	return tokens["access_token"].(string)
}

// --- the program ---

// output is a log that can be read while the program writes it.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) { o.mu.Lock(); defer o.mu.Unlock(); return o.b.Write(p) }
func (o *output) String() string              { o.mu.Lock(); defer o.mu.Unlock(); return o.b.String() }

type running struct {
	t      *testing.T
	base   string
	client *http.Client
	log    *output
	stop   context.CancelFunc
	exit   chan int
}

func certificate(t *testing.T) (cert, key string) {
	t.Helper()
	dir := t.TempDir()
	cert, key = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if out, err := exec.CommandContext(t.Context(), "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=127.0.0.1",
		"-addext", "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func start(t *testing.T, c m) *running {
	t.Helper()
	cert, key := certificate(t)
	c["listen"], c["behind_local_proxy"], c["certificate_file"], c["key_file"] = "127.0.0.1:0", false, cert, key
	path := file(t, c)
	if code, out := call(t, "check", "-config", path); code != 0 || !strings.Contains(out, "ready") {
		t.Fatalf("check: %d %s", code, out)
	}
	pem, _ := os.ReadFile(cert)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	ctx, stop := context.WithCancel(context.Background())
	r := &running{t: t, log: &output{}, stop: stop, exit: make(chan int, 1),
		client: &http.Client{Timeout: 40 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}}
	go func() { r.exit <- run(ctx, []string{"serve", "-config", path}, io.Discard, r.log) }()
	t.Cleanup(stop)
	ready := regexp.MustCompile(`"msg":"ready","listen":"([^"]+)"`)
	for limit := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if found := ready.FindStringSubmatch(r.log.String()); found != nil {
			r.base = "https://" + found[1]
			return r
		}
		if time.Now().After(limit) {
			t.Fatalf("did not start: %s", r.log)
		}
	}
}

func (r *running) do(method, path, token string, body m) (int, m) {
	r.t.Helper()
	b, _ := json.Marshal(body)
	q, err := http.NewRequest(method, r.base+path, bytes.NewReader(b))
	if err != nil {
		r.t.Fatal(err)
	}
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("Authorization", "Bearer "+token)
	answer, err := r.client.Do(q)
	if err != nil {
		r.t.Fatal(err)
	}
	defer answer.Body.Close()
	out := m{}
	json.NewDecoder(answer.Body).Decode(&out)
	return answer.StatusCode, out
}

func (r *running) want(status int, code, method, path, token string, body m) m {
	r.t.Helper()
	got, out := r.do(method, path, token, body)
	if got != status || code != "" && out["code"] != code {
		r.t.Fatalf("%s %s: %d %v, want %d %s", method, path, got, out, status, code)
	}
	return out
}

func id(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func TestReviewWithRealIdentityEngine(t *testing.T) {
	e, d := newEngine(t), newDatabase(t)
	c := good()
	c["database_url_file"] = d.serviceURL
	c["identity"] = m{"issuer": e.issuer(), "secret_file": write(t, e.secret+"\n", 0o600), "ca_file": env(t, "REVIEW_TEST_IDENTITY_CA"),
		"person_clients": []string{"review-app", "assistant"}, "service_clients": []string{"review-ci", "review-sync"}}
	c["administrators"] = []string{}
	enroll := func(subject, name string) string {
		t.Helper()
		code, out := call(t, "enroll", "-config", file(t, c), "-subject", subject, "-name", name)
		if code != 0 || !actorID.MatchString(strings.TrimSpace(out)) {
			t.Fatalf("enroll: %d %s", code, out)
		}
		return strings.TrimSpace(out)
	}
	ids := map[string]string{}
	for _, name := range []string{"admin", "author", "human"} {
		ids[name] = enroll(e.person(name), "Synthetic "+name)
	}
	for _, name := range []string{"ci", "sync"} {
		ids[name] = enroll(e.serviceSubject("review-"+name), "Synthetic "+name)
	}
	e.person("stranger")
	c["administrators"] = []string{ids["admin"]}

	// It refuses to start in an unsafe state.
	for name, change := range map[string]struct {
		edit func(m)
		want string
	}{
		"powerful database login": {func(c m) { c["database_url_file"] = d.ownerURL }, "more access"},
		"unknown administrator":   {func(c m) { c["administrators"] = []string{someActor} }, "not enrolled"},
		"shared secret file": {func(c m) {
			i := m{}
			for k, v := range c["identity"].(m) {
				i[k] = v
			}
			i["secret_file"] = write(t, e.secret, 0o644)
			c["identity"] = i
		}, "only its owner"},
	} {
		bad := m{}
		for k, v := range c {
			bad[k] = v
		}
		change.edit(bad)
		if code, out := call(t, "check", "-config", file(t, bad)); code != 1 || !strings.Contains(out, change.want) || strings.Contains(out, e.secret) {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}

	r := start(t, c)
	r.want(200, "", "GET", "/livez", "", nil)
	r.want(200, "", "GET", "/readyz", "", nil)
	const target = "refs/heads/main"
	head, merge := strings.Repeat("a", 40), strings.Repeat("c", 40)
	view := "/v1/change?repository=repo-1&change=change-1"
	rule := m{"repository": "repo-1", "target": target, "expected_version": 0, "minimum_humans": 1, "max_evidence_age_seconds": 3600,
		"reviewers": m{ids["human"]: "human"}, "required_checks": m{"tests": ids["ci"]}, "authors": []string{ids["author"]}, "observers": []string{ids["sync"]}, "readers": []string{}}
	r.want(403, "forbidden", "PUT", "/v1/rule", e.personToken("author", "review-app", "review.rule.write"), rule)
	r.want(403, "forbidden", "PUT", "/v1/rule", e.personToken("admin", "assistant", "review.rule.write"), rule)
	r.want(200, "", "PUT", "/v1/rule", e.personToken("admin", "review-app", "review.rule.write"), rule)
	ref := func(more m) m {
		more["repository"], more["change"] = "repo-1", "change-1"
		return more
	}
	r.want(201, "", "POST", "/v1/changes", e.personToken("author", "review-app", "review.change.open"),
		ref(m{"event_id": id(1), "target": target, "head": head, "base": strings.Repeat("b", 40), "draft": false}))
	r.want(201, "", "POST", "/v1/observations/candidate", e.serviceToken("review-sync", "review.change.observe"),
		ref(m{"event_id": id(2), "check_epoch": 1, "head": head, "candidate": merge}))
	r.want(201, "", "POST", "/v1/checks", e.serviceToken("review-ci", "review.check.write"),
		ref(m{"event_id": id(3), "check_epoch": 2, "head": head, "candidate": merge, "name": "tests", "passed": true}))
	decision := ref(m{"event_id": id(4), "review_epoch": 1, "head": head, "state": "approved"})
	session := e.signIn("human", "review-app", "review.decision.write")
	for name, c := range map[string]struct {
		token, code string
		status      int
	}{
		"no login":            {"", "login_refused", 401},
		"ID token":            {session["id_token"].(string), "login_refused", 401},
		"refresh token":       {session["refresh_token"].(string), "login_refused", 401},
		"no Review scope":     {e.personToken("human", "review-app", ""), "login_refused", 401},
		"another scope":       {e.personToken("human", "review-app", "review.change.read"), "insufficient_scope", 403},
		"unlisted client":     {e.personToken("human", "unlisted", "review.decision.write"), "login_refused", 401},
		"through an agent":    {e.personToken("human", "assistant", "review.decision.write"), "forbidden", 403},
		"never enrolled":      {e.personToken("stranger", "review-app", "review.decision.write"), "forbidden", 403},
		"service as reviewer": {e.serviceToken("review-ci", "review.decision.write"), "forbidden", 403},
	} {
		if status, out := r.do("POST", "/v1/decisions", c.token, decision); status != c.status || out["code"] != c.code {
			t.Errorf("%s: %d %v, want %d %s", name, status, out, c.status, c.code)
		}
	}
	if v := r.want(200, "", "GET", view, e.personToken("author", "review-app", "review.change.read"), nil); v["ready"] != false {
		t.Fatalf("ready without the human: %v", v)
	}
	// The change waits for the human, and for nobody else.
	turn := func(name, list string, want ...any) {
		t.Helper()
		out := r.want(200, "", "GET", "/v1/changes?list="+list, e.personToken(name, "review-app", "review.change.read"), nil)
		changes := out["changes"].([]any)
		if len(changes) != len(want) || out["next"] != "" {
			t.Fatalf("%s, %s: %v", name, list, out)
		}
		for i, w := range want {
			c := changes[i].(m)
			if c["change"] != "change-1" || c["ready"] != w || c["author_name"] != "Synthetic author" {
				t.Fatalf("%s, %s: %v", name, list, c)
			}
		}
	}
	turn("human", "waiting", false)
	turn("human", "others")
	turn("author", "waiting")
	turn("author", "others", false)
	turn("admin", "others") // manages rules, but has no part in this change
	r.want(403, "forbidden", "GET", "/v1/changes?list=waiting", e.personToken("stranger", "review-app", "review.change.read"), nil)
	approval := session["access_token"].(string)
	r.want(201, "", "POST", "/v1/decisions", approval, decision)
	r.want(200, "", "POST", "/v1/decisions", approval, decision)
	if v := r.want(200, "", "GET", view, e.personToken("author", "review-app", "review.change.read"), nil); v["ready"] != true ||
		v["reviews"].([]any)[0].(m)["name"] != "Synthetic human" {
		t.Fatalf("%v", v)
	}
	turn("human", "waiting")
	turn("human", "others", true)
	if code, out := call(t, "reindex", "-config", file(t, c)); code != 0 || !strings.Contains(out, "1 histories checked, 0 index entries corrected.") {
		t.Fatalf("reindex: %d %s", code, out)
	}
	// Signing out ends the login at once, although the token has not expired.
	e.form(e.issuer()+"/protocol/openid-connect/logout", url.Values{"client_id": {"review-app"}, "refresh_token": {session["refresh_token"].(string)}})
	r.want(401, "login_refused", "POST", "/v1/decisions", approval, decision)

	logged := r.log.String()
	for _, private := range []string{approval, e.secret, "Synthetic", ids["human"], head, "repo-1"} {
		if strings.Contains(logged, private) {
			t.Errorf("the log contains private data: %.12s", private)
		}
	}
	people(t, d, ids["human"])
	r.stop()
	if code := <-r.exit; code != 0 || !strings.Contains(r.log.String(), `"msg":"stopped"`) {
		t.Fatalf("stopped with %d: %s", code, r.log)
	}
}

// people checks the operator's privacy commands on someone who made a decision.
func people(t *testing.T, d database, actor string) {
	t.Helper()
	code, out := call(t, "export", "-database-url-file", d.privacyURL, "-actor", actor)
	var got struct {
		DisplayName string `json:"display_name"`
		Events      []exportedEvent
	}
	if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || got.DisplayName != "Synthetic human" || len(got.Events) != 1 || got.Events[0].State != "approved" {
		t.Fatalf("export: %d %s", code, out)
	}
	erase := func(urlFile string) (int, string) {
		return call(t, "erase", "-database-url-file", urlFile, "-actor", actor, "-confirm", actor)
	}
	if code, _ := erase(d.serviceURL); code != 1 {
		t.Fatal("the service's login can erase people")
	}
	if code, out := erase(d.privacyURL); code != 0 || !strings.Contains(out, "PENDING in backups") {
		t.Fatalf("erase: %d %s", code, out)
	}
	code, list := call(t, "erased", "-database-url-file", d.privacyURL)
	if code != 0 || list != actor+"\n" {
		t.Fatalf("erased: %d %s", code, list)
	}
	if code, out := call(t, "erase", "-database-url-file", d.privacyURL, "-again", write(t, list+someActor+"\n", 0o600)); code != 0 || out != "1 actors are erased; 1 are not in this database.\n" {
		t.Fatalf("again: %d %s", code, out)
	}
	if code, out := call(t, "export", "-database-url-file", d.privacyURL, "-actor", actor); code != 0 || strings.Contains(out, "Synthetic") || !strings.Contains(out, `"erased": true`) {
		t.Fatalf("export after erasure: %d %s", code, out)
	}
	if code, _ := call(t, "export", "-database-url-file", d.privacyURL, "-actor", someActor); code != 1 {
		t.Fatal("exported an unknown actor")
	}
}

// A request accepted before the server is told to stop is still answered.
func TestStoppingFinishesAcceptedRequests(t *testing.T) {
	e, d := newEngine(t), newDatabase(t)
	c := good()
	c["database_url_file"] = d.serviceURL
	c["identity"] = m{"issuer": e.issuer(), "secret_file": write(t, e.secret, 0o600), "ca_file": env(t, "REVIEW_TEST_IDENTITY_CA"),
		"person_clients": []string{"review-app"}, "service_clients": []string{}}
	c["administrators"] = []string{}
	_, out := call(t, "enroll", "-config", file(t, c), "-subject", e.person("admin"), "-name", "Synthetic admin")
	admin := strings.TrimSpace(out)
	c["administrators"] = []string{admin}
	r := start(t, c)
	token := e.personToken("admin", "review-app", "review.rule.write")
	blocker, err := d.owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(t.Context(), `LOCK TABLE goreecloud_review.rules IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	status := make(chan int, 1)
	go func() {
		s, _ := r.do("PUT", "/v1/rule", token, m{"repository": "repo-1", "target": "refs/heads/main", "expected_version": 0, "minimum_humans": 1,
			"max_evidence_age_seconds": 60, "reviewers": m{admin: "human"}, "required_checks": m{"tests": admin}, "authors": []string{}, "observers": []string{}, "readers": []string{}})
		status <- s
	}()
	for waiting := 0; waiting == 0; time.Sleep(20 * time.Millisecond) {
		if err := d.owner.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	r.stop()
	for !strings.Contains(r.log.String(), `"msg":"stopping"`) {
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case code := <-r.exit:
		t.Fatalf("stopped with %d while a request was running", code)
	case <-time.After(300 * time.Millisecond):
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-status; got != 200 {
		t.Fatalf("the accepted request got %d", got)
	}
	if code := <-r.exit; code != 0 {
		t.Fatalf("exit %d: %s", code, r.log)
	}
}
