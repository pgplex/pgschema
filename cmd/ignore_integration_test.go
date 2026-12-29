package cmd

// Ignore Integration Tests
// These integration tests verify the pgschema.toml [ignore] functionality across
// dump, plan, and apply with various database object types and ignore patterns,
// including wildcards and negation.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pgplex/pgschema/cmd/dump"
	"github.com/pgplex/pgschema/internal/include"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// ignoreConfig goes with ignoreSchemaSQL: it names the objects marked there as
// ignored.
const ignoreConfig = `[ignore]
tables = ["temp_*", "test_*", "!test_core_*"]

views = ["debug_*", "*_view_tmp"]

functions = ["fn_test_*", "fn_debug_*"]

procedures = ["sp_temp_*"]

types = ["type_test_*"]

sequences = ["seq_temp_*"]
`

// ignoreSchemaSQL has a managed and an ignored object of each kind.
const ignoreSchemaSQL = `
-- Create user status enum type
CREATE TYPE user_status AS ENUM ('active', 'inactive', 'suspended');

-- Create test enum type (to be ignored)
CREATE TYPE type_test_enum AS ENUM ('test1', 'test2');

-- Create regular tables
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL,
    status user_status DEFAULT 'active'
);

CREATE TABLE orders (
    id SERIAL PRIMARY KEY,
    user_id INTEGER REFERENCES users(id),
    total_amount DECIMAL(10,2) NOT NULL,
    created_at TIMESTAMP DEFAULT NOW()
);

CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    price DECIMAL(10,2) NOT NULL
);

-- Create temporary tables (to be ignored)
CREATE TABLE temp_backup (
    id SERIAL PRIMARY KEY,
    data TEXT,
    created_at TIMESTAMP DEFAULT NOW()
);

CREATE TABLE temp_cache (
    key TEXT PRIMARY KEY,
    value TEXT,
    expires_at TIMESTAMP
);

CREATE TABLE temp_session (
    session_id TEXT PRIMARY KEY,
    user_id INTEGER,
    created_at TIMESTAMP DEFAULT NOW()
);

-- Create test tables (to be ignored, except core)
CREATE TABLE test_data (
    id SERIAL PRIMARY KEY,
    test_value TEXT
);

CREATE TABLE test_results (
    id SERIAL PRIMARY KEY,
    result TEXT
);

-- Create test core table (NOT ignored due to negation pattern)
CREATE TABLE test_core_config (
    id SERIAL PRIMARY KEY,
    config_key TEXT NOT NULL,
    config_value TEXT NOT NULL
);

-- Create regular sequences
CREATE SEQUENCE user_id_seq;

-- Create temp sequence (to be ignored)
CREATE SEQUENCE seq_temp_counter;

-- Create regular views
CREATE VIEW user_orders_view AS
SELECT u.name, u.email, o.total_amount, o.created_at
FROM users u
JOIN orders o ON u.id = o.user_id;

CREATE VIEW product_summary AS
SELECT COUNT(*) as total_products, AVG(price) as avg_price
FROM products;

-- Create debug views (to be ignored)
CREATE VIEW debug_performance AS
SELECT 'debug_data' as info;

CREATE VIEW debug_stats AS
SELECT 'debug_stats' as stats;

-- Create temp view (to be ignored)
CREATE VIEW orders_view_tmp AS
SELECT * FROM orders WHERE created_at > NOW() - INTERVAL '1 hour';

-- Create regular functions
CREATE OR REPLACE FUNCTION get_user_count() RETURNS INTEGER AS $$
BEGIN
    RETURN (SELECT COUNT(*) FROM users);
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION calculate_total(p_user_id INTEGER) RETURNS DECIMAL AS $$
BEGIN
    RETURN (SELECT COALESCE(SUM(total_amount), 0) FROM orders WHERE user_id = p_user_id);
END;
$$ LANGUAGE plpgsql;

-- Create test functions (to be ignored)
CREATE OR REPLACE FUNCTION fn_test_helper() RETURNS TEXT AS $$
BEGIN
    RETURN 'test helper';
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION fn_debug_log(p_message TEXT) RETURNS VOID AS $$
BEGIN
    -- Debug function
    RETURN;
END;
$$ LANGUAGE plpgsql;

-- Create regular procedure
CREATE OR REPLACE PROCEDURE process_orders()
LANGUAGE plpgsql
AS $$
BEGIN
    -- Process orders logic
    UPDATE orders SET total_amount = total_amount * 1.1 WHERE total_amount > 100;
END;
$$;

-- Create temp procedure (to be ignored)
CREATE OR REPLACE PROCEDURE sp_temp_cleanup()
LANGUAGE plpgsql
AS $$
BEGIN
    DELETE FROM temp_cache WHERE expires_at < NOW();
END;
$$;

-- Create external table (to be ignored)
CREATE TABLE temp_external_users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT NOW()
);
`

func TestIgnoreIntegration(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, ignoreSchemaSQL)
	// Apply changes the target, so it gets a database of its own.
	applyDB := newTargetDB(t)
	applyDB.Exec(t, ignoreSchemaSQL)
	writeFile(t, "pgschema.toml", ignoreConfig)

	t.Run("dump", func(t *testing.T) {
		output, err := db.cli(t, "dump")
		require.NoError(t, err)
		for _, managed := range []string{
			"CREATE TABLE IF NOT EXISTS users",
			"CREATE TABLE IF NOT EXISTS orders",
			"CREATE TABLE IF NOT EXISTS products",
			"CREATE TABLE IF NOT EXISTS test_core_config", // Not ignored due to negation
			"CREATE OR REPLACE VIEW user_orders_view",
			"CREATE OR REPLACE VIEW product_summary",
			"CREATE OR REPLACE FUNCTION get_user_count",
			"CREATE OR REPLACE FUNCTION calculate_total",
			"CREATE OR REPLACE PROCEDURE process_orders",
			"CREATE TYPE user_status",
			"CREATE SEQUENCE IF NOT EXISTS user_id_seq",
		} {
			require.Contains(t, output, managed)
		}
		for _, ignored := range []string{
			"temp_backup",
			"temp_cache",
			"temp_session",
			"test_data",
			"test_results",
			"debug_performance",
			"debug_stats",
			"orders_view_tmp",
			"fn_test_helper",
			"fn_debug_log",
			"sp_temp_cleanup",
			"type_test_enum",
			"seq_temp_counter",
		} {
			require.NotContains(t, output, ignored)
		}
	})

	t.Run("plan", func(t *testing.T) {
		writeFile(t, "schema.sql", `
-- User status enum type (needed for users table)
CREATE TYPE user_status AS ENUM ('active', 'inactive', 'suspended');

-- Modified regular table (should appear in plan)
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL,
    status user_status DEFAULT 'active',
    phone TEXT -- NEW COLUMN
);

-- Modified ignored table (should NOT appear in plan)
CREATE TABLE temp_backup (
    id SERIAL PRIMARY KEY,
    data TEXT,
    created_at TIMESTAMP DEFAULT NOW(),
    backup_type TEXT -- NEW COLUMN - should be ignored
);

-- Keep test_core_config (should appear due to negation)
CREATE TABLE test_core_config (
    id SERIAL PRIMARY KEY,
    config_key TEXT NOT NULL,
    config_value TEXT NOT NULL,
    updated_at TIMESTAMP DEFAULT NOW() -- NEW COLUMN
);
`)
		output := db.plan(t, "public").HumanColored(false)
		require.Contains(t, output, "users")
		require.Contains(t, output, "test_core_config") // Not ignored due to negation
		require.NotContains(t, output, "temp_backup")
	})

	t.Run("dependencies_on_ignored_tables", func(t *testing.T) {
		testDependenciesOnIgnoredTables(t, db)
	})

	// Ignored objects are left out of the fingerprint and stay as they are.
	t.Run("apply", func(t *testing.T) {
		requireIgnoredObjects := func() {
			t.Helper()
			require.NotEmpty(t, applyDB.Columns(t, "public", "temp_backup"))
			require.NotEmpty(t, applyDB.Columns(t, "public", "test_data"))
			require.Equal(t, 1, applyDB.Count(t, "SELECT count(*) FROM pg_proc WHERE oid = to_regprocedure('public.sp_temp_cleanup()') AND prokind = 'p'"))
		}
		requireIgnoredObjects()
		// Only the objects that are not ignored
		writeFile(t, "schema.sql", `
-- Regular enum type (not ignored)
CREATE TYPE user_status AS ENUM ('active', 'inactive', 'suspended');

-- Regular tables (not ignored)
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL,
    status user_status DEFAULT 'active'
);

CREATE TABLE orders (
    id SERIAL PRIMARY KEY,
    user_id INTEGER REFERENCES users(id),
    total_amount DECIMAL(10,2) NOT NULL,
    created_at TIMESTAMP DEFAULT NOW()
);

CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    price DECIMAL(10,2) NOT NULL
);

-- Keep test_core_config (not ignored due to negation pattern !test_core_*)
CREATE TABLE test_core_config (
    id SERIAL PRIMARY KEY,
    config_key TEXT NOT NULL,
    config_value TEXT NOT NULL
);

-- Regular sequence (not ignored)
CREATE SEQUENCE IF NOT EXISTS user_id_seq;

-- Regular views (not ignored)
CREATE VIEW user_orders_view AS
SELECT u.name, u.email, o.total_amount, o.created_at
FROM users u
JOIN orders o ON u.id = o.user_id;

CREATE VIEW product_summary AS
SELECT COUNT(*) as total_products, AVG(price) as avg_price
FROM products;

-- Regular functions (not ignored)
CREATE OR REPLACE FUNCTION get_user_count() RETURNS INTEGER AS $$
BEGIN
    RETURN (SELECT COUNT(*) FROM users);
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION calculate_total(p_user_id INTEGER) RETURNS DECIMAL AS $$
BEGIN
    RETURN (SELECT COALESCE(SUM(total_amount), 0) FROM orders WHERE user_id = p_user_id);
END;
$$ LANGUAGE plpgsql;

-- Regular procedure (not ignored)
CREATE OR REPLACE PROCEDURE process_orders()
LANGUAGE plpgsql
AS $$
BEGIN
    -- Process orders logic
    UPDATE orders SET total_amount = total_amount * 1.1 WHERE total_amount > 100;
END;
$$;
`)
		_, err := applyDB.cli(t, "apply", "--file", "schema.sql", "--auto-approve")
		require.NoError(t, err)
		requireIgnoredObjects()
	})
}

// testDependenciesOnIgnoredTables tests that what depends on an ignored table is
// kept: triggers on it (issue #56), foreign keys to it (issue #167) and views
// over it. It adds to the objects of ignoreSchemaSQL.
func testDependenciesOnIgnoredTables(t *testing.T, db *targetDB) {
	db.Exec(t, `
-- External/ignored table for FK test (temp_* pattern)
CREATE TABLE temp_external_suppliers (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    contact_email TEXT
);

-- Managed table with FK to ignored table
CREATE TABLE supplier_contracts (
    id SERIAL PRIMARY KEY,
    supplier_id INTEGER NOT NULL,
    contract_value DECIMAL(10,2) NOT NULL,
    CONSTRAINT fk_supplier FOREIGN KEY (supplier_id) REFERENCES temp_external_suppliers(id)
);

-- Trigger function for syncing from ignored table (reuses existing temp_external_users and users)
CREATE OR REPLACE FUNCTION sync_external_user_profile()
RETURNS trigger AS $$
BEGIN
    INSERT INTO users (name, email, status)
    VALUES ('External User', NEW.email, 'active');
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- Trigger on ignored external table (reuses temp_external_users from createTestSchema)
CREATE TRIGGER on_external_user_created
    AFTER INSERT ON temp_external_users
    FOR EACH ROW
    EXECUTE FUNCTION sync_external_user_profile();

-- View that references ignored table
CREATE VIEW supplier_contract_summary AS
SELECT s.name, s.contact_email, c.contract_value
FROM temp_external_suppliers s
JOIN supplier_contracts c ON s.id = c.supplier_id;
`)

	t.Run("single_file_dump", func(t *testing.T) {
		output, err := db.cli(t, "dump")
		require.NoError(t, err)
		require.NotContains(t, output, "CREATE TABLE IF NOT EXISTS temp_external_suppliers")
		require.NotContains(t, output, "CREATE TABLE IF NOT EXISTS temp_external_users")
		require.Contains(t, output, "fk_supplier")
		require.Contains(t, output, "temp_external_suppliers")
		require.Contains(t, output, "on_external_user_created")
		require.Contains(t, output, "supplier_contract_summary")
	})

	// Multi-file dump (issue #167 bug was here)
	t.Run("multi_file_dump", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "schema.sql")
		_, err := dump.ExecuteDump(&dump.DumpConfig{
			TargetConnection: db.connection(), Schema: "public", MultiFile: true, File: file,
		})
		require.NoError(t, err)

		// Resolve the generated includes so postponed constraints are checked too.
		output, err := include.NewProcessor(dir).ProcessFile(file)
		require.NoError(t, err)
		require.Contains(t, output, "CREATE TABLE IF NOT EXISTS supplier_contracts")
		require.NotContains(t, output, "CREATE TABLE IF NOT EXISTS temp_external_suppliers")
		// Verify the FK itself, rather than a reference in a view or comment.
		require.Contains(t, output, "ADD CONSTRAINT fk_supplier FOREIGN KEY (supplier_id) REFERENCES temp_external_suppliers (id)")

		view, err := os.ReadFile(filepath.Join(dir, "views", "supplier_contract_summary.sql"))
		require.NoError(t, err)
		require.Contains(t, string(view), "temp_external_suppliers")
	})

	// A desired state that depends on ignored tables neither creates nor drops
	// them. The new column gives the plan something to do.
	t.Run("plan", func(t *testing.T) {
		writeFile(t, "schema.sql", `
-- Reuse existing objects but with a modification to generate a diff
CREATE TYPE user_status AS ENUM ('active', 'inactive', 'suspended');

CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL,
    status user_status DEFAULT 'active'
);

-- External tables (ignored)
CREATE TABLE temp_external_suppliers (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    contact_email TEXT
);

CREATE TABLE temp_external_users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT NOW()
);

-- Modified table with FK to ignored table (add new column to generate diff)
CREATE TABLE supplier_contracts (
    id SERIAL PRIMARY KEY,
    supplier_id INTEGER NOT NULL,
    contract_value DECIMAL(10,2) NOT NULL,
    notes TEXT,  -- NEW COLUMN
    CONSTRAINT fk_supplier FOREIGN KEY (supplier_id) REFERENCES temp_external_suppliers(id)
);

-- Trigger function
CREATE OR REPLACE FUNCTION sync_external_user_profile()
RETURNS trigger AS $$
BEGIN
    INSERT INTO users (name, email, status)
    VALUES ('External User', NEW.email, 'active');
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- Trigger on ignored table
CREATE TRIGGER on_external_user_created
    AFTER INSERT ON temp_external_users
    FOR EACH ROW
    EXECUTE FUNCTION sync_external_user_profile();

-- View referencing ignored table
CREATE VIEW supplier_contract_summary AS
SELECT s.name, s.contact_email, c.contract_value
FROM temp_external_suppliers s
JOIN supplier_contracts c ON s.id = c.supplier_id;
`)
		planned := db.plan(t, "public")
		output := sqlOf(planned)
		for _, table := range []string{"temp_external_suppliers", "temp_external_users"} {
			require.NotContains(t, output, "CREATE TABLE IF NOT EXISTS "+table)
			require.NotContains(t, output, "DROP TABLE IF EXISTS "+table)
		}
		require.Contains(t, planned.HumanColored(false), "supplier_contracts")
	})
}

// TestIgnoreObjects covers one [ignore] section at a time: what it names is
// missing from the dump, and planning a schema file without it finds nothing to
// do, instead of dropping it.
func TestIgnoreObjects(t *testing.T) {
	tests := []struct {
		name string
		// setup creates the managed and the ignored objects in the target.
		setup  string
		config string
		// desired is the schema file: the managed objects, and whatever ignored
		// ones the case wants to see left out of the plan.
		desired string
		managed []string // in the dump
		ignored []string // neither in the dump nor in the plan
	}{
		{
			// Grants and default privileges by grantee. The desired state keeps the
			// ignored ones.
			name: "privileges",
			setup: `
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT NOT NULL
);

CREATE TABLE orders (
    id SERIAL PRIMARY KEY,
    user_id INTEGER REFERENCES users(id),
    total_amount DECIMAL(10,2) NOT NULL
);

CREATE ROLE app_reader;
CREATE ROLE deploy_bot;
CREATE ROLE admin_role;

-- Privileges to keep
GRANT SELECT ON users TO app_reader;
GRANT SELECT ON orders TO app_reader;

-- Privileges to ignore (deploy_bot)
GRANT ALL ON users TO deploy_bot;
GRANT ALL ON orders TO deploy_bot;

-- Privileges to ignore (admin_role)
GRANT SELECT, INSERT, UPDATE, DELETE ON users TO admin_role;

-- Default privileges to keep
ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO app_reader;

-- Default privileges to ignore (deploy_bot)
ALTER DEFAULT PRIVILEGES GRANT ALL ON TABLES TO deploy_bot;
`,
			config: `[ignore]
privileges = ["deploy_bot", "admin_*"]

default_privileges = ["deploy_bot"]
`,
			desired: `
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    email TEXT NOT NULL
);

CREATE TABLE orders (
    id SERIAL PRIMARY KEY,
    user_id INTEGER REFERENCES users(id),
    total_amount DECIMAL(10,2) NOT NULL
);

-- Keep these privileges
GRANT SELECT ON users TO app_reader;
GRANT SELECT ON orders TO app_reader;

-- These should be ignored in plan
GRANT ALL ON users TO deploy_bot;
GRANT ALL ON orders TO deploy_bot;
GRANT SELECT, INSERT, UPDATE, DELETE ON users TO admin_role;

-- Default privileges
ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO app_reader;
ALTER DEFAULT PRIVILEGES GRANT ALL ON TABLES TO deploy_bot;
`,
			managed: []string{"app_reader"},
			ignored: []string{"deploy_bot", "admin_role"},
		},
		{
			// Issue #392: a REVOKE FROM PUBLIC on an ignored function, as extensions
			// leave it, and a GRANT on an ignored table.
			name: "privileges_of_ignored_objects",
			setup: `
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL
);

-- Simulate extension-installed functions with revoked PUBLIC EXECUTE
CREATE OR REPLACE FUNCTION dblink_connect_u(text) RETURNS text AS $$
BEGIN RETURN 'stub'; END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION dblink_connect_u(text, text) RETURNS text AS $$
BEGIN RETURN 'stub'; END;
$$ LANGUAGE plpgsql;

-- Revoke default PUBLIC EXECUTE (simulates extension behavior)
REVOKE EXECUTE ON FUNCTION dblink_connect_u(text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION dblink_connect_u(text, text) FROM PUBLIC;

-- Also test table privileges on ignored tables
CREATE TABLE temp_data (
    id SERIAL PRIMARY KEY,
    value TEXT
);

CREATE ROLE app_user;

GRANT SELECT ON temp_data TO app_user;
GRANT SELECT ON users TO app_user;
`,
			config: `[ignore]
functions = ["dblink_*"]

tables = ["temp_*"]
`,
			desired: `
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL
);

GRANT SELECT ON users TO app_user;
`,
			managed: []string{"CREATE TABLE IF NOT EXISTS users", "app_user"},
			ignored: []string{"dblink_connect_u", "temp_data"},
		},
		{
			// Issue #406: an index added directly to a production database.
			name: "indexes",
			setup: `
CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    category TEXT
);

CREATE INDEX products_name_idx ON products(name);
CREATE INDEX manual_perf_idx ON products(category);
`,
			config: `[ignore]
indexes = ["manual_*"]
`,
			desired: `
CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    category TEXT
);

CREATE INDEX products_name_idx ON products(name);
`,
			managed: []string{"products_name_idx"},
			ignored: []string{"manual_perf_idx"},
		},
		{
			// Issues #447 and #429: a foreign key added back out-of-band, for example
			// after a migration tool that disables constraints.
			name: "constraints",
			setup: `
CREATE TABLE categories (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL
);

CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    category_id INTEGER
);

ALTER TABLE products
    ADD CONSTRAINT fk_products_category FOREIGN KEY (category_id) REFERENCES categories(id);
`,
			config: `[ignore]
constraints = ["fk_*"]
`,
			desired: `
CREATE TABLE categories (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL
);

CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    category_id INTEGER
);
`,
			managed: []string{"products_pkey"},
			ignored: []string{"fk_products_category"},
		},
		{
			// Issue #407: a trigger that an extension adds, such as the
			// _vectorizer_src_trg_* triggers of pgai. It shares its function with the
			// managed trigger, so that nothing else is unmanaged.
			name: "triggers",
			setup: `
CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    updated_at TIMESTAMPTZ
);

CREATE FUNCTION set_updated_at() RETURNS trigger AS $$
BEGIN
    NEW.updated_at = now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER products_set_updated_at
    BEFORE UPDATE ON products
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER _vectorizer_src_trg_products
    BEFORE INSERT ON products
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
`,
			config: `[ignore]
triggers = ["_vectorizer_src_trg_*"]
`,
			desired: `
CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    updated_at TIMESTAMPTZ
);

CREATE FUNCTION set_updated_at() RETURNS trigger AS $$
BEGIN
    NEW.updated_at = now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER products_set_updated_at
    BEFORE UPDATE ON products
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
`,
			managed: []string{"products_set_updated_at"},
			ignored: []string{"_vectorizer_src_trg_products"},
		},
		{
			// Two aggregates share a transition function, and only one is managed.
			name: "aggregates",
			setup: `
CREATE FUNCTION _concat_step(text, text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT CASE WHEN $1 IS NULL THEN $2 WHEN $2 IS NULL THEN $1 ELSE $1 || ',' || $2 END $$;

CREATE AGGREGATE group_concat(text) (
    SFUNC = _concat_step,
    STYPE = text
);

CREATE AGGREGATE "agg_debug_Concat (text)"(text) (
    SFUNC = _concat_step,
    STYPE = text
);
CREATE ROLE aggregate_reader;
REVOKE EXECUTE ON FUNCTION "agg_debug_Concat (text)"(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION "agg_debug_Concat (text)"(text) TO aggregate_reader;
`,
			config: `[ignore]
aggregates = ["agg_debug_*"]
`,
			desired: `
CREATE FUNCTION _concat_step(text, text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT CASE WHEN $1 IS NULL THEN $2 WHEN $2 IS NULL THEN $1 ELSE $1 || ',' || $2 END $$;

CREATE AGGREGATE group_concat(text) (
    SFUNC = _concat_step,
    STYPE = text
);
`,
			managed: []string{"CREATE AGGREGATE group_concat"},
			ignored: []string{"agg_debug_Concat"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newTargetDB(t)
			db.Exec(t, tt.setup)
			writeFile(t, "pgschema.toml", tt.config)
			writeFile(t, "schema.sql", tt.desired)

			dumped, err := db.cli(t, "dump")
			require.NoError(t, err)
			for _, name := range tt.managed {
				require.Contains(t, dumped, name)
			}
			for _, name := range tt.ignored {
				require.NotContains(t, dumped, name)
			}
			db.requireNoChanges(t, "public")
		})
	}
}

// TestIgnoreCrossSchemaForeignKey verifies that ignoring a schema (or a
// schema-qualified table) lets plan apply desired SQL that REFERENCES that
// table without a stub CREATE TABLE in the schema file (issue #548).
func TestIgnoreCrossSchemaForeignKey(t *testing.T) {
	db := newTargetDB(t)
	db.Exec(t, `
		CREATE SCHEMA auth;
		CREATE TABLE auth.users (
			id uuid PRIMARY KEY,
			raw_app_meta_data jsonb
		);
		CREATE TABLE profiles (
			id SERIAL PRIMARY KEY,
			auth_user_id uuid NOT NULL UNIQUE REFERENCES auth.users (id) ON DELETE CASCADE
		);
	`)
	writeFile(t, "schema.sql", `
CREATE TABLE profiles (
    id SERIAL PRIMARY KEY,
    auth_user_id uuid NOT NULL UNIQUE REFERENCES auth.users (id) ON DELETE CASCADE,
    display_name text
);
`)

	// Stubs are created in the shared plan database, not the target. Drop
	// leftover auth schema so this test and later tests are not polluted.
	sharedConn, _, _, _, _, _ := testutil.ConnectToPostgres(t, sharedEmbeddedPG)
	defer sharedConn.Close()
	_, err := sharedConn.Exec("DROP SCHEMA IF EXISTS auth CASCADE")
	require.NoError(t, err)
	defer sharedConn.Exec("DROP SCHEMA IF EXISTS auth CASCADE")

	_, err = db.tryPlan("public")
	require.ErrorContains(t, err, "auth", "without [ignore], REFERENCES auth.users must fail")

	for _, config := range []string{"schemas = [\"auth\"]", "tables = [\"auth.users\"]"} {
		writeFile(t, "pgschema.toml", "[ignore]\n"+config+"\n")
		output := sqlOf(db.plan(t, "public"))
		require.Contains(t, output, "display_name", config)
		require.NotContains(t, output, "DROP", config)
		require.NotContains(t, output, "CREATE TABLE", config)
	}
}
