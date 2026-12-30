package plan

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

// planDatabaseApp is an application that already lives in the public schema of
// the plan database, as it does when --plan-host names a development copy.
const planDatabaseApp = `
CREATE TABLE country (code text PRIMARY KEY, name text);
CREATE INDEX country_name_idx ON country (name);
CREATE VIEW country_names AS SELECT name FROM country;
CREATE MATERIALIZED VIEW country_count AS SELECT count(*) AS n FROM country WITH NO DATA;
CREATE FUNCTION country_total() RETURNS bigint LANGUAGE sql AS 'SELECT 1::bigint';
CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
CREATE TRIGGER country_audit BEFORE UPDATE ON country FOR EACH ROW EXECUTE FUNCTION touch();
CREATE TYPE mood AS ENUM ('ok');
CREATE DOMAIN short_code AS text CHECK (length(VALUE) < 4);
CREATE SEQUENCE ticket_seq;
CREATE TABLE event_2026 (id integer, at date);
INSERT INTO country VALUES ('AU', 'Australia');
`

// publicSnapshot describes everything in the public schema that a statement
// of a schema file could change.
func publicSnapshot(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var snapshot string
	require.NoError(t, conn.QueryRow(`
SELECT coalesce(string_agg(line, E'\n' ORDER BY line), '') FROM (
  SELECT format('relation %s %s populated=%s acl=%s comment=%s', c.relname, c.relkind, c.relispopulated, c.relacl,
                obj_description(c.oid, 'pg_class')) AS line
    FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('column %s.%s %s default=%s comment=%s', c.relname, a.attname, format_type(a.atttypid, a.atttypmod),
                pg_get_expr(d.adbin, d.adrelid), col_description(a.attrelid, a.attnum))
    FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
    LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
   WHERE c.relnamespace = 'public'::regnamespace AND a.attnum > 0 AND NOT a.attisdropped
  UNION ALL
  SELECT format('index %s', pg_get_indexdef(i.indexrelid))
    FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid WHERE c.relnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('routine %s %s acl=%s comment=%s', p.oid::regprocedure, p.provolatile, p.proacl, obj_description(p.oid, 'pg_proc'))
    FROM pg_proc p WHERE p.pronamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('type %s acl=%s comment=%s labels=%s', y.typname, y.typacl, obj_description(y.oid, 'pg_type'),
                (SELECT string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder) FROM pg_enum e WHERE e.enumtypid = y.oid))
    FROM pg_type y WHERE y.typnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('constraint %s on %s%s: %s comment=%s', o.conname, o.conrelid::regclass, o.contypid::regtype,
                pg_get_constraintdef(o.oid), obj_description(o.oid, 'pg_constraint'))
    FROM pg_constraint o WHERE o.connamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('trigger %s on %s', g.tgname, c.relname)
    FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid
   WHERE c.relnamespace = 'public'::regnamespace AND NOT g.tgisinternal
  UNION ALL
  SELECT format('policy %s on %s', p.polname, c.relname)
    FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid WHERE c.relnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('rule %s on %s', r.rulename, c.relname)
    FROM pg_rewrite r JOIN pg_class c ON c.oid = r.ev_class
   WHERE c.relnamespace = 'public'::regnamespace AND r.rulename <> '_RETURN'
  UNION ALL
  SELECT format('statistics %s', s.stxname) FROM pg_statistic_ext s
    JOIN pg_class c ON c.oid = s.stxrelid WHERE c.relnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('partition %s of %s', i.inhrelid::regclass, i.inhparent::regclass)
    FROM pg_inherits i JOIN pg_class c ON c.oid IN (i.inhrelid, i.inhparent) WHERE c.relnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('sequence %s increment=%s', c.relname, s.seqincrement)
    FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid WHERE c.relnamespace = 'public'::regnamespace
  UNION ALL
  SELECT format('rows of country: %s', (SELECT string_agg(code, ',' ORDER BY code) FROM public.country))
) lines`).Scan(&snapshot))
	return snapshot
}

// A statement of a schema file that names an object without its schema means
// one of the desired state. On an external plan database the search path goes
// on to public after the temporary schema, so a statement about an object the
// temporary schema lacks, or does not have yet, must not find one there.
func TestPlan_DDLStaysInTemporarySchema(t *testing.T) {
	const city = `CREATE TABLE city (id integer PRIMARY KEY); `
	const missing = "does not exist"
	for _, tc := range []struct {
		name, schema, desired, wantErr string
	}{
		{name: "drop if exists before the table", desired: `DROP TABLE IF EXISTS country; ` + countryTable},
		{name: "drop table", desired: city + `DROP TABLE country;`, wantErr: missing},
		{name: "drop with the schema", desired: city + `DROP TABLE public.country;`, wantErr: missing},
		{name: "drop several", desired: city + `DROP TABLE IF EXISTS city, country CASCADE;`},
		{name: "drop view", desired: city + `DROP VIEW country_names;`, wantErr: missing},
		{name: "drop materialized view", desired: city + `DROP MATERIALIZED VIEW IF EXISTS country_count;`},
		{name: "drop index", desired: city + `DROP INDEX country_name_idx;`, wantErr: missing},
		{name: "drop function", desired: city + `DROP FUNCTION country_total();`, wantErr: missing},
		{name: "drop type", desired: city + `DROP TYPE mood;`, wantErr: missing},
		{name: "drop domain", desired: city + `DROP DOMAIN short_code;`, wantErr: missing},
		{name: "drop sequence", desired: city + `DROP SEQUENCE ticket_seq;`, wantErr: missing},
		{name: "drop trigger", desired: city + `DROP TRIGGER country_audit ON country;`, wantErr: missing},
		{name: "alter before the table", desired: `ALTER TABLE country ADD COLUMN extra text; ` + countryTable, wantErr: missing},
		{name: "alter if exists", desired: city + `ALTER TABLE IF EXISTS ONLY country ADD COLUMN extra text;`},
		{name: "rename", desired: city + `ALTER TABLE country RENAME TO nation;`, wantErr: missing},
		{name: "alter function", desired: city + `ALTER FUNCTION country_total() STABLE;`, wantErr: missing},
		{name: "alter type", desired: city + `ALTER TYPE mood ADD VALUE 'sad';`, wantErr: missing},
		{name: "alter sequence", desired: city + `ALTER SEQUENCE ticket_seq INCREMENT BY 5;`, wantErr: missing},
		{name: "alter index", desired: city + `ALTER INDEX country_name_idx RENAME TO country_by_name;`, wantErr: missing},
		{name: "attach partition", desired: `CREATE TABLE event (id integer, at date) PARTITION BY RANGE (at);
			ALTER TABLE event ATTACH PARTITION event_2026 FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');`, wantErr: missing},
		{name: "comment on table", desired: city + `COMMENT ON TABLE country IS 'changed';`, wantErr: missing},
		{name: "comment on column", desired: city + `COMMENT ON COLUMN country.name IS 'changed';`, wantErr: missing},
		{name: "comment on function", desired: city + `COMMENT ON FUNCTION country_total() IS 'changed';`, wantErr: missing},
		{name: "comment on constraint", desired: city + `COMMENT ON CONSTRAINT country_pkey ON country IS 'changed';`, wantErr: missing},
		{name: "index before the table", desired: `CREATE INDEX country_code_idx ON country (code); ` + countryTable, wantErr: missing},
		{name: "unique index", desired: city + `CREATE UNIQUE INDEX IF NOT EXISTS country_code_idx ON ONLY country (code);`, wantErr: missing},
		{name: "trigger", desired: city + `CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
			CREATE TRIGGER country_touch BEFORE INSERT OR UPDATE OF name ON country FOR EACH ROW EXECUTE FUNCTION touch();`, wantErr: missing},
		{name: "policy", desired: city + `CREATE POLICY country_all ON country USING (true);`, wantErr: missing},
		{name: "rule", desired: city + `CREATE RULE country_quiet AS ON DELETE TO country DO INSTEAD NOTHING;`, wantErr: missing},
		{name: "statistics", desired: city + `CREATE STATISTICS country_stats ON code, name FROM country;`, wantErr: missing},
		{name: "grant", desired: city + `GRANT SELECT ON country TO PUBLIC;`, wantErr: missing},
		{name: "grant on several", desired: city + `GRANT SELECT, UPDATE (id) ON TABLE city, country TO PUBLIC;`, wantErr: missing},
		{name: "grant on all tables", desired: city + `GRANT SELECT ON ALL TABLES IN SCHEMA public TO PUBLIC;`},
		{name: "grant on type", desired: city + `GRANT USAGE ON TYPE mood TO PUBLIC;`, wantErr: missing},
		{name: "revoke on function", desired: city + `REVOKE EXECUTE ON FUNCTION country_total() FROM PUBLIC;`, wantErr: missing},
		{name: "refresh", desired: city + `REFRESH MATERIALIZED VIEW country_count;`, wantErr: missing},
		{name: "another schema", schema: "tenant", desired: `DROP TABLE IF EXISTS country; ` + countryTable},
		{name: "another schema, comment", schema: "tenant", desired: city + `COMMENT ON TABLE country IS 'changed';`, wantErr: missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := tc.schema
			if schema == "" {
				schema = "public"
			}
			config := dataPlanConfig(t, schema, "", tc.desired, "")
			planDB := usePlanDatabase(t, config)
			_, err := planDB.Exec(planDatabaseApp)
			require.NoError(t, err)
			before := publicSnapshot(t, planDB)

			_, err = generateDataPlan(t, config)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
				require.ErrorContains(t, err, "the schema files do not create this object")
			}
			require.Equal(t, before, publicSnapshot(t, planDB), "the plan changed the public schema of the plan database")
		})
	}
}
