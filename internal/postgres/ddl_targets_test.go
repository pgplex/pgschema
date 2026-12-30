package postgres

import (
	"strings"
	"testing"
)

// In each case @ marks where the temporary schema is named.
func TestQualifyDDLTargets(t *testing.T) {
	for name, marked := range map[string]string{
		"drop table":              `DROP TABLE @country; drop table if exists @"Country Code" cascade;`,
		"drop several":            `DROP TABLE IF EXISTS @a, @b, other.c, @"d.e" CASCADE; DROP VIEW @v, @w RESTRICT;`,
		"drop relations":          `DROP VIEW @v; DROP MATERIALIZED VIEW IF EXISTS @mv; DROP SEQUENCE @s; DROP FOREIGN TABLE @ft;`,
		"drop index":              `DROP INDEX @i; DROP INDEX CONCURRENTLY @i; DROP INDEX CONCURRENTLY IF EXISTS @i, @j;`,
		"drop routines":           `DROP FUNCTION @f; DROP FUNCTION IF EXISTS @f(integer, country), @g(), @h CASCADE; DROP PROCEDURE @p(text); DROP ROUTINE @r; DROP AGGREGATE @total(integer); DROP AGGREGATE @pct(ORDER BY numeric);`,
		"drop types":              `DROP TYPE @mood, @"Kind"; DROP DOMAIN IF EXISTS @short_code;`,
		"drop on a table":         `DROP TRIGGER audit ON @country; DROP TRIGGER IF EXISTS audit ON @country CASCADE; DROP POLICY p ON @country; DROP RULE IF EXISTS r ON @country;`,
		"drop other kinds":        `DROP STATISTICS @st; DROP COLLATION @c; DROP CONVERSION @c; DROP TEXT SEARCH CONFIGURATION @english2; DROP TEXT SEARCH DICTIONARY @d; DROP OPERATOR CLASS @oc USING btree; DROP OPERATOR FAMILY @of USING btree;`,
		"drop operator":           `DROP OPERATOR @=== (integer, integer); DROP OPERATOR IF EXISTS @<-> (point, point), @!~ (text, text), other.=== (text, text);`,
		"drop what has no schema": `DROP SCHEMA s; DROP EXTENSION citext; DROP ROLE r; DROP OWNED BY r; DROP EVENT TRIGGER e; DROP CAST (text AS integer); DROP PUBLICATION p; DROP SERVER s; DROP FOREIGN DATA WRAPPER w; DROP LANGUAGE l; DROP ACCESS METHOD m; DROP USER MAPPING FOR r SERVER s;`,

		"alter table":              `ALTER TABLE @country ADD COLUMN extra text; ALTER TABLE IF EXISTS ONLY @country DROP COLUMN name, ADD COLUMN "table" integer; ALTER TABLE ONLY (@country) ENABLE ROW LEVEL SECURITY; ALTER TABLE @country * RENAME TO nation;`,
		"alter references":         `ALTER TABLE @visit ADD CONSTRAINT visit_fkey FOREIGN KEY (code) REFERENCES country (code); ALTER TABLE @child INHERIT parent; ALTER SEQUENCE @s OWNED BY country.id; ALTER TABLE @t ALTER COLUMN c TYPE mood USING c::mood;`,
		"alter partitions":         `ALTER TABLE @event ATTACH PARTITION @event_2026 FOR VALUES FROM ('2026-01-01') TO ('2027-01-01'); ALTER TABLE ONLY @event DETACH PARTITION @event_2025 CONCURRENTLY; ALTER TABLE @event ATTACH PARTITION other.event_2024 DEFAULT; ALTER INDEX @event_idx ATTACH PARTITION @event_2026_idx;`,
		"alter relations":          `ALTER INDEX @i RENAME TO j; ALTER INDEX IF EXISTS @i SET (fillfactor = 70); ALTER SEQUENCE @s INCREMENT BY 5; ALTER VIEW @v SET (security_invoker = true); ALTER MATERIALIZED VIEW @mv RENAME TO mw;`,
		"alter routines":           `ALTER FUNCTION @f(integer) STABLE; ALTER FUNCTION @f SET search_path = pg_catalog; ALTER PROCEDURE @p() SECURITY DEFINER; ALTER ROUTINE @r(text) IMMUTABLE; ALTER AGGREGATE @total(integer) RENAME TO sum2;`,
		"alter types":              `ALTER TYPE @mood ADD VALUE 'sad'; ALTER TYPE @pair ADD ATTRIBUTE z integer; ALTER DOMAIN @short_code SET NOT NULL;`,
		"alter on a table":         `ALTER TRIGGER audit ON @country RENAME TO audit2; ALTER POLICY p ON @country TO app USING (true); ALTER RULE r ON @country RENAME TO r2;`,
		"alter in tablespace":      `ALTER TABLE ALL IN TABLESPACE a SET TABLESPACE b; ALTER INDEX ALL IN TABLESPACE a SET TABLESPACE b;`,
		"alter what has no schema": `ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO app; ALTER EXTENSION citext UPDATE; ALTER SYSTEM SET work_mem = '1MB'; ALTER EVENT TRIGGER e DISABLE; ALTER PUBLICATION p ADD TABLE country; ALTER LARGE OBJECT 1 OWNER TO app;`,

		"comment":                       `COMMENT ON TABLE @country IS 'x'; comment on view @v is null; COMMENT ON MATERIALIZED VIEW @mv IS 'x'; COMMENT ON INDEX @i IS 'x'; COMMENT ON SEQUENCE @s IS 'x'; COMMENT ON TYPE @mood IS 'x'; COMMENT ON DOMAIN @d IS 'x';`,
		"comment on routines":           `COMMENT ON FUNCTION @f(integer, text) IS 'x'; COMMENT ON PROCEDURE @p IS 'x'; COMMENT ON AGGREGATE @total(integer) IS 'x';`,
		"comment on column":             `COMMENT ON COLUMN @country.name IS 'x'; COMMENT ON COLUMN @"Country Code"."Code" IS 'x'; COMMENT ON COLUMN other.country.name IS 'x';`,
		"comment on a table's":          `COMMENT ON CONSTRAINT country_pkey ON @country IS 'x'; COMMENT ON CONSTRAINT c ON DOMAIN @short_code IS 'x'; COMMENT ON CONSTRAINT c ON @domain IS 'x'; COMMENT ON TRIGGER audit ON @country IS 'x'; COMMENT ON POLICY p ON @country IS 'x'; COMMENT ON RULE r ON @country IS 'x';`,
		"comment on what has no schema": `COMMENT ON EXTENSION citext IS 'x'; COMMENT ON ROLE app IS 'x'; COMMENT ON CAST (text AS integer) IS 'x'; COMMENT ON EVENT TRIGGER e IS 'x'; COMMENT ON LARGE OBJECT 1 IS 'x';`,
		"security label":                `SECURITY LABEL ON TABLE @country IS 'x'; SECURITY LABEL FOR selinux ON COLUMN @country.name IS 'x'; SECURITY LABEL ON FUNCTION @f(integer) IS 'x';`,

		"grant":                               `GRANT SELECT ON @country TO app; GRANT SELECT, UPDATE (name) ON TABLE @country, @city, other.region TO app, PUBLIC WITH GRANT OPTION; grant all on @"Country Code" to app;`,
		"revoke":                              `REVOKE ALL ON @country FROM app; REVOKE GRANT OPTION FOR SELECT ON TABLE @country FROM app CASCADE;`,
		"grant on kinds":                      `GRANT USAGE ON SEQUENCE @s, @t TO app; GRANT EXECUTE ON FUNCTION @f(integer, text), @g TO app; GRANT EXECUTE ON PROCEDURE @p() TO app; GRANT EXECUTE ON ROUTINE @r TO app; GRANT USAGE ON TYPE @mood TO app; GRANT USAGE ON DOMAIN @d TO app;`,
		"grant on a table called like a kind": `GRANT SELECT ON @sequence TO app; GRANT SELECT ON @type, @domain TO app; REVOKE SELECT ON @function FROM app; GRANT SELECT ON @language TO app;`,
		"grant in a schema":                   `GRANT SELECT ON ALL TABLES IN SCHEMA other TO app; REVOKE EXECUTE ON ALL FUNCTIONS IN SCHEMA other FROM PUBLIC;`,
		"grant on what has no schema":         `GRANT USAGE ON LANGUAGE plpgsql TO app; GRANT USAGE ON FOREIGN SERVER s TO app; GRANT CONNECT ON DATABASE d TO app; GRANT app TO member; GRANT SELECT ON LARGE OBJECT 1 TO app;`,

		"index":      `CREATE INDEX i ON @country (name); CREATE UNIQUE INDEX IF NOT EXISTS i ON ONLY @country USING btree (lower(name)) WHERE name IS NOT NULL; CREATE INDEX ON @country (code); CREATE INDEX CONCURRENTLY i ON @"Country Code" (code); CREATE INDEX i ON other.country (name);`,
		"trigger":    `CREATE TRIGGER t BEFORE INSERT OR UPDATE OF name ON @country FOR EACH ROW EXECUTE FUNCTION touch(); CREATE OR REPLACE TRIGGER t AFTER DELETE ON @country REFERENCING OLD TABLE AS gone EXECUTE FUNCTION f(); CREATE CONSTRAINT TRIGGER t AFTER INSERT ON @visit FROM country DEFERRABLE FOR EACH ROW EXECUTE FUNCTION f();`,
		"policy":     `CREATE POLICY p ON @country FOR SELECT TO app USING (true); CREATE POLICY q ON @country AS RESTRICTIVE USING (code IN (SELECT code FROM visit));`,
		"rule":       `CREATE RULE r AS ON DELETE TO @country DO INSTEAD NOTHING; CREATE OR REPLACE RULE r AS ON UPDATE TO @country WHERE old.code <> new.code DO ALSO NOTIFY country;`,
		"statistics": `CREATE STATISTICS st ON code, name FROM @country; CREATE STATISTICS IF NOT EXISTS st (dependencies) ON code, (extract(year FROM at)) FROM @event; CREATE STATISTICS ON code, name FROM @country;`,
		"refresh":    `REFRESH MATERIALIZED VIEW @mv; REFRESH MATERIALIZED VIEW CONCURRENTLY @mv WITH NO DATA;`,

		// What a CREATE makes goes to the first schema of the search path, and
		// what it reads may be anywhere on it.
		"other creates": `CREATE TABLE country (code text REFERENCES region (code)); CREATE TABLE IF NOT EXISTS event_2026 PARTITION OF event FOR VALUES IN (1); CREATE TABLE child () INHERITS (parent);
			CREATE OR REPLACE VIEW v AS SELECT * FROM country; CREATE FUNCTION index() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'; CREATE TYPE trigger AS (a integer); CREATE SEQUENCE s OWNED BY country.id;
			CREATE TABLE policy (id integer); CREATE DOMAIN rule AS text;`,
		"other statements":              `SELECT * FROM country; SET search_path = other; DO $$ BEGIN DROP TABLE country; END $$; SELECT setval('s', 10); ANALYZE country;`,
		"object called like a key word": `DROP TABLE @view; DROP TABLE @index, @"table"; ALTER TABLE @trigger ADD COLUMN policy integer; COMMENT ON TABLE @column IS 'x'; DROP VIEW @materialized; DROP TABLE @"only"; ALTER TABLE @if ADD COLUMN a integer;`,
		"text that reads like one": `COMMENT ON TABLE @country IS 'DROP TABLE country; ALTER TABLE country'; -- DROP TABLE country
			/* ALTER TABLE country DROP COLUMN name; */ SELECT $$DROP TABLE country$$, "DROP TABLE country" FROM x;`,
		"comments between the words":  "DROP /* a */ TABLE -- b\n IF /* c */ EXISTS @country; ALTER\n\tTABLE\n\t@country ADD COLUMN x text;",
		"function body is left alone": `CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$ BEGIN DROP TABLE country; ALTER TABLE country ADD COLUMN x text; END $$; DROP TABLE @country;`,
		"BEGIN ATOMIC body":           `CREATE FUNCTION f() RETURNS void LANGUAGE sql BEGIN ATOMIC SELECT 1; REFRESH MATERIALIZED VIEW mv; END; REFRESH MATERIALIZED VIEW @mv;`,
		"non-ASCII name":              `DROP TABLE @país; COMMENT ON COLUMN @país.código IS 'x';`,
		"no statement end":            `DROP TABLE @country`,
	} {
		t.Run(name, func(t *testing.T) {
			sql := strings.ReplaceAll(marked, "@", "")
			want := strings.ReplaceAll(marked, "@", `"pgschema_tmp_1".`)
			if got := qualifyDDLTargets(sql, "public", "pgschema_tmp_1"); got != want {
				t.Errorf("qualifyDDLTargets(%q)\n got: %s\nwant: %s", sql, got, want)
			}
		})
	}

	// A name with the managed schema that stripSchemaQualifications left
	// qualified names an object of the temporary schema.
	const sql = `DROP TABLE public /* x */ . country, "public" . city, b; COMMENT ON COLUMN PUBLIC -- x
		. country.name IS 'x'; DROP OPERATOR public.=== (integer, integer);`
	const want = `DROP TABLE "pgschema_tmp_1" /* x */ . country, "pgschema_tmp_1" . city, "pgschema_tmp_1".b; COMMENT ON COLUMN "pgschema_tmp_1" -- x
		. country.name IS 'x'; DROP OPERATOR "pgschema_tmp_1".=== (integer, integer);`
	if got := qualifyDDLTargets(sql, "public", "pgschema_tmp_1"); got != want {
		t.Errorf("managed schema left on a name\n got: %s\nwant: %s", got, want)
	}

	if got := qualifyDDLTargets(`DROP TABLE country;`, "public", ""); got != `DROP TABLE country;` {
		t.Errorf("without a temporary schema the SQL must stay as it is, got: %s", got)
	}
}
