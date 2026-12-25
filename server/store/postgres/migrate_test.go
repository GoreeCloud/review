package postgres

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/GoreeCloud/review/server/reviews"
)

func TestEmbeddedMigrations(t *testing.T) {
	list, err := loadMigrations(migrationFiles)
	if err != nil || len(list) == 0 {
		t.Fatalf("%d %v", len(list), err)
	}
	for _, m := range list {
		if len(m.checksum) != 64 || strings.TrimSpace(m.sql) == "" {
			t.Fatalf("incomplete migration %+v", m)
		}
	}
}

// Applied migrations are immutable: databases record these checksums.
func TestAppliedMigrationsNeverChange(t *testing.T) {
	want := []string{firstMigrationChecksum, secondMigrationChecksum, thirdMigrationChecksum, fourthMigrationChecksum}
	list, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	for i, checksum := range want {
		if list[i].checksum != checksum {
			t.Fatalf("%s changed to %s; add a new migration instead", list[i].name, list[i].checksum)
		}
	}
}

func TestSchemaUsesTheSameDigestPrefix(t *testing.T) {
	list, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	prefix := `'\x` + hex.EncodeToString([]byte("goreecloud-review/event/v1\x00")) + `'`
	if !strings.Contains(list[0].sql, prefix) {
		t.Fatal("schema digest prefix differs from the Go encoding")
	}
}

func TestMigrationNamesAreChecked(t *testing.T) {
	for _, name := range []string{"0002_gap.sql", "1_short.sql", "x.sql"} {
		if _, err := loadMigrations(fstest.MapFS{"migrations/" + name: {Data: []byte("SELECT 1")}}); !errors.Is(err, ErrSchema) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := loadMigrations(fstest.MapFS{}); err == nil {
		t.Fatal("missing migrations accepted")
	}
}

func TestInvalidInputNeverReachesTheDatabase(t *testing.T) {
	if _, err := New(context.Background(), nil); err == nil {
		t.Fatal("nil database accepted")
	}
	// A nil pool would panic if either call tried to use it.
	if _, err := (&Store{}).Append(context.Background(), reviews.Event{}); !errors.Is(err, reviews.ErrInvalid) {
		t.Fatal(err)
	}
}

// firstMigrationChecksum is the SHA-256 of 0001_review_history.sql.
const firstMigrationChecksum = "52078c99b849a4cbbc75053d5c02eda5a91f641212cc07fcc17cd62a0fdce7fa"

// secondMigrationChecksum is the SHA-256 of 0002_actors.sql.
const secondMigrationChecksum = "b0b1e10c76714b4b3f05078b07ab4eddd951d6716c08b25804f472ea899e2e98"

// thirdMigrationChecksum is the SHA-256 of 0003_rules.sql.
const thirdMigrationChecksum = "14ddc08c9cd295a27a5a8a6f73bd061181d752e9f02b994deec135b086493904"

// fourthMigrationChecksum is the SHA-256 of 0004_change_index.sql.
const fourthMigrationChecksum = "3b1fd6c3968581103e822b2ebe80ed685be531452896e0f6897eb9a5688399f6"
