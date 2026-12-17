package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
)

// SharedPostgres is one PostgreSQL server reused by the tests of a package,
// because starting a server takes far longer than creating a database. The
// zero value is ready to use: the server starts on first use. Call Stop from
// TestMain.
//
// Tests sharing a server must not run in parallel: after each test, every
// database and role created on the server is dropped.
type SharedPostgres struct {
	server *postgres.EmbeddedPostgres
	count  int
}

// Server returns the shared server, starting it if needed.
func (s *SharedPostgres) Server(t testing.TB) *postgres.EmbeddedPostgres {
	t.Helper()
	if s.server == nil {
		s.server = SetupPostgres(t)
	}
	return s.server
}

// CreateDatabase creates an empty database for the test and connects to it.
// When the test ends, the connection is closed and the server is reset.
func (s *SharedPostgres) CreateDatabase(t testing.TB) (conn *sql.DB, host string, port int, dbname, user, password string) {
	t.Helper()

	host, port, _, user, password = s.Server(t).GetConnectionDetails()
	s.count++
	dbname = fmt.Sprintf("test_%d", s.count)

	t.Cleanup(func() { s.reset(t) })
	s.withAdmin(t, func(admin *sql.DB) error {
		_, err := admin.Exec("CREATE DATABASE " + dbname)
		return err
	})

	conn, err := sql.Open("pgx", postgresDSN(host, port, dbname, user, password))
	if err != nil {
		t.Fatalf("Failed to connect to database: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.PingContext(context.Background()); err != nil {
		t.Fatalf("Failed to ping database: %v", err)
	}
	return conn, host, port, dbname, user, password
}

// Stop stops the server if it was started.
func (s *SharedPostgres) Stop() {
	if s.server != nil {
		s.server.Stop()
		s.server = nil
	}
}

// reset drops every database and role that tests created. Roles belong to the
// whole server, so one left behind could change the result of a later test.
func (s *SharedPostgres) reset(t testing.TB) {
	t.Helper()
	_, _, defaultDB, _, _ := s.server.GetConnectionDetails()
	s.withAdmin(t, func(admin *sql.DB) error {
		// Objects created by initdb have OIDs below 16384 (FirstNormalObjectId).
		databases, err := queryNames(admin, "SELECT datname FROM pg_catalog.pg_database WHERE oid >= 16384 AND datname <> $1", defaultDB)
		if err != nil {
			return err
		}
		for _, name := range databases {
			if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
				return err
			}
		}
		roles, err := queryNames(admin, "SELECT rolname FROM pg_catalog.pg_roles WHERE oid >= 16384")
		if err != nil || len(roles) == 0 {
			return err
		}
		_, err = admin.Exec("DROP ROLE " + strings.Join(roles, ", "))
		return err
	})
}

// withAdmin runs fn on a connection to the server's maintenance database.
func (s *SharedPostgres) withAdmin(t testing.TB, fn func(*sql.DB) error) {
	t.Helper()
	host, port, _, user, password := s.server.GetConnectionDetails()
	admin, err := sql.Open("pgx", postgresDSN(host, port, "postgres", user, password))
	if err != nil {
		t.Fatalf("Failed to connect to shared PostgreSQL: %v", err)
	}
	defer admin.Close()
	if err := fn(admin); err != nil {
		t.Fatalf("Failed to manage shared PostgreSQL: %v", err)
	}
}

// queryNames returns the quoted identifiers selected by query.
func queryNames(db *sql.DB, query string, args ...any) ([]string, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, ir.QuoteIdentifier(name))
	}
	return names, rows.Err()
}

func postgresDSN(host string, port int, dbname, user, password string) string {
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", user, password, host, port, dbname)
}
