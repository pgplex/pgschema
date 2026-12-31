package apply

import (
	"testing"

	"github.com/pgplex/pgschema/internal/plan"
)

func TestQualifyDrops(t *testing.T) {
	// @ marks where the schema goes.
	for _, marked := range []string{
		`DROP INDEX IF EXISTS @item_a_idx;`,
		`DROP INDEX CONCURRENTLY IF EXISTS @item_a_idx;`,
		`DROP INDEX CONCURRENTLY @concurrently_built;`,
		`DROP SEQUENCE IF EXISTS @a_seq CASCADE;`,
		`DROP TABLE IF EXISTS @item CASCADE;`,
		`DROP VIEW IF EXISTS @v RESTRICT;`,
		`DROP MATERIALIZED VIEW @mv RESTRICT;`,
		`drop materialized  view if exists @"My View" restrict;`,
		`DROP TYPE IF EXISTS @status RESTRICT;`,
		`DROP DOMAIN IF EXISTS @"a.b" RESTRICT;`,
		`DROP FUNCTION IF EXISTS @items();`,
		`DROP FUNCTION IF EXISTS @add_item(item, integer);`,
		`DROP PROCEDURE IF EXISTS @"Add"(IN a public.citext);`,
		`DROP AGGREGATE IF EXISTS @collect(integer);`,
		`DROP TRIGGER IF EXISTS item_trg ON @item;`,
		`DROP TRIGGER IF EXISTS "a ON b" ON @"Item";`,
		`DROP POLICY IF EXISTS p ON @item;`,
		// A table called like the key words
		`DROP TABLE IF EXISTS @"if" CASCADE;`,
		`DROP VIEW @exists RESTRICT;`,

		// Already in a schema
		`DROP INDEX IF EXISTS other.item_a_idx;`,
		`DROP VIEW IF EXISTS "Other" . v RESTRICT;`,
		`DROP FUNCTION IF EXISTS other.items();`,
		`DROP TRIGGER IF EXISTS item_trg ON other.item;`,
		// Not a DROP of something in the schema
		`ALTER TABLE item DROP COLUMN a;`,
		`ALTER TABLE item DROP CONSTRAINT item_a_check;`,
		`CREATE INDEX item_a_idx ON item (a);`,
		`DROP ROLE app;`,
		`COMMENT ON INDEX item_a_idx IS 'DROP INDEX IF EXISTS x';`,
	} {
		sql, want := "", ""
		for _, r := range marked {
			if r == '@' {
				want += `"Tenant 1".`
				continue
			}
			sql += string(r)
			want += string(r)
		}
		groups := []plan.ExecutionGroup{{Steps: []plan.Step{{SQL: sql, Type: "table"}}}}
		if got := qualifyDrops(groups, "Tenant 1")[0].Steps[0].SQL; got != want {
			t.Errorf("qualifyDrops(%q)\n got: %s\nwant: %s", sql, got, want)
		}
		if got := qualifyDrops(groups, "public")[0].Steps[0].SQL; got != sql {
			t.Errorf("qualifyDrops(%q) for public\n got: %s", sql, got)
		}
		if groups[0].Steps[0].SQL != sql {
			t.Errorf("qualifyDrops(%q) changed the plan", sql)
		}
	}
}

// A step added to a plan by hand has no type. Its DROP may mean a temporary
// table of the same session, so it runs as written.
func TestQualifyDrops_HandAddedStep(t *testing.T) {
	const sql = `DROP TABLE stage;`
	groups := []plan.ExecutionGroup{{Steps: []plan.Step{
		{SQL: `CREATE TEMP TABLE stage AS SELECT 1 AS id;`},
		{SQL: sql},
		{SQL: sql, Type: "table", Operation: "drop", Path: "tenant.stage"},
	}}}
	steps := qualifyDrops(groups, "tenant")[0].Steps
	if steps[1].SQL != sql {
		t.Errorf("hand-added step changed: %s", steps[1].SQL)
	}
	if want := `DROP TABLE tenant.stage;`; steps[2].SQL != want {
		t.Errorf("planned step\n got: %s\nwant: %s", steps[2].SQL, want)
	}
}
