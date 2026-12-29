package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/cmd/dump"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/stretchr/testify/require"
)

func TestMovedSavedPlan(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	const old = `
CREATE TYPE status AS ENUM ('active','closed');
CREATE DOMAIN positive AS int CONSTRAINT valid_score CHECK (VALUE > 0);
CREATE SEQUENCE tickets START 20;
CREATE TABLE users (
 id int DEFAULT nextval('tickets') CONSTRAINT users_pk PRIMARY KEY,
 email text CONSTRAINT has_email CHECK (length(email) > 0),
 state status DEFAULT 'active', score positive);
CREATE INDEX users_idx ON users(lower(email)) WHERE email IS NOT NULL;
CREATE TABLE links (uid int CONSTRAINT links_user REFERENCES users(id));
CREATE VIEW active_users AS SELECT email AS address FROM users WHERE state = 'active';
CREATE MATERIALIZED VIEW directory AS SELECT address FROM active_users;
CREATE UNIQUE INDEX directory_idx ON directory(address);
CREATE FUNCTION noop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER capture BEFORE UPDATE OF email ON users FOR EACH ROW EXECUTE FUNCTION noop();
CREATE POLICY allowed ON users USING (email IS NOT NULL);
COMMENT ON COLUMN users.email IS 'email stays in this string';`
	db.Exec(t, old+`
 INSERT INTO users(email,score) VALUES ('alice',3);
 INSERT INTO links VALUES(20);
 REFRESH MATERIALIZED VIEW directory;`)
	// The target contains data that would be lost on a drop and recreate.
	oid := db.Count(t, "SELECT 'users'::regclass::oid")
	viewOID := db.Count(t, "SELECT 'directory'::regclass::oid")
	const declarations = `
-- pgschema:moved column users.email -> accounts.login
-- pgschema:moved constraint accounts.users_pk -> accounts_pk
-- pgschema:moved constraint users.has_email -> has_login
-- pgschema:moved trigger users.capture -> log_change
-- pgschema:moved policy users.allowed -> permitted
-- pgschema:moved table users -> accounts
-- pgschema:moved view active_users -> active_accounts
-- pgschema:moved materialized view directory -> address_book
-- pgschema:moved sequence tickets -> numbers
-- pgschema:moved type status -> account_status
-- pgschema:moved domain positive -> score_type
-- pgschema:moved index users_idx -> accounts_idx
-- pgschema:moved index directory_idx -> book_idx
`
	desired := strings.NewReplacer(
		"active_users", "active_accounts",
		"users_pk", "accounts_pk",
		"users_idx", "accounts_idx",
		"users", "accounts",
		"directory_idx", "book_idx",
		"directory", "address_book",
		"tickets", "numbers",
		"status", "account_status",
		"positive", "score_type",
		"has_email", "has_login",
		"email stays", "email stays", // leave the literal in COMMENT alone
		"email", "login",
		"allowed", "permitted",
		"capture", "log_change",
	).Replace(old)
	file := writeSchemaFile(t, "\\i moves.sql\n"+desired)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(file), "moves.sql"), []byte(declarations), 0600))
	p := planFile(t, db, "public", file)
	require.Equal(t, oid, db.Count(t, "SELECT 'users'::regclass::oid"))
	sql := p.ToSQL(plan.SQLFormatRaw)
	require.NotContains(t, sql, "DROP ")
	require.NotContains(t, sql, "CREATE ")
	require.Equal(t, 13, strings.Count(sql, " RENAME "), sql)
	require.NotContains(t, p.HumanColored(false), "concurrent rebuild")
	require.Len(t, p.Groups, 1)
	data, err := p.ToJSON()
	require.NoError(t, err)
	loaded, err := plan.FromJSON([]byte(data))
	require.NoError(t, err)
	require.Equal(t, p.HumanColored(false), loaded.HumanColored(false))
	requireContainsAll(t, loaded.HumanColored(false), "users (rename to accounts)", "email (rename to login)", "directory (rename to address_book)", "tickets (rename to numbers)")
	require.NoError(t, applyPlanTo(db, loaded), sql)
	require.Equal(t, oid, db.Count(t, "SELECT 'accounts'::regclass::oid"))
	require.Equal(t, viewOID, db.Count(t, "SELECT 'address_book'::regclass::oid"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM accounts JOIN links ON accounts.id=links.uid WHERE login='alice' AND score=3"))
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM address_book WHERE address='alice'"))
	require.Equal(t, 21, db.Count(t, "SELECT nextval('numbers')"))
	dumped, err := dump.ExecuteDump(&dump.DumpConfig{Host: db.Host, Port: db.Port, DB: db.Name, User: db.User, Password: db.Password, Schema: "public"})
	require.NoError(t, err)
	require.NotContains(t, dumped, "pgschema:moved")
	require.Contains(t, dumped, "email stays in this string")
	require.Contains(t, dumped, "accounts")
	again := planFile(t, db, "public", file)
	require.False(t, again.HasAnyChanges(), again.ToSQL(plan.SQLFormatRaw))
}

func TestMovedChain(t *testing.T) {
	for _, source := range []string{"", "original", "middle", "final"} {
		t.Run("from_"+source, func(t *testing.T) {
			db := sharedTarget.NewDatabase(t)
			if source != "" {
				db.Exec(t, "CREATE TABLE "+source+" (id int); INSERT INTO "+source+" VALUES (42)")
			}
			file := writeSchemaFile(t, `
-- pgschema:moved table middle -> final
-- pgschema:moved table original -> middle
CREATE TABLE final (id int, note text);`)
			p := planFile(t, db, "public", file)
			require.NoError(t, applyPlanTo(db, p))
			if source != "" {
				require.Equal(t, 42, db.Count(t, "SELECT id FROM final"))
			}
			require.False(t, planFile(t, db, "public", file).HasAnyChanges())
		})
	}
}

func TestMovedDependentNames(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, `CREATE TABLE users (id serial PRIMARY KEY, name text);
 INSERT INTO users(name) VALUES ('one');`)
	file := writeSchemaFile(t, `
-- pgschema:moved sequence users_id_seq -> accounts_id_seq
-- pgschema:moved constraint users.users_pkey -> accounts_pkey
-- pgschema:moved table users -> accounts
CREATE TABLE accounts (id serial PRIMARY KEY, name text);
`)
	p := planFile(t, db, "public", file)
	sql := p.ToSQL(plan.SQLFormatRaw)
	require.Equal(t, 3, strings.Count(sql, " RENAME "), sql)
	require.NotContains(t, sql, "DROP")
	require.NoError(t, applyPlanTo(db, p))
	require.Equal(t, 2, db.Count(t, "INSERT INTO accounts(name) VALUES('two') RETURNING id"))
	require.False(t, planFile(t, db, "public", file).HasAnyChanges())
}

func TestMovedRejectsStalePlan(t *testing.T) {
	db := sharedTarget.NewDatabase(t)
	db.Exec(t, "CREATE TABLE accounts (name text); INSERT INTO accounts VALUES ('one')")
	file := writeSchemaFile(t, `-- pgschema:moved column accounts.name -> label
CREATE TABLE accounts (label text);`)
	p := planFile(t, db, "public", file)
	db.Exec(t, "ALTER TABLE accounts ADD COLUMN other integer")
	require.ErrorContains(t, applyPlanTo(db, p), "fingerprint mismatch")
	require.Equal(t, 1, db.Count(t, "SELECT count(*) FROM accounts WHERE name='one'"))
}
