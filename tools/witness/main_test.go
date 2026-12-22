package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
	"github.com/GoreeCloud/review/server/witness"
)

const (
	authorID = "actor-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	humanID  = "actor-bbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func call(t *testing.T, at time.Time, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(t.Context(), args, &out, &out, func() time.Time { return at })
	return code, out.String()
}

func expect(t *testing.T, want int, text string, args ...string) {
	t.Helper()
	if code, out := call(t, now, args...); code != want || !strings.Contains(out, text) {
		t.Fatalf("%v: exit %d, want %d with %q:\n%s", args, code, want, text, out)
	}
}

func write(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "url")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // whatever the umask
		t.Fatal(err)
	}
	return path
}

func TestUsage(t *testing.T) {
	expect(t, exitProtected, "Usage:", "help")
	for _, args := range [][]string{nil, {"unknown"}, {"init"}, {"run", "-log", "x"}, {"verify", "-database-url-file", "x"},
		{"init", "-log", "x", "extra"}, {"init", "-log", "x", "-max-age", "1h"}, {"status", "-log", "x", "-max-age", "0s"},
		{"run", "-log", "x", "-database-url-file", "x", "-timeout", "-1s"}} {
		expect(t, exitUsage, "Usage:", args...)
	}
}

func TestMissingLogIsNotCreated(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	url := write(t, "postgres://u@127.0.0.1:1/x", 0o600)
	for _, args := range [][]string{{"run", "-log", log, "-database-url-file", url}, {"verify", "-log", log, "-database-url-file", url}, {"status", "-log", log}} {
		expect(t, exitUnknown, "witness log unusable", args...)
	}
	if entries, _ := os.ReadDir(filepath.Dir(log)); len(entries) != 0 {
		t.Fatalf("left files: %v", entries)
	}
}

func TestConnectionPolicy(t *testing.T) {
	for _, u := range []string{
		"postgres://u:secret@db.example/x",
		"postgres://u:secret@db.example/x?sslmode=disable",
		"postgres://u:secret@db.example/x?sslmode=prefer",
		"postgres://u:secret@db.example/x?sslmode=require",
		"postgres://u:secret@127.0.0.1,db.example/x?sslmode=disable",
		"postgres://u:secret@192.0.2.1/x?sslmode=allow",
	} {
		if db, err := connect(write(t, u, 0o600)); err == nil || !strings.Contains(err.Error(), "verify-full") {
			t.Errorf("%s: %v %v", u, db, err)
		}
	}
	for _, u := range []string{
		"postgres://u@db.example/x?sslmode=verify-full\n",
		"postgres://u@127.0.0.1/x?sslmode=disable",
		"postgres://u@[::1]/x",
		"postgres://u@localhost/x",
		"postgres:///x?host=/run/postgresql",
	} {
		db, err := connect(write(t, u, 0o600))
		if err != nil {
			t.Errorf("%s: %v", u, err)
			continue
		}
		db.Close()
	}
	if _, err := connect(write(t, "postgres://u@localhost/x", 0o640)); err == nil || !strings.Contains(err.Error(), "only its owner") {
		t.Errorf("shared file: %v", err)
	}
	if _, err := connect(t.TempDir()); err == nil {
		t.Error("directory accepted")
	}
	if _, err := connect(write(t, "postgres://u:hunter2@localhost:notaport/x", 0o600)); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("invalid URL: %v", err)
	}
}

func TestOutageIsNeverReportedAsProtected(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	expect(t, exitProtected, "Nothing is protected", "init", "-log", log)
	expect(t, exitUnknown, "no run has finished", "status", "-log", log)
	// Port 1 refuses connections.
	url := write(t, "postgres://u:hunter2@127.0.0.1:1/x?sslmode=disable&connect_timeout=2", 0o600)
	code, out := call(t, now, "run", "-log", log, "-database-url-file", url)
	if code != exitUnknown || !strings.Contains(out, "Not confirmed") || strings.Contains(out, "hunter2") {
		t.Fatalf("%d %s", code, out)
	}
	expect(t, exitUnknown, "Not confirmed", "status", "-log", log)
	saved, err := os.ReadFile(statusPath(log))
	if err != nil || strings.Contains(string(saved), "hunter2") || !strings.Contains(string(saved), `"protected": false`) {
		t.Fatalf("%s %v", saved, err)
	}
	if info, _ := os.Stat(statusPath(log)); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	if err := os.WriteFile(statusPath(log), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, exitUnknown, "cannot be read", "status", "-log", log)
}

// --- against a real server ---

func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is required; see server/store/postgres/integration", name)
	}
	return v
}

type database struct {
	name    string
	owner   *sql.DB
	store   *postgres.Store
	urlFile string // logs in with only the witness role's privileges
}

func open(t *testing.T, name, role string) (*sql.DB, string) {
	t.Helper()
	u, err := url.Parse(env(t, "REVIEW_TEST_DATABASE_URL"))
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
	return db, u.String()
}

func empty(t *testing.T) database {
	t.Helper()
	name := "review_test_" + strings.ToLower(rand.Text())
	admin, _ := open(t, "postgres", "")
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	owner, _ := open(t, name, "")
	_, witnessURL := open(t, name, "goreecloud_review_witness")
	return database{name: name, owner: owner, urlFile: write(t, witnessURL, 0o600)}
}

func migrated(t *testing.T) database {
	t.Helper()
	d := empty(t)
	if err := postgres.Migrate(t.Context(), d.owner); err != nil {
		t.Fatal(err)
	}
	role, err := os.ReadFile("../../server/store/postgres/witness-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.owner.ExecContext(t.Context(), string(role)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.owner.ExecContext(t.Context(), `INSERT INTO goreecloud_review.actors (actor_id, issuer, subject, display_name) VALUES
		($1, 'https://issuer.example', 'a', 'Author'), ($2, 'https://issuer.example', 'b', 'Reviewer')`, authorID, humanID); err != nil {
		t.Fatal(err)
	}
	if d.store, err = postgres.New(t.Context(), d.owner); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d database) create(t *testing.T, change string) {
	t.Helper()
	if _, err := d.store.Append(t.Context(), reviews.Event{ID: "create", Kind: reviews.Created, At: now, Author: authorID, Open: true,
		Revision: policies.Revision{Repository: "repo", Change: change, Target: "refs/heads/main",
			Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), PolicyVersion: 1}}); err != nil {
		t.Fatal(err)
	}
}

func (d database) review(t *testing.T, change, id string) {
	t.Helper()
	h, _, err := d.store.Load(t.Context(), "repo", change)
	if err != nil {
		t.Fatal(err)
	}
	version, epoch, _, s := h.Context()
	if _, err := d.store.Append(t.Context(), reviews.Event{ID: id, Kind: reviews.ReviewRecorded, At: now, ExpectedVersion: version,
		EvidenceEpoch: epoch, Revision: s.Revision, Actor: humanID, ReviewState: policies.Approved}); err != nil {
		t.Fatal(err)
	}
}

func (d database) tamper(t *testing.T, statements ...string) {
	t.Helper()
	tx, err := d.owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range append([]string{"SET LOCAL session_replication_role = replica"}, statements...) {
		if _, err := tx.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestWitnessCatchesTruncation(t *testing.T) {
	d := migrated(t)
	for _, c := range []string{"a", "b", "c"} {
		d.create(t, c)
	}
	d.review(t, "a", "one")
	log := filepath.Join(t.TempDir(), "log")
	expect(t, exitProtected, "", "init", "-log", log)
	arguments := []string{"-log", log, "-database-url-file", d.urlFile}
	runs, verifies := append([]string{"run"}, arguments...), append([]string{"verify"}, arguments...)
	expect(t, exitProtected, "3 histories checked, 0 checkpoints recorded", verifies...)
	expect(t, exitUnknown, "no run has finished", "status", "-log", log)
	expect(t, exitProtected, "3 histories checked, 3 checkpoints recorded, 0 failures", runs...)
	d.review(t, "a", "two")
	expect(t, exitProtected, "3 histories checked, 1 checkpoints recorded, 0 failures", runs...)
	expect(t, exitProtected, "0 failures", "status", "-log", log)
	if code, out := call(t, now.Add(3*time.Hour), "status", "-log", log); code != exitUnknown || !strings.Contains(out, "outside the allowed age") {
		t.Fatalf("stale status: %d %s", code, out)
	}
	if code, _ := call(t, now.Add(-time.Hour), "status", "-log", log); code != exitUnknown {
		t.Fatal("status from the future accepted")
	}

	// A valid-looking shorter history, a removed change, and new activity.
	d.tamper(t, `DELETE FROM goreecloud_review.events WHERE change = 'a' AND sequence = 3`,
		`UPDATE goreecloud_review.changes SET version = 2, head_digest = (SELECT digest FROM goreecloud_review.events WHERE change = 'a' AND sequence = 2) WHERE change = 'a'`,
		`DELETE FROM goreecloud_review.events WHERE change = 'c'`,
		`DELETE FROM goreecloud_review.changes WHERE change = 'c'`)
	d.review(t, "a", "different")
	d.review(t, "a", "longer")
	d.review(t, "b", "one")
	expect(t, exitIntegrity, "INTEGRITY FAILURE repo a", verifies...)
	expect(t, exitIntegrity, "INTEGRITY FAILURE repo c: witnessed history is missing", runs...)
	expect(t, exitIntegrity, "2 histories checked, 0 checkpoints recorded, 2 failures", runs...)
	expect(t, exitIntegrity, "INTEGRITY FAILURE repo a", "status", "-log", log)
}

func TestFailedRunReplacesEarlierSuccess(t *testing.T) {
	d := migrated(t)
	d.create(t, "a")
	log := filepath.Join(t.TempDir(), "log")
	expect(t, exitProtected, "", "init", "-log", log)
	expect(t, exitProtected, "0 failures", "run", "-log", log, "-database-url-file", d.urlFile)
	// A second run cannot start, and must not disturb the holder's status.
	holder, err := witness.OpenLog(log)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, exitUnknown, "another process", "run", "-log", log, "-database-url-file", d.urlFile)
	expect(t, exitProtected, "0 failures", "status", "-log", log)
	holder.Close()
	// A 1 KiB file limit on a separate process stands in for a full disk. The log
	// already holds three checkpoints, and the long name makes a fourth overflow.
	for _, id := range []string{"one", "two"} {
		d.review(t, "a", id)
		expect(t, exitProtected, "1 checkpoints recorded", "run", "-log", log, "-database-url-file", d.urlFile)
	}
	if info, err := os.Stat(log); err != nil || info.Size() >= 1024 || info.Size() < 700 {
		t.Fatalf("the log does not suit this test: %v %v", info, err)
	}
	d.create(t, strings.Repeat("p", 200))
	program := filepath.Join(t.TempDir(), "gc-review-witness")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	limited := exec.CommandContext(t.Context(), "bash", "-c", `ulimit -f 1; trap "" XFSZ; exec "$@"`, "bash",
		program, "run", "-log", log, "-database-url-file", d.urlFile)
	out, err := limited.CombinedOutput()
	if limited.ProcessState.ExitCode() != exitUnknown || !strings.Contains(string(out), "file too large") {
		t.Fatalf("full disk: %v %s", err, out)
	}
	expect(t, exitUnknown, "file too large", "status", "-log", log)
	expect(t, exitProtected, "2 histories checked, 1 checkpoints recorded, 0 failures", "run", "-log", log, "-database-url-file", d.urlFile)
	expect(t, exitProtected, "0 failures", "status", "-log", log)
}

func TestWitnessRefusesStaleRestore(t *testing.T) {
	client := strings.Fields(env(t, "REVIEW_TEST_PG_CLIENT"))
	execute := func(input []byte, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), client[0], append(client[1:len(client):len(client)], args...)...)
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	d := migrated(t)
	d.create(t, "a")
	old := execute(nil, "pg_dump", "-U", "postgres", "-d", d.name)
	d.review(t, "a", "one")
	log := filepath.Join(t.TempDir(), "log")
	expect(t, exitProtected, "", "init", "-log", log)
	expect(t, exitProtected, "1 checkpoints recorded", "run", "-log", log, "-database-url-file", d.urlFile)
	current := execute(nil, "pg_dump", "-U", "postgres", "-d", d.name)
	for _, c := range []struct {
		dump []byte
		code int
	}{{current, exitProtected}, {old, exitIntegrity}} {
		restored := empty(t)
		execute(c.dump, "psql", "-U", "postgres", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-d", restored.name)
		expect(t, c.code, "1 histories checked", "verify", "-log", log, "-database-url-file", restored.urlFile)
	}
	blank := migrated(t)
	expect(t, exitIntegrity, "witnessed history is missing", "verify", "-log", log, "-database-url-file", blank.urlFile)
	expect(t, exitUnknown, "Not confirmed", "verify", "-log", log, "-database-url-file", empty(t).urlFile)
}

func TestWitnessRoleIsReadOnly(t *testing.T) {
	d := migrated(t)
	d.create(t, "a")
	db, _ := open(t, d.name, "goreecloud_review_witness")
	for _, q := range []string{
		`INSERT INTO goreecloud_review.changes VALUES ('repo', 'x', 1, decode(repeat('00', 32), 'hex'))`,
		`UPDATE goreecloud_review.changes SET version = 2`,
		`DELETE FROM goreecloud_review.events`,
		`INSERT INTO goreecloud_review.schema_migrations VALUES (2, 'x', 'x')`,
		`CREATE TABLE goreecloud_review.x ()`,
		`SELECT display_name FROM goreecloud_review.actors`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: %v", q, err)
		}
	}
	// Even an over-privileged login is held to read-only transactions.
	u, _ := url.Parse(env(t, "REVIEW_TEST_DATABASE_URL"))
	u.Path = "/" + d.name
	strong, err := connect(write(t, u.String(), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	defer strong.Close()
	if _, err := strong.ExecContext(t.Context(), `CREATE TABLE x ()`); err == nil || !strings.Contains(err.Error(), "25006") {
		t.Fatal(err)
	}
}
