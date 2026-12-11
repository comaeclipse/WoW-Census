// Package testkit gives integration tests an isolated, throwaway PostgreSQL
// database with every migration applied.
//
// Set WC_TEST_ADMIN_URL to a role that may CREATE DATABASE, for example
// postgres://skarz@127.0.0.1:5433/postgres. Without it, integration tests skip.
// Each test gets its own database (wc_test_<random>), dropped when it ends, so
// parallel agents and parallel tests never share state.
package testkit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/db"
)

// DB is an isolated test database.
type DB struct {
	Name string
	URL  string
	Pool *pgxpool.Pool
}

// New creates a migrated database for t and drops it at cleanup.
func New(t testing.TB) *DB {
	t.Helper()
	admin := os.Getenv("WC_TEST_ADMIN_URL")
	if admin == "" {
		t.Skip("WC_TEST_ADMIN_URL not set; skipping PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "wc_test_" + hex.EncodeToString(b)
	ac, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close(ctx)
	if _, err := ac.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	d := &DB{Name: name, URL: u.String()}
	t.Cleanup(func() {
		if d.Pool != nil {
			d.Pool.Close()
		}
		// WC_TEST_KEEP=1 keeps the database of a failed test for inspection; =always keeps every one.
		if k := os.Getenv("WC_TEST_KEEP"); k == "always" || (k != "" && t.Failed()) {
			t.Logf("kept test database %s", name)
			return
		}
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Logf("drop %s: %v", name, err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Logf("drop %s: %v", name, err)
		}
	})
	conn, err := pgx.Connect(ctx, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn, func(string, ...any) {}); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	conn.Close(ctx)
	if d.Pool, err = pgxpool.New(ctx, d.URL); err != nil {
		t.Fatal(err)
	}
	return d
}

// Exec runs SQL in the test database or fails the test.
func (d *DB) Exec(t testing.TB, sql string, args ...any) {
	t.Helper()
	if _, err := d.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}
