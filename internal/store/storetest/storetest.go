// Package storetest gives a test its own fresh Postgres database with vector and pg_trgm.
package storetest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EnvURL names the variable that points the tests at a Postgres they may create databases in.
const EnvURL = "PW_TEST_DATABASE_URL"

var (
	seq     atomic.Int64
	notName = regexp.MustCompile(`[^a-z0-9_]+`)
)

// New creates a database named after the test, enables vector and pg_trgm, and drops it when the
// test ends. It skips the test when PW_TEST_DATABASE_URL is unset, and fails it instead when
// PW_REQUIRE_DB=1 or CI is set: there a check that skipped every database test is no check.
func New(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()
	admin := os.Getenv(EnvURL)
	if admin == "" && (os.Getenv("PW_REQUIRE_DB") == "1" || os.Getenv("CI") != "") {
		t.Fatalf("%s is not set and PW_REQUIRE_DB or CI is: the Postgres tests must run", EnvURL)
	}
	if admin == "" {
		t.Skipf("%s is not set: run `make db-up` and export the URL it prints to run Postgres tests", EnvURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	name := dbName(t.Name())
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("storetest: connect to %s: %v", EnvURL, err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("storetest: create database %s: %v", name, err)
	}

	dbURL, err := withDatabase(admin, name)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("storetest: open %s: %v", name, err)
	}
	t.Cleanup(func() {
		pool.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Errorf("storetest: drop %s: %v", name, err)
			return
		}
		defer c.Close(ctx)
		if _, err := c.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("storetest: drop %s: %v", name, err)
		}
	})
	if _, err := pool.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS vector; CREATE EXTENSION IF NOT EXISTS pg_trgm"); err != nil {
		t.Fatalf("storetest: extensions in %s: %v", name, err)
	}
	return pool, dbURL
}

// dbName makes a database name from the test name, unique within this process and across runs.
func dbName(test string) string {
	n := notName.ReplaceAllString(strings.ToLower(test), "_")
	if len(n) > 30 {
		n = n[:30]
	}
	return fmt.Sprintf("t_%s_%d_%d", n, os.Getpid(), seq.Add(1))
}

func withDatabase(raw, db string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", EnvURL, err)
	}
	u.Path = "/" + db
	return u.String(), nil
}
