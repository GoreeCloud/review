package connect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // whatever the umask
		t.Fatal(err)
	}
	return path
}

func TestPrivateFile(t *testing.T) {
	if got, err := PrivateFile(write(t, " value\n", 0o400)); err != nil || got != "value" {
		t.Fatalf("%q %v", got, err)
	}
	for name, path := range map[string]string{"group": write(t, "x", 0o640), "others": write(t, "x", 0o604), "empty": write(t, " \n", 0o600),
		"large": write(t, strings.Repeat("x", 65<<10), 0o600), "directory": t.TempDir(), "missing": filepath.Join(t.TempDir(), "none")} {
		if got, err := PrivateFile(path); err == nil || got != "" {
			t.Errorf("%s accepted", name)
		}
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
		if db, err := Open(write(t, u, 0o600), "test", false); err == nil || !strings.Contains(err.Error(), "verify-full") {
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
		db, err := Open(write(t, u, 0o600), "test", false)
		if err != nil {
			t.Errorf("%s: %v", u, err)
			continue
		}
		db.Close()
	}
	if _, err := Open(write(t, "postgres://u@localhost/x", 0o640), "test", false); err == nil || !strings.Contains(err.Error(), "only its owner") {
		t.Errorf("shared file: %v", err)
	}
	if _, err := Open(t.TempDir(), "test", false); err == nil {
		t.Error("directory accepted")
	}
	if _, err := Open(write(t, "postgres://u:hunter2@localhost:notaport/x", 0o600), "test", false); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("invalid URL: %v", err)
	}
}
