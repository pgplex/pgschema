package cmd

import "testing"

// TestReplanAfterApply verifies that planning a schema file again right after
// applying it to an empty, non-public schema finds nothing to do.
func TestReplanAfterApply(t *testing.T) {
	db := newTargetDB(t)
	for _, tt := range []struct{ name, schema, sql string }{
		// Issues #449 and #445: a CHECK that casts to a type of the managed
		// schema was read back with the cast qualified.
		{name: "check_constraint_same_schema_type_cast", schema: "app449", sql: `
			CREATE TYPE item_status AS ENUM ('active', 'disabled');

			CREATE TABLE items (
				id integer PRIMARY KEY,
				status item_status NOT NULL,
				CONSTRAINT items_status_check CHECK (status <> 'disabled'::item_status)
			);
		`},
		// Issue #449: with a table named like the schema, profiles.id in a policy
		// is a column and not an object of the schema.
		{name: "policy_schema_name_equals_table_name", schema: "profiles", sql: `
			CREATE TABLE profiles (
				id uuid PRIMARY KEY,
				user_id uuid NOT NULL
			);

			CREATE TABLE profile_media (
				id uuid PRIMARY KEY,
				profile_id uuid NOT NULL REFERENCES profiles (id)
			);

			ALTER TABLE profile_media ENABLE ROW LEVEL SECURITY;

			CREATE POLICY "Users can read their own media" ON profile_media
				FOR SELECT
				USING (profile_id IN (SELECT id FROM profiles));
		`},
		// Issue #481: a trigger WHEN that casts to an enum of the managed schema
		// was read back with the cast qualified.
		{name: "trigger_when_same_schema_enum_cast", schema: "content", sql: `
			CREATE TYPE media_provider AS ENUM ('BUNNY_STREAM', 'OTHER');
			CREATE TYPE media_type AS ENUM ('VIDEO', 'IMAGE');

			CREATE TABLE media_items (
				id uuid PRIMARY KEY,
				post_id uuid,
				provider media_provider NOT NULL,
				type media_type NOT NULL,
				provider_payload jsonb NOT NULL DEFAULT '{}'::jsonb,
				storage_info jsonb NOT NULL DEFAULT '{}'::jsonb
			);

			CREATE FUNCTION update_post_media_flags()
			RETURNS trigger
			LANGUAGE plpgsql
			AS $$
			BEGIN
				RETURN COALESCE(NEW, OLD);
			END;
			$$;

			CREATE TRIGGER update_post_media_flags_on_bunny_metadata_update
				AFTER UPDATE OF provider_payload, storage_info ON media_items
				FOR EACH ROW
				WHEN (
					NEW.post_id IS NOT NULL
					AND NEW.provider = 'BUNNY_STREAM'::media_provider
					AND NEW.type = 'VIDEO'::media_type
					AND (
						OLD.provider_payload IS DISTINCT FROM NEW.provider_payload
						OR OLD.storage_info IS DISTINCT FROM NEW.storage_info
					)
				)
				EXECUTE FUNCTION update_post_media_flags();
		`},
		// Issue #526: all SET clauses of a function are kept, not only search_path.
		{name: "function_with_multiple_set_clauses", schema: "app526", sql: `
			CREATE FUNCTION proconfig_repro()
			RETURNS text
			LANGUAGE sql
			STABLE
			SET search_path = public
			SET TimeZone = 'UTC'
			AS $$ SELECT current_setting('TimeZone') $$;
		`},
		{name: "function_with_only_non_search_path_set", schema: "app526b", sql: `
			CREATE FUNCTION timeout_func()
			RETURNS text
			LANGUAGE sql
			SET statement_timeout = '30s'
			AS $$ SELECT 'ok' $$;
		`},
		{name: "function_with_no_set_clauses_is_unaffected", schema: "app526c", sql: `
			CREATE FUNCTION plain_func()
			RETURNS int
			LANGUAGE sql
			IMMUTABLE
			AS $$ SELECT 1 $$;
		`},
		{name: "function_with_search_path_only_still_works", schema: "app526d", sql: `
			CREATE FUNCTION search_path_only()
			RETURNS text
			LANGUAGE sql
			SET search_path = pg_catalog
			AS $$ SELECT 'ok' $$;
		`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db.Exec(t, "CREATE SCHEMA "+tt.schema)
			writeFile(t, "schema.sql", tt.sql)
			db.apply(t, tt.schema, db.plan(t, tt.schema))
			db.requireNoChanges(t, tt.schema)
		})
	}
}
