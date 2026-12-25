// Package storetest gives each test an empty, migrated database of its own: a fresh schema in the
// PostgreSQL that AHORN_TEST_DATABASE_URL names. scripts/with-postgres.sh starts a throwaway one.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elisiei/ahorn/internal/store"
)

// setupLock serializes test schema setup; it differs from the migrations' lock.
const setupLock = "418363961967" // the migrations' key ("ahorn" as hex) + 1

// Open returns a store in a new schema, dropped when the test ends. Without
// AHORN_TEST_DATABASE_URL the test is skipped.
func Open(t testing.TB) *store.Store {
	t.Helper()
	s, err := store.OpenConfig(context.Background(), Config(t))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

// Config creates a new, empty schema and returns a pool configuration that uses it, for tests that
// open the store themselves. The schema is dropped when the test ends.
func Config(t testing.TB) *pgxpool.Config {
	t.Helper()
	url := os.Getenv("AHORN_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("AHORN_TEST_DATABASE_URL is not set; run tests through scripts/with-postgres.sh")
	}
	ctx := context.Background()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	schema := "test_" + hex.EncodeToString(b)

	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	defer admin.Close(ctx)
	// The extension lives in public, shared by every test schema, so dropping a schema keeps it.
	// Test binaries run in parallel and CREATE EXTENSION IF NOT EXISTS races, hence the lock.
	err = pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
		for _, sql := range []string{"SELECT pg_advisory_xact_lock(" + setupLock + ")", "CREATE EXTENSION IF NOT EXISTS pg_trgm SCHEMA public", "CREATE SCHEMA " + schema} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("prepare test schema: %v", err)
	}
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), url)
		if err != nil {
			return
		}
		defer conn.Close(context.Background())
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	})

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	cfg.MaxConns = 8
	return cfg
}
