package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTenantApplyLeavesPublicAlone applies a plan to a tenant schema while
// public holds objects of the same names. Apply runs the plan's unqualified
// statements with search_path "<tenant>, public", so a DROP of an object that
// an earlier statement of the plan already removed from the tenant would find
// public's object instead. Every case removes something that PostgreSQL drops
// along with something else: an index with its column, a sequence with its
// owner, a partition's index with its parent's, a view or routine with the
// table or view it is built on.
func TestTenantApplyLeavesPublicAlone(t *testing.T) {
	const item = `CREATE TABLE item (id int PRIMARY KEY, a int, b int);`
	const itemWithoutA = `CREATE TABLE item (id int PRIMARY KEY, b int);`
	const keep = `CREATE TABLE keep (id int);`
	cases := []struct{ name, objects, desired string }{
		// An index goes with any column it uses.
		{"index_on_dropped_column",
			item + `CREATE INDEX item_a_idx ON item (a);`,
			itemWithoutA},
		{"index_changed_on_dropped_column",
			item + `CREATE INDEX item_ab_idx ON item (a, b);`,
			itemWithoutA + `CREATE INDEX item_ab_idx ON item (b);`},
		{"commented_index_on_dropped_column",
			item + `CREATE INDEX item_ab_idx ON item (a, b); COMMENT ON INDEX item_ab_idx IS 'c';`,
			itemWithoutA},
		{"commented_index_changed_on_dropped_column",
			item + `CREATE INDEX item_ab_idx ON item (a, b); COMMENT ON INDEX item_ab_idx IS 'c';`,
			itemWithoutA + `CREATE INDEX item_ab_idx ON item (b);`},
		{"unique_index_on_dropped_column",
			item + `CREATE UNIQUE INDEX item_a_key ON item (a);`,
			itemWithoutA},
		{"expression_index_on_dropped_column",
			item + `CREATE INDEX item_expr_idx ON item ((a + 1));`,
			itemWithoutA},
		{"expression_index_changed_on_dropped_column",
			item + `CREATE INDEX item_expr_idx ON item ((a + b));`,
			itemWithoutA + `CREATE INDEX item_expr_idx ON item ((b + 1));`},
		{"partial_index_on_dropped_column",
			item + `CREATE INDEX item_b_idx ON item (b) WHERE a > 0;`,
			itemWithoutA},
		{"partial_index_changed_on_dropped_column",
			item + `CREATE INDEX item_b_idx ON item (b) WHERE a > 0;`,
			itemWithoutA + `CREATE INDEX item_b_idx ON item (b);`},
		{"covering_index_on_dropped_column",
			item + `CREATE INDEX item_b_idx ON item (b) INCLUDE (a);`,
			itemWithoutA},
		{"covering_index_changed_on_dropped_column",
			item + `CREATE INDEX item_b_idx ON item (b) INCLUDE (a);`,
			itemWithoutA + `CREATE INDEX item_b_idx ON item (b);`},
		{"quoted_column_index",
			`CREATE TABLE item (id int PRIMARY KEY, "Odd Col" int, b int); CREATE INDEX item_odd_idx ON item ("Odd Col", b);`,
			itemWithoutA + `CREATE INDEX item_odd_idx ON item (b);`},
		{"other_index_dropped_with_a_column",
			item + `CREATE INDEX item_b_idx ON item (b);`,
			itemWithoutA},
		{"other_index_changed_with_a_column",
			item + `CREATE INDEX item_b_idx ON item (b);`,
			itemWithoutA + `CREATE INDEX item_b_idx ON item (b DESC);`},
		{"index_on_retyped_column",
			item + `CREATE INDEX item_a_idx ON item (a);`,
			`CREATE TABLE item (id int PRIMARY KEY, a bigint, b int);`},
		{"index_on_recreated_generated_column",
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 1) STORED); CREATE INDEX item_g_idx ON item (g);`,
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 2) STORED);`},
		{"index_changed_on_recreated_generated_column",
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 1) STORED); CREATE INDEX item_g_idx ON item (g);`,
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 2) STORED); CREATE INDEX item_g_idx ON item (g, b);`},
		{"index_kept_on_recreated_generated_column",
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 1) STORED); CREATE INDEX item_g_idx ON item (g); COMMENT ON INDEX item_g_idx IS 'c';`,
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 2) STORED); CREATE INDEX item_g_idx ON item (g); COMMENT ON INDEX item_g_idx IS 'd';`},

		{"index_dropped_on_recreated_column",
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int); CREATE INDEX item_g_idx ON item (g);`,
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 1) STORED);`},
		{"index_changed_on_recreated_column",
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int); CREATE INDEX item_g_idx ON item (g);`,
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 1) STORED); CREATE INDEX item_g_idx ON item (g, b);`},
		{"index_kept_on_recreated_column",
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int); CREATE INDEX item_g_idx ON item (g); COMMENT ON INDEX item_g_idx IS 'c';`,
			`CREATE TABLE item (id int PRIMARY KEY, b int, g int GENERATED ALWAYS AS (b + 1) STORED); CREATE INDEX item_g_idx ON item (g); COMMENT ON INDEX item_g_idx IS 'd';`},
		{"index_on_column_an_inheritance_parent_drops",
			`CREATE TABLE a_par (id int, a int); CREATE TABLE z_chi (x int) INHERITS (a_par); CREATE INDEX z_chi_a ON z_chi (a); CREATE INDEX z_chi_ax ON z_chi (a, x);`,
			`CREATE TABLE a_par (id int); CREATE TABLE z_chi (x int) INHERITS (a_par); CREATE INDEX z_chi_ax ON z_chi (x);`},
		{"index_on_column_a_later_inheritance_parent_drops",
			`CREATE TABLE z_par (id int, a int); CREATE TABLE a_chi (x int) INHERITS (z_par); CREATE INDEX a_chi_a ON a_chi (a); CREATE INDEX a_chi_ax ON a_chi (a, x);`,
			`CREATE TABLE z_par (id int); CREATE TABLE a_chi (x int) INHERITS (z_par); CREATE INDEX a_chi_ax ON a_chi (x);`},
		{"index_on_column_an_inheritance_child_declared_too",
			`CREATE TABLE a_par (id int, a int); CREATE TABLE z_chi (a int, x int) INHERITS (a_par); CREATE INDEX z_chi_a ON z_chi (a);`,
			`CREATE TABLE a_par (id int); CREATE TABLE z_chi (x int) INHERITS (a_par);`},

		// So does a constraint.
		{"constraints_on_dropped_column",
			`CREATE TABLE other (id int PRIMARY KEY);
			 CREATE TABLE item (id int PRIMARY KEY, a int, b int, CONSTRAINT item_a_key UNIQUE (a), CONSTRAINT item_ab_check CHECK (a > b), CONSTRAINT item_a_fkey FOREIGN KEY (a) REFERENCES other (id));
			 COMMENT ON CONSTRAINT item_a_key ON item IS 'c';`,
			`CREATE TABLE other (id int PRIMARY KEY);` + itemWithoutA},
		{"primary_key_on_dropped_column",
			`CREATE TABLE item (id int, a int, b int, CONSTRAINT item_pkey PRIMARY KEY (id, a));`,
			`CREATE TABLE item (id int, b int);`},
		{"foreign_key_to_dropped_column",
			`CREATE TABLE item (id int PRIMARY KEY, a int UNIQUE, b int); CREATE TABLE child (id int, r int REFERENCES item (a));`,
			itemWithoutA + `CREATE TABLE child (id int, r int);`},
		{"unique_constraint_dropped",
			`CREATE TABLE item (id int, a int, CONSTRAINT item_a_key UNIQUE (a));`,
			`CREATE TABLE item (id int, a int);`},
		{"unique_constraint_becomes_index",
			`CREATE TABLE item (id int, a int, CONSTRAINT item_a_key UNIQUE (a));`,
			`CREATE TABLE item (id int, a int); CREATE UNIQUE INDEX item_a_key ON item (a);`},
		{"foreign_key_to_dropped_table",
			`CREATE TABLE a_ref (id int PRIMARY KEY); CREATE TABLE z_child (id int, r int REFERENCES a_ref (id));`,
			`CREATE TABLE z_child (id int, r int);`},

		// A sequence goes with the column or the table that owns it.
		{"owned_sequences_of_dropped_table",
			keep + `CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n; ALTER TABLE item ALTER COLUMN n SET DEFAULT nextval('a_seq'); CREATE SEQUENCE z_seq OWNED BY item.id;`,
			keep},
		{"owned_sequence_of_dropped_column",
			`CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n; ALTER TABLE item ALTER COLUMN n SET DEFAULT nextval('a_seq');`,
			`CREATE TABLE item (id int);`},
		{"owned_sequence_with_grant_and_comment",
			keep + `CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n; GRANT USAGE ON SEQUENCE a_seq TO tenant_leak_reader; COMMENT ON SEQUENCE a_seq IS 'c';`,
			keep},
		{"owned_sequence_of_dropped_column_with_grant_and_comment",
			`CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n; GRANT USAGE ON SEQUENCE a_seq TO tenant_leak_reader; COMMENT ON SEQUENCE a_seq IS 'c';`,
			`CREATE TABLE item (id int);`},
		{"owned_sequence_outlives_its_table",
			keep + `CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n;`,
			keep + `CREATE SEQUENCE a_seq;`},
		{"owned_sequence_outlives_its_column",
			`CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n;`,
			`CREATE TABLE item (id int); CREATE SEQUENCE a_seq;`},
		{"owned_sequence_changed_and_moved_from_dropped_table",
			keep + `CREATE TABLE item (id int, n int); CREATE SEQUENCE a_seq OWNED BY item.n;`,
			keep + `CREATE SEQUENCE a_seq INCREMENT 5 OWNED BY keep.id;`},
		{"serial_and_identity_of_dropped_table",
			keep + `CREATE TABLE item (id serial, n int GENERATED ALWAYS AS IDENTITY);`,
			keep},
		{"serial_and_identity_columns_dropped",
			`CREATE TABLE item (k int, id serial, n int GENERATED ALWAYS AS IDENTITY);`,
			`CREATE TABLE item (k int);`},
		{"unowned_sequence_of_dropped_table",
			keep + `CREATE SEQUENCE a_seq; CREATE TABLE item (id int DEFAULT nextval('a_seq'));`,
			keep},
		{"sequence_dropped_from_kept_default",
			`CREATE SEQUENCE a_seq; CREATE TABLE item (id int DEFAULT nextval('a_seq'));`,
			`CREATE TABLE item (id int);`},

		// A partition's index goes with the parent's.
		{"partitioned_index_dropped",
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1);`},
		{"partitioned_index_changed",
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k, id);`},
		{"partitioned_index_on_dropped_column",
			`CREATE TABLE pt (id int, k int, a int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_a ON pt (a);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1);`},
		{"sub_partitioned_index_dropped",
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1) PARTITION BY LIST (id); CREATE TABLE pt11 PARTITION OF pt1 FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1) PARTITION BY LIST (id); CREATE TABLE pt11 PARTITION OF pt1 FOR VALUES IN (1);`},
		{"partitioned_index_changed_under_the_same_names",
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k DESC);`},
		{"partitioned_index_dropped_after_its_partition",
			`CREATE TABLE z_pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE a_pt1 PARTITION OF z_pt FOR VALUES IN (1); CREATE INDEX z_pt_k ON z_pt (k);`,
			`CREATE TABLE z_pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE a_pt1 PARTITION OF z_pt FOR VALUES IN (1);`},
		{"partition_index_on_column_the_parent_drops",
			`CREATE TABLE pt (id int, k int, a int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt1_a ON pt1 (a); CREATE INDEX pt1_ak ON pt1 (a, k);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt1_ak ON pt1 (k);`},
		{"partition_index_on_column_a_later_parent_drops",
			`CREATE TABLE z_pt (id int, k int, a int) PARTITION BY LIST (k); CREATE TABLE a_pt1 PARTITION OF z_pt FOR VALUES IN (1); CREATE INDEX a_pt1_a ON a_pt1 (a); CREATE INDEX a_pt1_ai ON a_pt1 (a, id); CREATE INDEX z_pt_a ON z_pt (a);`,
			`CREATE TABLE z_pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE a_pt1 PARTITION OF z_pt FOR VALUES IN (1);`},
		{"partition_detached_and_column_dropped",
			`CREATE TABLE pt (id int, k int, a int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_a ON pt (a);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 (id int, k int);`},
		{"partition_dropped_with_its_own_index",
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k); CREATE INDEX pt1_id ON pt1 (id);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE INDEX pt_k ON pt (k);`},
		{"partitioned_table_dropped",
			keep + `CREATE TABLE a_pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE z_pt1 PARTITION OF a_pt FOR VALUES IN (1); CREATE INDEX a_pt_k ON a_pt (k); CREATE INDEX z_pt1_id ON z_pt1 (id);`,
			keep},
		{"partition_detached_and_index_dropped",
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 PARTITION OF pt FOR VALUES IN (1); CREATE INDEX pt_k ON pt (k);`,
			`CREATE TABLE pt (id int, k int) PARTITION BY LIST (k); CREATE TABLE pt1 (id int, k int);`},

		// Everything a dropped table carries, and what reads it.
		{"dropped_table_with_everything",
			keep + `CREATE TABLE item (id int PRIMARY KEY, a int, b int CHECK (b > 0));
			 CREATE INDEX item_a_idx ON item (a); COMMENT ON INDEX item_a_idx IS 'c'; COMMENT ON TABLE item IS 't'; COMMENT ON COLUMN item.a IS 'a';
			 CREATE FUNCTION trg() RETURNS trigger LANGUAGE plpgsql AS 'begin return new; end';
			 CREATE TRIGGER item_trg BEFORE INSERT ON item FOR EACH ROW EXECUTE FUNCTION trg();
			 ALTER TABLE item ENABLE ROW LEVEL SECURITY; CREATE POLICY item_pol ON item USING (a > 0);
			 GRANT SELECT ON item TO tenant_leak_reader; GRANT UPDATE (b) ON item TO tenant_leak_reader;`,
			keep},
		{"dropped_table_read_by_views",
			keep + `CREATE TABLE item (id int); CREATE VIEW item_v AS SELECT id FROM item; CREATE MATERIALIZED VIEW item_mv AS SELECT id FROM item_v; CREATE INDEX item_mv_id ON item_mv (id); COMMENT ON INDEX item_mv_id IS 'c';`,
			keep},
		{"dropped_table_typed_routines",
			keep + `CREATE TABLE item (id int);
			 CREATE FUNCTION item_id(item) RETURNS int LANGUAGE sql AS 'select $1.id';
			 CREATE FUNCTION items() RETURNS SETOF item LANGUAGE sql AS 'select * from item';
			 CREATE PROCEDURE touch(x item) LANGUAGE sql AS 'select 1';`,
			keep},
		{"dropped_table_typed_column",
			`CREATE TABLE item (id int); CREATE TABLE holder (id int, it item);`,
			`CREATE TABLE holder (id int);`},
		{"view_recreated_off_dropped_table",
			`CREATE TABLE keep (id int, x text); CREATE TABLE item (id int); CREATE VIEW v AS SELECT id FROM item; COMMENT ON VIEW v IS 'c';`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW v AS SELECT x FROM keep;`},
		{"view_replaced_off_dropped_table",
			`CREATE TABLE keep (id int, x text); CREATE TABLE item (id int); CREATE VIEW v AS SELECT id FROM item; COMMENT ON VIEW v IS 'c';`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW v AS SELECT id FROM keep; COMMENT ON VIEW v IS 'd';`},
		{"view_recreated_off_dropped_view",
			`CREATE TABLE keep (id int, x text); CREATE VIEW base AS SELECT id FROM keep; CREATE VIEW v AS SELECT id FROM base;`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW v AS SELECT x FROM keep;`},
		{"view_replaced_off_dropped_view",
			`CREATE TABLE keep (id int, x text); CREATE VIEW base AS SELECT id FROM keep; CREATE VIEW v AS SELECT id FROM base; COMMENT ON VIEW v IS 'c';`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW v AS SELECT id FROM keep;`},
		{"materialized_view_off_dropped_table",
			`CREATE TABLE keep (id int, x text); CREATE TABLE item (id int); CREATE MATERIALIZED VIEW mv AS SELECT id FROM item; CREATE INDEX mv_id ON mv (id);`,
			`CREATE TABLE keep (id int, x text); CREATE MATERIALIZED VIEW mv AS SELECT id FROM keep; CREATE INDEX mv_id ON mv (id);`},
		{"materialized_view_off_dropped_view",
			`CREATE TABLE keep (id int, x text); CREATE VIEW base AS SELECT id FROM keep; CREATE MATERIALIZED VIEW mv AS SELECT id FROM base; CREATE INDEX mv_id ON mv (id);`,
			`CREATE TABLE keep (id int, x text); CREATE MATERIALIZED VIEW mv AS SELECT id FROM keep; CREATE INDEX mv_id ON mv (id, id);`},
		{"function_retyped_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION items() RETURNS SETOF item LANGUAGE sql AS 'select null::int';`,
			keep + `CREATE FUNCTION items() RETURNS SETOF int LANGUAGE sql AS 'select null::int';`},
		{"function_retyped_off_dropped_view",
			keep + `CREATE VIEW base AS SELECT id FROM keep; CREATE FUNCTION items() RETURNS SETOF base LANGUAGE sql AS 'select null::int';`,
			keep + `CREATE FUNCTION items() RETURNS SETOF int LANGUAGE sql AS 'select null::int';`},
		{"trigger_function_dropped_with_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION trg() RETURNS trigger LANGUAGE plpgsql AS 'begin return new; end';
			 CREATE TRIGGER item_trg BEFORE INSERT ON item FOR EACH ROW EXECUTE FUNCTION trg(); COMMENT ON TRIGGER item_trg ON item IS 'c';`,
			keep},
		{"view_recreated_off_view_off_dropped_table",
			`CREATE TABLE keep (id int, x text); CREATE TABLE item (id int); CREATE VIEW mid AS SELECT id FROM item; CREATE VIEW v AS SELECT id FROM mid;`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW mid AS SELECT id FROM keep; CREATE VIEW v AS SELECT x FROM keep;`},
		{"materialized_view_off_view_off_dropped_view",
			`CREATE TABLE keep (id int, x text); CREATE VIEW base AS SELECT id FROM keep; CREATE VIEW mid AS SELECT id FROM base; CREATE MATERIALIZED VIEW mv AS SELECT id FROM mid; CREATE INDEX mv_id ON mv (id);`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW mid AS SELECT id FROM keep; CREATE MATERIALIZED VIEW mv AS SELECT id + 1 AS id FROM mid;`},
		{"function_with_grant_retyped_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION items() RETURNS SETOF item LANGUAGE sql AS 'select null::int'; GRANT EXECUTE ON FUNCTION items() TO tenant_leak_reader; COMMENT ON FUNCTION items() IS 'c';`,
			keep + `CREATE FUNCTION items() RETURNS SETOF int LANGUAGE sql AS 'select null::int'; COMMENT ON FUNCTION items() IS 'c';`},
		{"function_body_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION first_item() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT id FROM item LIMIT 1; END;`,
			keep + `CREATE FUNCTION first_item() RETURNS bigint LANGUAGE sql BEGIN ATOMIC SELECT id::bigint FROM keep LIMIT 1; END;`},
		{"view_replaced_off_dropped_view_read_by_new_view",
			`CREATE TABLE keep (id int, x text); CREATE VIEW base AS SELECT id FROM keep; CREATE VIEW mid AS SELECT id FROM base; GRANT SELECT ON mid TO tenant_leak_reader;`,
			`CREATE TABLE keep (id int, x text); CREATE VIEW mid AS SELECT id FROM keep; GRANT SELECT ON mid TO tenant_leak_reader; CREATE VIEW w AS SELECT id FROM mid;`},
		{"view_calling_function_retyped_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION items() RETURNS SETOF item LANGUAGE sql AS 'select null::int'; CREATE VIEW v AS SELECT count(*) AS n FROM items();`,
			keep + `CREATE FUNCTION items() RETURNS SETOF int LANGUAGE sql AS 'select null::int'; CREATE VIEW v AS SELECT count(*) AS n FROM items();`},
		{"function_calling_function_retyped_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION items() RETURNS SETOF item LANGUAGE sql AS 'select null::int'; CREATE FUNCTION n_items() RETURNS bigint LANGUAGE sql RETURN (SELECT count(*) FROM items());`,
			keep + `CREATE FUNCTION items() RETURNS SETOF int LANGUAGE sql AS 'select null::int'; CREATE FUNCTION n_items() RETURNS int LANGUAGE sql RETURN (SELECT count(*)::int FROM items());`},
		{"aggregate_restated_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE FUNCTION add_item(item, int) RETURNS item LANGUAGE sql AS 'select $1'; CREATE AGGREGATE collect(int) (SFUNC = add_item, STYPE = item);`,
			keep + `CREATE FUNCTION add_int(int, int) RETURNS int LANGUAGE sql AS 'select $1'; CREATE AGGREGATE collect(int) (SFUNC = add_int, STYPE = int);`},
		{"procedure_renamed_parameter_off_dropped_table",
			keep + `CREATE TABLE item (id int); CREATE PROCEDURE add_item(a int) LANGUAGE sql BEGIN ATOMIC INSERT INTO item VALUES (a); END;`,
			keep + `CREATE PROCEDURE add_item(b int) LANGUAGE sql BEGIN ATOMIC INSERT INTO keep VALUES (b); END;`},
		{"dropped_table_typed_column_with_index",
			keep + `CREATE TABLE item (id int); CREATE TABLE holder (id int, it item); CREATE INDEX holder_it ON holder (it); CREATE INDEX holder_id ON holder (id);`,
			keep + `CREATE TABLE holder (id int);`},
		{"dropped_table_typed_array_column_of_partitioned_table",
			keep + `CREATE TABLE item (id int); CREATE TABLE holder (id int, it item[]) PARTITION BY LIST (id); CREATE TABLE holder1 PARTITION OF holder FOR VALUES IN (1); CREATE INDEX holder1_it ON holder1 (it);`,
			keep + `CREATE TABLE holder (id int) PARTITION BY LIST (id); CREATE TABLE holder1 PARTITION OF holder FOR VALUES IN (1);`},
		{"dropped_inheritance_parent_and_child",
			keep + `CREATE TABLE a_par (id int); CREATE TABLE z_chi (x int) INHERITS (a_par); CREATE INDEX z_chi_x ON z_chi (x);`,
			keep},
		{"dropped_view_with_trigger",
			keep + `CREATE VIEW vw AS SELECT id FROM keep;
			 CREATE FUNCTION trg() RETURNS trigger LANGUAGE plpgsql AS 'begin return new; end';
			 CREATE TRIGGER vw_trg INSTEAD OF INSERT ON vw FOR EACH ROW EXECUTE FUNCTION trg();`,
			keep},
		{"dropped_view_chain",
			keep + `CREATE VIEW z_base AS SELECT id FROM keep; CREATE VIEW b_dep AS SELECT id FROM z_base; CREATE VIEW a_dep AS SELECT id FROM b_dep;`,
			keep},

		// A materialized view's indexes go with it when it is recreated.
		{"recreated_materialized_view_index_changed",
			`CREATE TABLE keep (id int, v int); CREATE MATERIALIZED VIEW mv AS SELECT id, v FROM keep; CREATE INDEX mv_id ON mv (id); COMMENT ON INDEX mv_id IS 'c';`,
			`CREATE TABLE keep (id int, v int); CREATE MATERIALIZED VIEW mv AS SELECT id, v + 1 AS v FROM keep; CREATE INDEX mv_id ON mv (id, v);`},
		{"recreated_materialized_view_index_dropped",
			`CREATE TABLE keep (id int, v int); CREATE MATERIALIZED VIEW mv AS SELECT id, v FROM keep; CREATE INDEX mv_id ON mv (id); COMMENT ON INDEX mv_id IS 'c';`,
			`CREATE TABLE keep (id int, v int); CREATE MATERIALIZED VIEW mv AS SELECT id, v + 1 AS v FROM keep;`},
		{"materialized_view_recreated_for_dropped_column",
			`CREATE TABLE keep (id int, v int); CREATE MATERIALIZED VIEW mv AS SELECT id, v FROM keep; CREATE INDEX mv_v ON mv (v);`,
			`CREATE TABLE keep (id int); CREATE MATERIALIZED VIEW mv AS SELECT id FROM keep;`},
		{"retyped_column_under_views",
			`CREATE TABLE item (id int, b int); CREATE VIEW a_v AS SELECT id, b FROM item; CREATE VIEW b_v AS SELECT b FROM a_v; CREATE MATERIALIZED VIEW c_mv AS SELECT b FROM b_v; CREATE INDEX c_mv_b ON c_mv (b);`,
			`CREATE TABLE item (id int, b bigint); CREATE VIEW a_v AS SELECT id, b FROM item; CREATE VIEW b_v AS SELECT b FROM a_v; CREATE MATERIALIZED VIEW c_mv AS SELECT b FROM b_v; CREATE INDEX c_mv_b ON c_mv (b);`},
	}

	// These plans do not apply to public either: a statement comes after the
	// one that already removed its object, or before the one it needs. Here
	// they only have to leave public as it was.
	failsInAnySchema := map[string]bool{
		"partitioned_index_changed_under_the_same_names":        true,
		"partitioned_index_dropped_after_its_partition":         true,
		"dropped_table_typed_column":                            true,
		"materialized_view_off_dropped_view":                    true,
		"materialized_view_off_view_off_dropped_view":           true,
		"view_replaced_off_dropped_view_read_by_new_view":       true,
		"aggregate_restated_off_dropped_table":                  true,
		"dropped_table_typed_column_with_index":                 true,
		"dropped_table_typed_array_column_of_partitioned_table": true,
	}

	// What public holds, as pgschema dumps it and as the catalogs list it.
	snapshot := func(t *testing.T, db *targetDB) string {
		dump, err := db.cli(t, "dump", "--schema", "public")
		require.NoError(t, err)
		var catalog string
		require.NoError(t, db.Conn.QueryRow(`
WITH rel AS (SELECT oid, relname, relkind, relacl FROM pg_class WHERE relnamespace = 'public'::regnamespace)
SELECT coalesce(string_agg(x, E'\n' ORDER BY x), '') FROM (
  SELECT 'rel ' || relkind::text || ' ' || relname || ' ' || coalesce(relacl::text, '') AS x FROM rel
  UNION ALL SELECT 'idx ' || pg_get_indexdef(indexrelid) FROM pg_index WHERE indrelid IN (SELECT oid FROM rel)
  UNION ALL SELECT 'trg ' || tgname || ' on ' || tgrelid::regclass FROM pg_trigger WHERE NOT tgisinternal AND tgrelid IN (SELECT oid FROM rel)
  UNION ALL SELECT 'pol ' || polname || ' on ' || polrelid::regclass FROM pg_policy WHERE polrelid IN (SELECT oid FROM rel)
  UNION ALL SELECT 'def ' || adrelid::regclass || '.' || adnum || ' ' || pg_get_expr(adbin, adrelid) FROM pg_attrdef WHERE adrelid IN (SELECT oid FROM rel)
  UNION ALL SELECT 'con ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = 'public'::regnamespace
  UNION ALL SELECT 'typ ' || typname FROM pg_type WHERE typnamespace = 'public'::regnamespace
  UNION ALL SELECT 'fn ' || oid::regprocedure || ' ' || coalesce(proacl::text, '') FROM pg_proc WHERE pronamespace = 'public'::regnamespace
  UNION ALL SELECT 'col ' || attrelid::regclass || '.' || attname || ' ' || coalesce(attacl::text, '') FROM pg_attribute WHERE attnum > 0 AND NOT attisdropped AND attrelid IN (SELECT oid FROM rel)
  UNION ALL SELECT 'cmt ' || classoid::regclass || ' ' || objoid || '.' || objsubid || ' ' || description FROM pg_description
    WHERE (classoid = 'pg_class'::regclass AND objoid IN (SELECT oid FROM rel))
       OR (classoid = 'pg_constraint'::regclass AND objoid IN (SELECT oid FROM pg_constraint WHERE connamespace = 'public'::regnamespace))
  UNION ALL SELECT 'own ' || objid::regclass || ' by ' || refobjid::regclass || '.' || refobjsubid FROM pg_depend
    WHERE classid = 'pg_class'::regclass AND deptype IN ('a', 'i') AND objid IN (SELECT oid FROM rel WHERE relkind = 'S')
) s`).Scan(&catalog))
		return dump + "\n" + catalog
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newTargetDB(t)
			db.Exec(t, "CREATE ROLE tenant_leak_reader")
			db.Exec(t, "SET search_path TO public; "+tc.objects+"; RESET search_path")
			db.Exec(t, "CREATE SCHEMA tenant; SET search_path TO tenant; "+tc.objects+"; RESET search_path")
			before := snapshot(t, db)

			writeFile(t, "schema.sql", tc.desired)
			p := db.plan(t, "tenant")
			require.True(t, p.HasAnyChanges())
			err := db.tryApply("tenant", p)

			require.Equal(t, before, snapshot(t, db), "apply to tenant changed public; plan:\n%s", sqlOf(p))
			if failsInAnySchema[tc.name] {
				return
			}
			require.NoError(t, err, "plan:\n%s", sqlOf(p))
			db.requireNoChanges(t, "tenant")
		})
	}
}
