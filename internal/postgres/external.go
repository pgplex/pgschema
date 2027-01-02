// Package postgres provides external PostgreSQL database functionality for desired state management.
package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pgplex/pgschema/cmd/util"
)

// ExternalDatabase manages an external PostgreSQL database for desired state validation.
// It creates temporary schemas with timestamp suffixes to avoid conflicts.
type ExternalDatabase struct {
	db                 *sql.DB
	connection         util.ConnectionConfig
	tempSchema         string   // Temporary schema name with timestamp suffix
	targetMajorVersion int      // Expected major version (from target database)
	stubRoles          []string // Roles created for the ones the desired state references (issues #450, #553)
	// targetExtensions is ExternalDatabaseConfig.TargetExtensions, kept for
	// ApplySchema: getExtensionSchemas(ed.db) only sees what's installed on
	// the plan database, so without cross-checking against what's actually
	// on the target, an extension installed only on the plan side (e.g. for
	// local testing convenience) would let a bare type reference resolve
	// during planning that the real target could never resolve at apply
	// time - plan succeeds, apply fails (PR #608 review feedback).
	targetExtensions map[string]string
}

// ExternalDatabaseConfig holds configuration for connecting to an external database
type ExternalDatabaseConfig struct {
	Host     string
	Port     int
	Database string
	Username string
	Password string
	SSLMode  string
	// Connection replaces the legacy flat connection fields.
	Connection         *util.ConnectionConfig
	TargetMajorVersion int // Expected major version to match
	// TargetExtensions maps extension name to its installation schema on the
	// target database. Optional: when populated (typically from querying the
	// target database), NewExternalDatabase validates that extensions installed
	// on both databases live in the same schema on each side; when empty or nil,
	// the validation is skipped. Without it, extension-owned types (e.g.
	// pgvector's vector) installed in different schemas resolve to different
	// schema-qualified names and the generated plan is silently wrong (issue #518).
	TargetExtensions map[string]string
}

// NewExternalDatabase creates a new external database connection for desired state validation.
// It validates the connection, checks version compatibility, and generates a temporary schema name.
func NewExternalDatabase(config *ExternalDatabaseConfig) (*ExternalDatabase, error) {
	// An external plan database is not limited to the versions with embedded
	// binaries, so only the oldest supported version is checked. The plan
	// database must still match the target's major version (below).
	if err := checkMinSupportedVersion(config.TargetMajorVersion); err != nil {
		return nil, err
	}

	// Build connection config
	var connConfig util.ConnectionConfig
	if config.Connection != nil {
		connConfig = *config.Connection
	} else {
		connConfig = util.ConnectionConfig{
			Host:     config.Host,
			Port:     config.Port,
			Database: config.Database,
			User:     config.Username,
			Password: config.Password,
			SSLMode:  config.SSLMode,
		}
	}

	// Connect to database
	db, err := util.Connect(&connConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to external database: %w", err)
	}

	// Detect version and validate compatibility
	majorVersion, err := detectMajorVersion(db)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to detect PostgreSQL version: %w", err)
	}

	// Validate version compatibility (require exact major version match)
	if majorVersion != config.TargetMajorVersion {
		db.Close()
		return nil, fmt.Errorf(
			"version mismatch: plan database is PostgreSQL %d, but target database is PostgreSQL %d (exact major version match required)",
			majorVersion, config.TargetMajorVersion,
		)
	}

	// Validate that extensions installed on both databases live in the same schema
	if err := validateExtensionSchemas(db, config.TargetExtensions); err != nil {
		db.Close()
		return nil, err
	}

	// Generate temporary schema name with unique timestamp
	tempSchema := GenerateTempSchemaName()

	return &ExternalDatabase{
		db:                 db,
		connection:         connConfig,
		tempSchema:         tempSchema,
		targetMajorVersion: config.TargetMajorVersion,
		targetExtensions:   config.TargetExtensions,
	}, nil
}

// GetConnectionDetails returns all connection details needed to connect to the external database
func (ed *ExternalDatabase) GetConnectionDetails() (host string, port int, database, username, password string) {
	c := ed.connection
	return c.Host, c.Port, c.Database, c.User, c.Password
}

// ConnectionConfig returns a copy for inspecting the same external database.
func (ed *ExternalDatabase) ConnectionConfig() util.ConnectionConfig {
	return ed.connection
}

// GetSchemaName returns the temporary schema name used for desired state validation
func (ed *ExternalDatabase) GetSchemaName() string {
	return ed.tempSchema
}

// ApplySchema creates a temporary schema and applies SQL to it.
// The temporary schema name includes a timestamp to avoid conflicts.
func (ed *ExternalDatabase) ApplySchema(ctx context.Context, schema string, sql string, dataSettings string) error {
	return ed.applySchema(ctx, schema, sql, dataSettings, true)
}

// ApplySchemaWithExistingRoles validates schema SQL without creating roles or
// granting memberships, even when the plan cluster is separate from the target.
func (ed *ExternalDatabase) ApplySchemaWithExistingRoles(ctx context.Context, schema, sql, dataSettings string) error {
	return ed.applySchema(ctx, schema, sql, dataSettings, false)
}

func (ed *ExternalDatabase) applySchema(ctx context.Context, schema, sql, dataSettings string, allowRoleStubs bool) error {
	// Note: We use the temporary schema name (ed.tempSchema) instead of the user-provided schema name
	// This ensures we don't interfere with existing schemas in the external database

	// Acquire a single dedicated connection to ensure SET search_path affects
	// all subsequent statements. Using *sql.DB (connection pool) does not
	// guarantee the same connection across ExecContext calls, so session-scoped
	// settings like search_path may be lost.
	conn, err := ed.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire connection: %w", err)
	}
	defer conn.Close()

	// Create the temporary schema
	createSchemaSQL := fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS \"%s\"", ed.tempSchema)
	if _, err := util.ExecContextWithLogging(ctx, conn, createSchemaSQL, "create temporary schema"); err != nil {
		return fmt.Errorf("failed to create temporary schema %s: %w", ed.tempSchema, err)
	}

	// Set search_path to the temporary schema, with public as fallback
	// for resolving extension types installed in public schema (issue #197).
	//
	// Also append the managed schema itself, if (and only if) it hosts an
	// installed extension (e.g. pgvector's "vector" living in a non-public
	// schema like "domain"). Desired-state SQL for an extension-owned column
	// is written unqualified, same as any other same-schema reference (e.g.
	// "embedding vector(384)"), and stripSchemaQualifications only strips -
	// it never adds - a schema prefix. Without the extension's real schema in
	// this search_path, such a bare reference cannot resolve inside the temp
	// schema at all, since the temp schema has no copy of the type and
	// "public" may not either (issue #518's apply-time failure mode, not
	// addressed by #544's pre-flight schema-consistency check alone). This is
	// safe: NewExternalDatabase already validated that every extension shared
	// between the plan and target databases lives in the same schema on
	// both, so resolving a bare extension reference against the plan
	// database's copy here is exactly equivalent to how it resolves on the
	// real target.
	//
	// Deliberately NOT every extension schema in the database: the real
	// apply session against the target only ever uses "<schema>, public"
	// (see cmd/apply/apply.go), so adding an unrelated extension's schema
	// here would let a cross-schema type resolve during planning that the
	// real apply could never resolve, and would explicitly relocate
	// pg_catalog out of its default implicit-first search position for the
	// common case of a bundled extension (e.g. plpgsql) living there (PR
	// #608 review feedback).
	//
	// Inserted before "public" (not after): the real apply session's
	// search_path is "<schema>, public", so the managed schema takes
	// priority over public there. Appending it after public here would flip
	// that priority for the plan-side lookup, letting a same-named object in
	// public shadow the managed schema's extension type on the plan side
	// while the real target resolves it the other way around (PR #608
	// review feedback).
	extraSchemas, err := getExtensionSchemas(ed.db)
	if err != nil {
		return fmt.Errorf("failed to query extension schemas: %w", err)
	}
	// getExtensionSchemas only sees the plan database. validateExtensionSchemas
	// (in NewExternalDatabase) explicitly permits an extension present on only
	// one side, so an extension installed on the plan database alone (e.g. for
	// local testing convenience) is not itself an error - but it would be
	// wrong to add its schema to search_path here: a bare type reference would
	// then resolve during planning that the real target, lacking the
	// extension entirely, could never resolve at apply time. Only trust an
	// extension confirmed present on both sides (PR #608 review feedback).
	//
	// Known limitation, deliberately not "fixed" further (PR #608 review
	// feedback): adding the managed schema to search_path exposes every bare
	// reference to that schema's whole namespace, not just the confirmed
	// extension member - if the plan database's copy of that schema also had
	// some other object the target lacks, a bare reference could resolve on
	// the plan side and then fail to apply on the real target. There is no
	// narrower alternative that's actually safer:
	//   - Postgres's search_path has no per-object granularity - it's
	//     schema-wide or nothing.
	//   - Rewriting the desired-state SQL text to explicitly qualify bare
	//     extension-type references instead of expanding search_path would
	//     reintroduce exactly the ambiguity issue #354's design already
	//     rejected: text can't reliably distinguish a type reference from an
	//     identically-named column/parameter, so a rewrite risks silently
	//     qualifying the wrong token rather than just failing loudly.
	//   - Rejecting any dependency from the temp schema on a non-extension
	//     object in the managed schema isn't viable either: this whole
	//     scenario (ddms's domain schema) legitimately co-locates the
	//     extension with ordinary user tables/functions in the same schema,
	//     which is exactly the case #518 needs to keep working.
	// The practical mitigation is operational, not code: keep the plan
	// database's copy of an extension-hosting schema free of objects that
	// don't also exist on the real target.
	confirmedSchemas := filterConfirmedExtensionSchemas(extraSchemas, ed.targetExtensions)
	setSearchPathSQL := fmt.Sprintf("SET search_path TO %s", buildDesiredStateSearchPath(ed.tempSchema, schema, confirmedSchemas))
	if _, err := util.ExecContextWithLogging(ctx, conn, setSearchPathSQL, "set search_path for desired state"); err != nil {
		return fmt.Errorf("failed to set search_path: %w", err)
	}

	// Disable function body validation to avoid type-identity mismatches (issue #399).
	// Schema qualifications inside dollar-quoted function bodies are preserved (issue #354),
	// but parameter types are stripped. For SQL-language functions, PostgreSQL validates the
	// body at creation time, which can fail when body references use the original schema's
	// types while parameters reference the temporary schema's types.
	if _, err := util.ExecContextWithLogging(ctx, conn, "SET check_function_bodies = off", "disable function body validation for desired state"); err != nil {
		return fmt.Errorf("failed to disable check_function_bodies: %w", err)
	}

	// Strip schema qualifications from SQL before applying to temporary schema
	// This ensures that objects are created in the temporary schema via search_path
	// rather than being explicitly qualified with the original schema name
	catalogNames, err := queryCatalogNames(ctx, conn)
	if err != nil {
		return err
	}
	schemaAgnosticSQL := qualifyShadowedReferences(sql, schema, ed.tempSchema, catalogNames)
	schemaAgnosticSQL = stripSchemaQualifications(schemaAgnosticSQL, schema)

	// Replace schema names in ALTER DEFAULT PRIVILEGES statements
	// These use "IN SCHEMA <schema>" syntax which isn't handled by stripSchemaQualifications
	schemaAgnosticSQL = replaceSchemaInDefaultPrivileges(schemaAgnosticSQL, schema, ed.tempSchema)

	// Replace schema names in SET search_path clauses within function/procedure definitions
	// SQL-language functions are validated at creation time using the function's own search_path,
	// so we need to rewrite it to point to the temporary schema (issue #335)
	schemaAgnosticSQL = replaceSchemaInSearchPath(schemaAgnosticSQL, schema, ed.tempSchema)

	// Point target-schema qualifiers inside function bodies at the temporary schema so that
	// SQL functions inlined by later statements resolve (issue #596). Only objects created by
	// this SQL are rewritten: the plan database's own target schema may hold extensions.
	schemaAgnosticSQL = qualifyFunctionBodiesWithTempSchema(schemaAgnosticSQL, schema, ed.tempSchema, extractCreatedObjectNames(schemaAgnosticSQL))

	refs := scanRoleReferences(schemaAgnosticSQL)
	// An IN SCHEMA list can include real schemas of the plan database.
	// Dropping the temporary schema would leave those ACLs behind.
	for _, name := range refs.defaultSchemas {
		if name != ed.tempSchema {
			return fmt.Errorf("ALTER DEFAULT PRIVILEGES names schema %q outside the managed schema %q", name, schema)
		}
	}
	// Schema-only projects can stub missing roles (#450) and grant the
	// plan user membership in a new default privilege grantor (#553).
	// Global plans must never issue either statement, even temporarily.
	adpGrantors := make(map[string]bool)
	for _, role := range refs.grantors {
		adpGrantors[role] = true
	}
	for _, role := range refs.roles {
		var created bool
		if allowRoleStubs {
			created, err = createRoleIfMissing(ctx, conn, role)
			if err != nil {
				return err
			}
		} else {
			exists, err := roleExists(ctx, conn, role)
			if err != nil {
				return fmt.Errorf("check role %q on external plan database: %w", role, err)
			}
			if !exists {
				return fmt.Errorf("role %q is missing from the external plan database; use the embedded plan database or provision the role on a separate plan cluster", role)
			}
		}
		if created {
			ed.stubRoles = append(ed.stubRoles, role)
		}
		if !adpGrantors[role] {
			continue
		}
		if created {
			grantSQL := fmt.Sprintf("GRANT %s TO %s", quoteIdent(role), quoteIdent(ed.connection.User))
			if _, err := util.ExecContextWithLogging(ctx, conn, grantSQL, "grant stub role membership"); err != nil {
				return fmt.Errorf("failed to grant role %s to %s: %w", role, ed.connection.User, err)
			}
			continue
		}
		var isMember bool
		if err := conn.QueryRowContext(ctx, "SELECT pg_has_role($1, $2, 'MEMBER')", ed.connection.User, role).Scan(&isMember); err != nil {
			return fmt.Errorf("failed to check whether %q is a member of role %q: %w", ed.connection.User, role, err)
		}
		if !isMember {
			return fmt.Errorf("role %q already exists in the plan database and the plan user %q is not a member of it; grant membership manually or use a plan user that is already a member of that role", role, ed.connection.User)
		}
	}

	schemaAgnosticSQL, err = prepareDataLoad(ctx, conn, schemaAgnosticSQL, schema, ed.tempSchema, dataSettings)
	if err != nil {
		return err
	}
	// This database is a real one, and its public schema is on the search path
	schemaAgnosticSQL = qualifyDDLTargets(schemaAgnosticSQL, schema, ed.tempSchema)

	// Execute the SQL directly
	// Note: Desired state SQL should never contain operations like CREATE INDEX CONCURRENTLY
	// that cannot run in transactions. Those are migration details, not state declarations.
	if _, err := util.ExecContextWithLogging(ctx, conn, schemaAgnosticSQL, "apply desired state SQL to temporary schema"); err != nil {
		enhanced := enhanceApplyError(err, schemaAgnosticSQL)
		if hinted, ok := hintMissingTarget(enhanced, ed.tempSchema); ok {
			return fmt.Errorf("failed to apply schema SQL to temporary schema %s: %w", ed.tempSchema, hinted)
		}
		enhanced = hintExtensionDependency(enhanced, "this schema may depend on a PostgreSQL extension that is not installed in the plan database. Install the extension in the plan database (CREATE EXTENSION) and re-run, see https://www.pgschema.com/docs/cli/plan-db")
		enhanced = hintCrossSchemaReference(enhanced, "this schema may reference objects in another schema that are not present in the plan database. If the table exists on the target database, add it to [ignore] in pgschema.toml (schemas or schema-qualified tables pattern), see https://www.pgschema.com/docs/cli/ignore. Otherwise create those objects in the plan database or add a stub CREATE SCHEMA/TABLE in your desired SQL, see https://www.pgschema.com/docs/cli/plan-db")
		return fmt.Errorf("failed to apply schema SQL to temporary schema %s: %w", ed.tempSchema, enhanced)
	}

	return nil
}

// DropDesiredState removes what ApplySchema created: the temporary schema and
// the stub roles. It is best effort, and Stop repeats it for whatever is left.
//
// Call it as soon as the desired state has been inspected to minimize
// the lifetime of any schema-only placeholders on a shared cluster.
func (ed *ExternalDatabase) DropDesiredState(ctx context.Context) {
	if ed.db == nil || ed.tempSchema == "" {
		return
	}
	_, _ = ed.db.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS \"%s\" CASCADE", ed.tempSchema))

	// Only roles we actually created are tracked, so this won't touch
	// pre-existing ones. A dropped one is forgotten at once: a role of that
	// name seen later is someone else's.
	var left []string
	for _, role := range ed.stubRoles {
		_, _ = ed.db.ExecContext(ctx, fmt.Sprintf("REVOKE %s FROM %s", quoteIdent(role), quoteIdent(ed.connection.User)))
		if _, err := ed.db.ExecContext(ctx, fmt.Sprintf("DROP ROLE IF EXISTS %s", quoteIdent(role))); err != nil {
			left = append(left, role)
		}
	}
	ed.stubRoles = left
}

// Stop closes the connection and drops the temporary schema (best effort).
// Errors during cleanup are logged but don't cause failures.
func (ed *ExternalDatabase) Stop() error {
	ed.DropDesiredState(context.Background())

	// Close database connection
	if ed.db != nil {
		return ed.db.Close()
	}

	return nil
}

// validateExtensionSchemas ensures every extension installed on both the plan and
// target databases lives in the same schema on each side. Extension-owned types
// (e.g. pgvector's vector) are schema-qualified by whatever schema their extension
// is installed in, so a mismatch makes the two sides' type names differ and yields
// a silently wrong plan: spurious ALTER COLUMN TYPE, or CREATE TABLE DDL that
// references a schema that doesn't exist on the target (issue #518).
// Extensions present on only one side are not an error: if the desired state
// actually needs a missing extension, applying it to the plan database fails
// loudly with the existing hint.
func validateExtensionSchemas(db *sql.DB, targetExtensions map[string]string) error {
	if len(targetExtensions) == 0 {
		return nil
	}

	planExtensions, err := getExtensionSchemas(db)
	if err != nil {
		return fmt.Errorf("failed to query plan database extensions: %w", err)
	}

	var mismatches []string
	for name, planSchema := range planExtensions {
		if targetSchema, ok := targetExtensions[name]; ok && targetSchema != planSchema {
			mismatches = append(mismatches, fmt.Sprintf(
				"extension %q is installed in schema %q on the plan database but schema %q on the target database",
				name, planSchema, targetSchema))
		}
	}
	if len(mismatches) == 0 {
		return nil
	}

	sort.Strings(mismatches)
	return fmt.Errorf(
		"extension schema mismatch: %s; the plan database must mirror the target's extension schemas (use ALTER EXTENSION ... SET SCHEMA or reinstall with CREATE EXTENSION ... WITH SCHEMA), see https://www.pgschema.com/docs/cli/plan-db",
		strings.Join(mismatches, "; "))
}

// getExtensionSchemas returns the installation schema of every extension in the
// connected database, keyed by extension name.
func getExtensionSchemas(db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(context.Background(),
		"SELECT e.extname, n.nspname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	extensions := make(map[string]string)
	for rows.Next() {
		var name, schema string
		if err := rows.Scan(&name, &schema); err != nil {
			return nil, err
		}
		extensions[name] = schema
	}
	return extensions, rows.Err()
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// buildDesiredStateSearchPath builds the search_path used when applying
// desired-state SQL to the temporary comparison schema: the temp schema
// first, then the managed schema itself if it hosts an installed extension,
// then public - in that order, to mirror the real apply session's
// "<schema>, public" priority (see cmd/apply/apply.go). extensionSchemas is
// the extname -> schema map from getExtensionSchemas. Not every extension
// schema in the database is included, only the managed one, or a same-named
// object in public could shadow the extension type on the plan side while
// resolving the other way on the real target (PR #608 review feedback).
func buildDesiredStateSearchPath(tempSchema, schema string, extensionSchemas map[string]string) string {
	parts := []string{quoteIdent(tempSchema)}
	if schema != "public" {
		for _, extSchema := range extensionSchemas {
			if extSchema == schema {
				parts = append(parts, quoteIdent(schema))
				break
			}
		}
	}
	parts = append(parts, "public")
	return strings.Join(parts, ", ")
}

// filterConfirmedExtensionSchemas keeps only the entries of planSchemas
// (extname -> schema, from getExtensionSchemas on the plan database) whose
// extension name also appears in targetExtensions (extname -> schema, from
// the real target). getExtensionSchemas only sees the plan database, and
// validateExtensionSchemas explicitly permits an extension present on only
// one side - so without this filter, a plan-only extension would let a bare
// type reference resolve during planning that the real target could never
// resolve at apply time (PR #608 review feedback).
func filterConfirmedExtensionSchemas(planSchemas, targetExtensions map[string]string) map[string]string {
	confirmed := make(map[string]string, len(planSchemas))
	for extName, extSchema := range planSchemas {
		if _, onTarget := targetExtensions[extName]; onTarget {
			confirmed[extName] = extSchema
		}
	}
	return confirmed
}

// detectMajorVersion queries the database to determine its PostgreSQL major version
func detectMajorVersion(db *sql.DB) (int, error) {
	ctx := context.Background()

	// Query PostgreSQL version number (e.g., 170005 for 17.5)
	var versionNum int
	err := db.QueryRowContext(ctx, "SHOW server_version_num").Scan(&versionNum)
	if err != nil {
		return 0, fmt.Errorf("failed to query PostgreSQL version: %w", err)
	}

	// Extract major version: version_num / 10000
	// e.g., 170005 / 10000 = 17
	majorVersion := versionNum / 10000

	return majorVersion, nil
}
