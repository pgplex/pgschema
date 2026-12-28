package dump

import (
	"context"
	"fmt"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

// Issue #595: pg_stat_statements' view was dumped while its required function
// was omitted. Neither definition belongs in an application schema dump.
func TestDumpExtensionMembers(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	db, host, port, name, user, password := sharedPG.CreateDatabase(t)
	ctx := context.Background()
	// Catalog inspection and view creation do not execute pg_stat_statements,
	// so the bundled extension needs no shared_preload_libraries modification.
	_, err := db.ExecContext(ctx, `
		CREATE EXTENSION pg_stat_statements;
		CREATE TABLE app_requests (id integer PRIMARY KEY);
		CREATE VIEW app_stats AS SELECT queryid FROM pg_stat_statements;
		GRANT SELECT ON app_requests TO PUBLIC;
		GRANT SELECT (queryid) ON pg_stat_statements TO PUBLIC;
	`)
	require.NoError(t, err)
	config := &DumpConfig{
		Host: host, Port: port, DB: name, User: user, Password: password,
		Schema: "public", NoComments: true,
	}
	dumped, err := ExecuteDump(config)
	require.NoError(t, err)
	require.NotContains(t, dumped, "VIEW pg_stat_statements")
	require.NotContains(t, dumped, "CREATE OR REPLACE FUNCTION pg_stat_statements")
	require.NotContains(t, dumped, "ON TABLE pg_stat_statements")
	require.Contains(t, dumped, "CREATE OR REPLACE VIEW app_stats")
	require.Contains(t, dumped, "FROM pg_stat_statements")
	require.Contains(t, dumped, "GRANT SELECT ON TABLE app_requests TO PUBLIC")
	// Reload the unmodified native dump while the extension is still installed.
	_, err = db.ExecContext(ctx, `DROP VIEW app_stats; DROP TABLE app_requests;`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, dumped)
	require.NoError(t, err)
	roundtrip, err := ExecuteDump(config)
	require.NoError(t, err)
	require.Equal(t, dumped, roundtrip)
}

// Issue #725: extension objects outside the managed schema must stay qualified,
// even when the database search_path makes them visible to the inspector.
func TestDumpExtensionQualifiers(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	db, host, port, name, user, password := sharedPG.CreateDatabase(t)
	ctx := context.Background()
	_, err := db.ExecContext(ctx, `
		CREATE ROLE extension_reader;
		CREATE SCHEMA extensions;
		CREATE EXTENSION pg_trgm SCHEMA extensions;
		CREATE EXTENSION hstore SCHEMA extensions;
		CREATE TABLE images (id bigint PRIMARY KEY, image_name text NOT NULL, attrs extensions.hstore, history extensions.hstore[]);
		CREATE INDEX images_gin ON images USING gin (image_name extensions.gin_trgm_ops);
		CREATE INDEX images_gist ON images USING gist (image_name extensions.gist_trgm_ops);
		CREATE FUNCTION get_attrs(p extensions.hstore) RETURNS extensions.hstore LANGUAGE sql AS $$ SELECT p $$;
		CREATE FUNCTION extensions.bucket(id integer) RETURNS integer LANGUAGE sql IMMUTABLE AS $$ SELECT id % 10 $$;
		CREATE TABLE buckets (id integer NOT NULL) PARTITION BY LIST (extensions.bucket(id));
		CREATE FUNCTION lower(text) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT upper($1) $$;
		CREATE TABLE shadowed (name text NOT NULL) PARTITION BY LIST (public.lower(name));
		CREATE TABLE shadowed_a PARTITION OF shadowed FOR VALUES IN ('A');
		COMMENT ON FUNCTION get_attrs(extensions.hstore) IS 'qualified extension type';
		REVOKE EXECUTE ON FUNCTION get_attrs(extensions.hstore) FROM PUBLIC;
		GRANT EXECUTE ON FUNCTION get_attrs(extensions.hstore) TO extension_reader;
		CREATE PROCEDURE set_attrs(IN p extensions.hstore) LANGUAGE sql AS $$ SELECT 1 $$;
		COMMENT ON PROCEDURE set_attrs(extensions.hstore) IS 'qualified procedure';
		REVOKE EXECUTE ON PROCEDURE set_attrs(extensions.hstore) FROM PUBLIC;
		GRANT EXECUTE ON PROCEDURE set_attrs(extensions.hstore) TO extension_reader;
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE %s SET search_path TO public, extensions`, ir.QuoteIdentifier(name)))
	require.NoError(t, err)
	config := &DumpConfig{Host: host, Port: port, DB: name, User: user, Password: password,
		Schema: "public", NoComments: true}
	dumped, err := ExecuteDump(config)
	require.NoError(t, err)
	for _, expected := range []string{
		"image_name extensions.gin_trgm_ops",
		"image_name extensions.gist_trgm_ops",
		"attrs extensions.hstore",
		"history extensions.hstore[]",
		"PARTITION BY LIST (extensions.bucket(id))",
		"PARTITION BY LIST (public.lower(name))",
		"p extensions.hstore",
		"RETURNS extensions.hstore",
		"COMMENT ON FUNCTION get_attrs(extensions.hstore)",
		"REVOKE EXECUTE ON FUNCTION get_attrs(p extensions.hstore)",
		"GRANT EXECUTE ON FUNCTION get_attrs(p extensions.hstore) TO extension_reader",
		"COMMENT ON PROCEDURE set_attrs(extensions.hstore)",
		"REVOKE EXECUTE ON PROCEDURE set_attrs(IN p extensions.hstore)",
		"GRANT EXECUTE ON PROCEDURE set_attrs(IN p extensions.hstore) TO extension_reader",
	} {
		require.Contains(t, dumped, expected)
	}
	_, err = db.ExecContext(ctx, `
		DROP TABLE images;
		DROP TABLE buckets;
		DROP TABLE shadowed;
		DROP FUNCTION public.lower(text);
		DROP FUNCTION get_attrs(extensions.hstore);
		DROP PROCEDURE set_attrs(extensions.hstore);
		SET search_path TO public;
	`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, dumped)
	require.NoError(t, err, dumped)
	_, err = db.ExecContext(ctx, "INSERT INTO shadowed VALUES ('a')")
	require.NoError(t, err, "the restored key must call public.lower")
	roundtrip, err := ExecuteDump(config)
	require.NoError(t, err)
	require.Equal(t, dumped, roundtrip)
}

// An application partition remains managed even when its parent is an
// extension member. Replaying its dump must preserve its own column rules.
func TestDumpExtensionPartitionOverrides(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	db, host, port, name, user, password := sharedPG.CreateDatabase(t)
	ctx := context.Background()
	_, err := db.ExecContext(ctx, `CREATE SCHEMA extension595; CREATE EXTENSION hstore SCHEMA extension595;`)
	require.NoError(t, err)
	for _, tc := range []struct{ parentSchema, childSchema string }{
		{"public", "public"},
		{"Extension Space", "App Space"},
	} {
		t.Run(tc.childSchema, func(t *testing.T) {
			parent := ir.QuoteIdentifier(tc.parentSchema) + `."Member Parent"`
			child := ir.QuoteIdentifier(tc.childSchema) + `."App Child"`
			_, err := db.ExecContext(ctx, fmt.Sprintf(`
				CREATE SCHEMA IF NOT EXISTS %s;
				CREATE SCHEMA IF NOT EXISTS %s;
				CREATE TABLE %s (
					id integer NOT NULL,
					priority integer DEFAULT 0,
					notes text,
					inherited integer DEFAULT 42 NOT NULL,
					calculated integer GENERATED ALWAYS AS (id * 2) STORED
				) PARTITION BY RANGE (id);
				ALTER EXTENSION hstore ADD TABLE %s;
				CREATE TABLE %s PARTITION OF %s (
					priority DEFAULT 10, notes NOT NULL
				) FOR VALUES FROM (0) TO (100);
			`, ir.QuoteIdentifier(tc.parentSchema), ir.QuoteIdentifier(tc.childSchema), parent, parent, child, parent))
			require.NoError(t, err)
			config := &DumpConfig{Host: host, Port: port, DB: name, User: user, Password: password,
				Schema: tc.childSchema, NoComments: true, QualifySchema: true}
			dumped, err := ExecuteDump(config)
			require.NoError(t, err)
			require.NotContains(t, dumped, `CREATE TABLE IF NOT EXISTS `+parent+` (`)
			_, err = db.ExecContext(ctx, `DROP TABLE `+child)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, dumped)
			require.NoError(t, err, dumped)
			var priority, inherited, calculated int
			err = db.QueryRowContext(ctx, `INSERT INTO `+child+` (id, notes) VALUES (1, 'kept') RETURNING priority, inherited, calculated`).Scan(&priority, &inherited, &calculated)
			require.NoError(t, err)
			require.Equal(t, 10, priority, "partition default must survive dump replay")
			require.Equal(t, 42, inherited)
			require.Equal(t, 2, calculated)
			_, err = db.ExecContext(ctx, `INSERT INTO `+child+` (id) VALUES (2)`)
			require.ErrorContains(t, err, "23502", "partition NOT NULL must survive dump replay")
			roundtrip, err := ExecuteDump(config)
			require.NoError(t, err)
			require.Equal(t, dumped, roundtrip)
			_, err = db.ExecContext(ctx, `DROP TABLE `+child+`; ALTER EXTENSION hstore DROP TABLE `+parent+`; DROP TABLE `+parent)
			require.NoError(t, err)
		})
	}
}
