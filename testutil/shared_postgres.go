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

// Database is a database created for one test, with an open connection to it.
type Database struct {
	Conn     *sql.DB
	Host     string
	Port     int
	Name     string
	User     string
	Password string
}

// NewDatabase creates an empty database for the test and connects to it. When
// the test ends, the connection is closed and the server is reset. In short
// mode it skips the test instead.
func (s *SharedPostgres) NewDatabase(t testing.TB) *Database {
	t.Helper()
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	host, port, _, user, password := s.Server(t).GetConnectionDetails()
	s.count++
	db := &Database{Host: host, Port: port, Name: fmt.Sprintf("test_%d", s.count), User: user, Password: password}

	t.Cleanup(func() { s.reset(t) })
	s.withAdmin(t, func(admin *sql.DB) error {
		_, err := admin.Exec("CREATE DATABASE " + db.Name)
		return err
	})

	db.Conn = db.Connect(t)
	return db
}

// CreateDatabase is NewDatabase with the connection details as separate values.
func (s *SharedPostgres) CreateDatabase(t testing.TB) (conn *sql.DB, host string, port int, dbname, user, password string) {
	t.Helper()
	db := s.NewDatabase(t)
	return db.Conn, db.Host, db.Port, db.Name, db.User, db.Password
}

// Connect opens another connection as the current User, closed when the test ends.
func (db *Database) Connect(t testing.TB) *sql.DB {
	t.Helper()
	conn, err := sql.Open("pgx", postgresDSN(db.Host, db.Port, db.Name, db.User, db.Password))
	if err != nil {
		t.Fatalf("Failed to connect to database: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.PingContext(context.Background()); err != nil {
		t.Fatalf("Failed to ping database: %v", err)
	}
	return conn
}

// Exec runs SQL that must succeed.
func (db *Database) Exec(t testing.TB, query string, args ...any) {
	t.Helper()
	if _, err := db.Conn.Exec(query, args...); err != nil {
		t.Fatalf("Failed to execute SQL: %v\n%s", err, query)
	}
}

// Count returns the single integer a query selects, usually a count(*).
func (db *Database) Count(t testing.TB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Conn.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("Failed to query: %v\n%s", err, query)
	}
	return n
}

// Columns returns the columns of a table in position order, and none for a
// table that does not exist.
func (db *Database) Columns(t testing.TB, schema, table string) []string {
	t.Helper()
	rows, err := db.Conn.Query(`
		SELECT column_name FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 ORDER BY ordinal_position`, schema, table)
	if err != nil {
		t.Fatalf("Failed to read the columns of %s.%s: %v", schema, table, err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("Failed to read the columns of %s.%s: %v", schema, table, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("Failed to read the columns of %s.%s: %v", schema, table, err)
	}
	return names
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
