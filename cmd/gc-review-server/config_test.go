package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const someActor = "actor-aaaaaaaaaaaaaaaaaaaaaaaaaa"

type m = map[string]any

func good() m {
	return m{"listen": "127.0.0.1:8080", "behind_local_proxy": true, "database_url_file": "/run/secrets/db", "human_clients": []string{"review-app"},
		"administrators": []string{someActor}, "identity": m{"issuer": "https://identity.example/realms/personal", "secret_file": "/run/secrets/identity",
			"person_clients": []string{"review-app", "assistant"}, "service_clients": []string{"review-ci"}}}
}

func write(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // whatever the umask
		t.Fatal(err)
	}
	return path
}

func file(t *testing.T, c m) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return write(t, string(b), 0o644)
}

func TestConfiguration(t *testing.T) {
	c, err := loadConfig(file(t, good()))
	if err != nil || c.Listen != "127.0.0.1:8080" || c.Identity.ServiceClients[0] != "review-ci" {
		t.Fatalf("%+v %v", c, err)
	}
	for name, change := range map[string]struct {
		edit func(m)
		want string
	}{
		"unknown setting":        {func(c m) { c["lisen"] = "x" }, "unknown field"},
		"name instead of IP":     {func(c m) { c["listen"] = "localhost:80" }, "IP address"},
		"every address by proxy": {func(c m) { c["listen"] = "0.0.0.0:8080" }, "loopback"},
		"no encryption":          {func(c m) { c["behind_local_proxy"] = false }, "certificate_file and key_file"},
		"half a certificate":     {func(c m) { c["behind_local_proxy"] = false; c["key_file"] = "/k" }, "certificate_file and key_file"},
		"certificate and proxy":  {func(c m) { c["certificate_file"] = "/c" }, "cannot be combined"},
		"relative path":          {func(c m) { c["database_url_file"] = "db" }, "absolute"},
		"no database":            {func(c m) { delete(c, "database_url_file") }, "required"},
		"no issuer":              {func(c m) { delete(c["identity"].(m), "issuer") }, "required"},
		"both kinds of client":   {func(c m) { c["identity"].(m)["service_clients"] = []string{"assistant"} }, "listed twice"},
		"bad client":             {func(c m) { c["identity"].(m)["service_clients"] = []string{"C I"} }, "not a valid client"},
		"no human client":        {func(c m) { c["human_clients"] = []string{} }, "human_clients"},
		"service as human":       {func(c m) { c["human_clients"] = []string{"review-ci"} }, "not one of the person_clients"},
		"named administrator":    {func(c m) { c["administrators"] = []string{"jordan"} }, "not an actor ID"},
		"repeated administrator": {func(c m) { c["administrators"] = []string{someActor, someActor} }, "listed twice"},
	} {
		c := good()
		change.edit(c)
		if _, err := loadConfig(file(t, c)); err == nil || !strings.Contains(err.Error(), change.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, _ := json.Marshal(good())
	for name, path := range map[string]string{"others can change it": write(t, string(b), 0o666), "two values": write(t, string(b)+"{}", 0o600),
		"directory": t.TempDir(), "missing": "/nonexistent", "oversized": write(t, string(b)+strings.Repeat(" ", 64<<10), 0o600)} {
		if _, err := loadConfig(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func call(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(t.Context(), args, &out, &out)
	return code, out.String()
}

// Fails when a library is added or updated without its license notice.
func TestLicenseNoticesAreComplete(t *testing.T) {
	c := exec.CommandContext(t.Context(), "go", "run", "./tools/notices", "-check", "cmd/gc-review-server")
	c.Dir = "../.."
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	code, out := call(t, "licenses")
	for _, name := range []string{"Go 1.", "GoreeCloud Review", "github.com/GoreeCloud/identity/integrations/oidc/accesstoken ", "github.com/go-jose/go-jose/v4 ", "github.com/jackc/pgx/v5 "} {
		if code != 0 || !strings.Contains(out, "- "+name) {
			t.Errorf("licenses: %d, without %s", code, name)
		}
	}
}

func TestUsage(t *testing.T) {
	if code, out := call(t, "help"); code != 0 || !strings.Contains(out, "Usage:") {
		t.Fatal(code, out)
	}
	for _, args := range [][]string{nil, {"unknown"}, {"serve"}, {"serve", "-config", "x", "extra"}, {"enroll", "-config", "x"}, {"erase", "-database-url-file", "x"},
		{"erase", "-database-url-file", "x", "-actor", someActor}, {"erase", "-database-url-file", "x", "-again", "y", "-actor", someActor, "-confirm", someActor},
		{"export", "-database-url-file", "x"}, {"migrate"}, {"reindex"}, {"licenses", "extra"}, {"reindex", "-database-url-file", "x"}} {
		if code, out := call(t, args...); code != 2 || !strings.Contains(out, "Usage:") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
	if code, out := call(t, "erase", "-database-url-file", "/nonexistent", "-actor", someActor, "-confirm", "actor-other"); code != 2 || !strings.Contains(out, "Nothing was erased") {
		t.Errorf("mismatched confirmation: %d %s", code, out)
	}
	// A bad list is refused as a whole, before anything is opened or erased.
	for list, want := range map[string]string{"": "the list is empty", someActor + "\nJordan\n": "nothing was erased: line 2 is not an actor ID"} {
		if code, out := call(t, "erase", "-database-url-file", "/nonexistent", "-again", write(t, list, 0o600)); code != 1 || !strings.Contains(out, want) {
			t.Errorf("list %q: %d %s", list, code, out)
		}
	}
	if code, out := call(t, "serve", "-config", file(t, func() m { c := good(); c["administrators"] = []string{}; return c }())); code != 1 || !strings.Contains(out, "enroll command") {
		t.Errorf("no administrator: %d %s", code, out)
	}
}
