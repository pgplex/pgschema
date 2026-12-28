package dump

// Positive integration coverage for `dump --qualify-schema` type references (#493).
//
// Unlike the builder-level tests in internal/diff (which hand the builder a
// pre-qualified IR), this test drives the whole pipeline: pgdump SQL → embedded
// database → inspector → IR → dump. It proves the inspector now *preserves* the
// schema of same-schema user-defined type references for the four "Mechanism A"
// slices (column type, domain base type, composite attribute, aggregate state
// type), so --qualify-schema can emit them fully qualified — while the default
// (smart-qualification) dump keeps them bare.

import (
	"context"
	"strings"
	"testing"
)

const qualifySchemaSetupSQL = `
CREATE TYPE color AS ENUM ('r', 'g', 'b');
-- column type: same-schema enum (scalar and array)
-- column collation: same-schema collation, plus a pg_catalog one that must stay bare (#593)
CREATE COLLATION my_coll FROM "C";
CREATE TABLE swatch (
    id     integer PRIMARY KEY,
    shade  color,
    shades color[],
    label  text COLLATE my_coll,
    code   text COLLATE "C"
);
-- index collation: same-schema, plus a pg_catalog one that must stay bare
CREATE INDEX swatch_collate_idx ON swatch (code COLLATE my_coll, lower(label) COLLATE "C");
-- domain base type: same-schema enum (scalar and array)
CREATE DOMAIN color_domain AS color;
CREATE DOMAIN color_list AS color[];
-- composite attribute: same-schema enum (scalar and array, plus a built-in that must stay bare)
CREATE TYPE money_amount AS (
    amount   numeric,
    currency color,
    palette  color[]
);
-- aggregate state type: same-schema composite
CREATE TYPE acc AS (n integer);
CREATE FUNCTION acc_add(acc, integer) RETURNS acc
    LANGUAGE sql IMMUTABLE AS $$ SELECT ROW(($1).n + $2)::acc $$;
CREATE AGGREGATE mysum(integer) (SFUNC = acc_add, STYPE = acc);
`

func TestDumpCommand_QualifySchemaTypeReferences(t *testing.T) {
	conn, host, port, dbname, user, password := sharedPG.CreateDatabase(t)

	if _, err := conn.ExecContext(context.Background(), qualifySchemaSetupSQL); err != nil {
		t.Fatalf("Failed to set up schema: %v", err)
	}

	baseConfig := func(qualify bool) *DumpConfig {
		return &DumpConfig{
			Host:          host,
			Port:          port,
			DB:            dbname,
			User:          user,
			Password:      password,
			Schema:        "public",
			MultiFile:     false,
			File:          "",
			QualifySchema: qualify,
		}
	}

	// --qualify-schema: same-schema type references are fully qualified.
	qualified, err := ExecuteDump(baseConfig(true))
	if err != nil {
		t.Fatalf("qualified dump failed: %v", err)
	}
	for _, want := range []string{
		"shade public.color",                                        // column type
		"shades public.color[]",                                     // column type: same-schema array
		"label text COLLATE public.my_coll",                         // column collation: same-schema (#593)
		"code text COLLATE \"C\"",                                   // column collation: pg_catalog stays bare (#593)
		"(code COLLATE public.my_coll, lower(label) COLLATE \"C\")", // index collation
		"AS public.color;",                                          // domain base type: scalar (CREATE DOMAIN ... AS public.color)
		"AS public.color[]",                                         // domain base type: array (CREATE DOMAIN ... AS public.color[])
		"currency public.color",                                     // composite attribute: scalar
		"palette public.color[]",                                    // composite attribute: array
		"STYPE = public.acc",                                        // aggregate state type
	} {
		if !strings.Contains(qualified, want) {
			t.Errorf("qualified dump missing %q\n---\n%s", want, qualified)
		}
	}
	// Built-in types must never be schema-qualified.
	if strings.Contains(qualified, "pg_catalog.") {
		t.Errorf("qualified dump must not qualify built-in types with pg_catalog:\n%s", qualified)
	}
	if !strings.Contains(qualified, "amount numeric") {
		t.Errorf("qualified dump should keep built-in composite attr type bare (amount numeric):\n%s", qualified)
	}

	// Default (smart qualification): the same references stay bare.
	def, err := ExecuteDump(baseConfig(false))
	if err != nil {
		t.Fatalf("default dump failed: %v", err)
	}
	for _, want := range []string{
		"shade color",
		"shades color[]",
		"label text COLLATE my_coll",
		"(code COLLATE my_coll, lower(label) COLLATE \"C\")",
		"AS color;",  // domain base type: scalar
		"AS color[]", // domain base type: array
		"currency color",
		"palette color[]",
		"STYPE = acc",
	} {
		if !strings.Contains(def, want) {
			t.Errorf("default dump missing bare form %q\n---\n%s", want, def)
		}
	}
	if strings.Contains(def, "public.color") || strings.Contains(def, "public.acc") || strings.Contains(def, "public.my_coll") {
		t.Errorf("default dump must not qualify same-schema type references:\n%s", def)
	}
}
