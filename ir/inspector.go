package ir

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/pgplex/pgschema/internal/logger"
	"github.com/pgplex/pgschema/ir/queries"
	"golang.org/x/sync/errgroup"
)

// PostgreSQL trigger type bitmask constants from pg_trigger.tgtype
// Reference: https://github.com/postgres/postgres/blob/master/src/include/catalog/pg_trigger.h
const (
	triggerTypeRow      = 1 << 0 // TRIGGER_TYPE_ROW - row-level trigger
	triggerTypeBefore   = 1 << 1 // TRIGGER_TYPE_BEFORE - BEFORE timing
	triggerTypeInsert   = 1 << 2 // TRIGGER_TYPE_INSERT - INSERT event
	triggerTypeDelete   = 1 << 3 // TRIGGER_TYPE_DELETE - DELETE event
	triggerTypeUpdate   = 1 << 4 // TRIGGER_TYPE_UPDATE - UPDATE event
	triggerTypeTruncate = 1 << 5 // TRIGGER_TYPE_TRUNCATE - TRUNCATE event
	triggerTypeInstead  = 1 << 6 // TRIGGER_TYPE_INSTEAD - INSTEAD OF timing
)

// PostgreSQL sequence type maximum value constants
const (
	smallintMaxValue = 32767               // Maximum value for smallint sequences
	integerMaxValue  = 2147483647          // Maximum value for integer sequences
	bigintMaxValue   = 9223372036854775807 // Maximum value for bigint sequences (math.MaxInt64)
)

// Inspector builds IR from database queries
type Inspector struct {
	// DataConfig is the [data] table of pgschema.toml. BuildIR marks the tables
	// it lists and loads their rows (see loadDataRows). Nil manages no rows.
	DataConfig *DataConfig

	pool *sql.DB
	// pinned is set only when the session needs a temporary encoding change.
	pinned *sql.Conn
	// db is the connection wrapped in tracingDB, so every query is attributed
	// to the BuildIR step that issued it (see trace.go).
	db           queries.DBTX
	queries      *queries.Queries
	ignoreConfig *IgnoreConfig
	// trace is the query call tree of the most recent BuildIR call.
	trace *traceSpan
	// managedSchema is the logical schema pgschema is planning/applying,
	// which can differ from targetSchema (the schema this particular
	// BuildIR call actually introspects): when introspecting pgschema's own
	// temporary comparison schema, targetSchema is that temp schema's
	// literal name, but managedSchema is the real schema it stands in for
	// (e.g. "domain"). Set via SetManagedSchema before calling BuildIR;
	// defaults to targetSchema if never set, which is correct for every
	// caller that introspects the schema it means to manage directly (dump,
	// apply's current-state read, etc.) - only the desired-state/temp-schema
	// path needs to set it explicitly.
	managedSchema string
	// extensionSchemas is the set of schema names hosting at least one
	// installed extension on this connection, populated once per BuildIR call
	// (see populateExtensionSchemas). Only ever consulted for managedSchema
	// itself, never any other schema - see stripSameSchemaPrefix.
	extensionSchemas map[string]bool
	// extensionOwnedTypes is the set of "schema.typename" pairs that are
	// confirmed, catalog-verified members of an installed extension (via
	// pg_depend, deptype='e'; see populateExtensionSchemas). Consulted by
	// stripSameSchemaPrefix and buildPrivileges, but only for a type
	// qualified with managedSchema specifically - never an arbitrary schema
	// that happens to host some extension elsewhere in the database, and
	// never for a routine's real, permanent schema when it differs from
	// managedSchema, where an extension-owned type from a different schema
	// is a genuine cross-schema reference that must stay qualified (issue
	// #518, PR #608 review feedback: this must be scoped to managedSchema,
	// not "any known extension schema" or "any temp-schema introspection",
	// or a genuinely cross-schema reference to another schema's extension
	// type - e.g. a function in a managed "app" schema taking a
	// "domain.vector" parameter - would also get incorrectly stripped while
	// introspecting the temp schema).
	extensionOwnedTypes map[string]bool
	// shadowedTypes is the set of Metadata.ShadowedTypes, consulted by
	// stripSameSchemaPrefix (see buildShadowedTypes).
	shadowedTypes map[string]bool
	// identitySequenceCaches maps (schema, table, column) to an identity
	// sequence's cache_size from pg_sequences (information_schema.columns does
	// not expose cache_size). Populated by buildSequences and applied after the
	// concurrent build groups complete.
	identitySequenceCaches map[[3]string]int64
	// inspectOwners makes BuildIR read owners (see SetInspectOwners).
	inspectOwners bool
	// inspectDatabaseOwner makes BuildIR read the owner of the database (see
	// SetInspectDatabaseOwner).
	inspectDatabaseOwner bool
	// clusterConfig is the [cluster] table whose roles and memberships are
	// read; nil reads none (see SetManagedCluster).
	clusterConfig *ClusterConfig
}

// NewInspector creates a new schema inspector with optional ignore configuration
func NewInspector(db *sql.DB, ignoreConfig *IgnoreConfig) *Inspector {
	traced := &tracingDB{inner: db}
	return &Inspector{
		pool:         db,
		db:           traced,
		queries:      queries.New(traced),
		ignoreConfig: ignoreConfig,
	}
}

// SetManagedSchema records the logical schema this Inspector's BuildIR call
// represents, when it differs from the schema literally being introspected
// (see the managedSchema field comment). Must be called before BuildIR.
func (i *Inspector) SetManagedSchema(schema string) {
	i.managedSchema = schema
}

// BuildIR builds the schema IR from the database for a specific schema
func (i *Inspector) BuildIR(ctx context.Context, targetSchema string) (*IR, error) {
	if i.managedSchema == "" {
		i.managedSchema = targetSchema
	}

	// Every query below is attributed to a named step of this call tree. With
	// --debug the tree is logged when BuildIR returns, so the step responsible
	// for most round trips over a slow connection is visible (see trace.go).
	root := newTraceSpan("BuildIR schema=" + targetSchema)
	i.trace = root
	ctx = context.WithValue(ctx, traceSpanKey{}, root)
	defer func() {
		root.end()
		if logger.IsDebug() {
			root.log(logger.Get())
		}
	}()

	if i.DataConfig != nil && len(i.DataConfig.Tables) > 0 {
		inspector, release, err := i.withUTF8(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		i = inspector
	}

	schema := NewIR()

	// Sequential prerequisites
	if err := traced(ctx, "metadata", func(ctx context.Context) error { return i.buildMetadata(ctx, schema) }); err != nil {
		return nil, fmt.Errorf("failed to build metadata: %w", err)
	}

	if err := traced(ctx, "validate schema", func(ctx context.Context) error {
		return i.validateSchema(ctx, targetSchema, &schema.Metadata.QuotedSchemaName)
	}); err != nil {
		return nil, err
	}

	if err := traced(ctx, "shadowed operators", func(ctx context.Context) error { return i.buildShadowedOperators(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to query shadowed operators: %w", err)
	}

	if err := traced(ctx, "shadowed types", func(ctx context.Context) error { return i.buildShadowedTypes(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to query shadowed types: %w", err)
	}

	if err := traced(ctx, "shadowed functions", func(ctx context.Context) error { return i.buildShadowedFunctions(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to query shadowed functions: %w", err)
	}

	if err := traced(ctx, "schemas", func(ctx context.Context) error { return i.buildSchemas(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to build schemas: %w", err)
	}

	if err := traced(ctx, "extension schemas", func(ctx context.Context) error { return i.populateExtensionSchemas(ctx) }); err != nil {
		return nil, fmt.Errorf("failed to query extension schemas: %w", err)
	}

	if err := traced(ctx, "tables", func(ctx context.Context) error { return i.buildTables(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to build tables: %w", err)
	}

	i.identitySequenceCaches = nil

	// Concurrent Group 1: Table Details
	group1 := queryGroup{
		name: "table details",
		steps: []buildStep{
			{"columns", i.buildColumns},
			{"constraints", i.buildConstraints},
			{"partitions", i.buildPartitions},
		},
	}

	// Concurrent Group 2: Independent Objects
	group2 := queryGroup{
		name: "independent objects",
		steps: []buildStep{
			{"sequences", i.buildSequences},
			{"functions", i.buildFunctions},
			{"procedures", i.buildProcedures},
			{"aggregates", i.buildAggregates},
			{"types", i.buildTypes},
			{"default privileges", i.buildDefaultPrivileges},
			{"privileges", i.buildPrivileges},
			{"column privileges", i.buildColumnPrivileges},
		},
	}

	// Concurrent Group 3: View and table-dependent objects (views must load first)
	group3 := queryGroup{
		name: "views",
		steps: []buildStep{
			{"views", i.buildViews},
		},
	}

	// Group 4: Objects that depend on both tables AND views (must run after views are loaded)
	group4 := queryGroup{
		name: "table-and-view-dependent objects",
		steps: []buildStep{
			{"triggers", i.buildTriggers},
			{"rls policies", i.buildRLSPolicies},
		},
	}

	// Execute groups concurrently where possible
	var eg errgroup.Group
	if i.pinned != nil {
		eg.SetLimit(1)
	}

	// Group 1 & 2 can run in parallel
	eg.Go(func() error {
		return i.executeConcurrentGroup(ctx, schema, targetSchema, group1)
	})

	eg.Go(func() error {
		return i.executeConcurrentGroup(ctx, schema, targetSchema, group2)
	})

	if err := eg.Wait(); err != nil {
		return nil, err
	}

	for key, cacheSize := range i.identitySequenceCaches {
		dbSchema, ok := schema.Schemas[key[0]]
		if !ok {
			continue
		}
		table, ok := dbSchema.Tables[key[1]]
		if !ok {
			continue
		}
		for _, col := range table.Columns {
			if col.Name == key[2] && col.Identity != nil {
				c := cacheSize
				col.Identity.Cache = &c
				break
			}
		}
	}

	if err := traced(ctx, "partition parent columns", func(ctx context.Context) error { return i.buildPartitionParentColumns(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to build partition parent columns: %w", err)
	}

	// Needs tables and columns: marks INHERITS children and their inherited columns
	if err := traced(ctx, "inheritance", func(ctx context.Context) error { return i.buildInheritance(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to build table inheritance: %w", err)
	}

	// Needs columns, constraints and inheritance: reads the rows of the tables
	// listed under [data]
	if err := i.loadDataRows(ctx, schema, targetSchema); err != nil {
		return nil, err
	}

	// Build function dependencies after functions are loaded
	if err := traced(ctx, "function dependencies", func(ctx context.Context) error { return i.buildFunctionDependencies(ctx, schema, targetSchema) }); err != nil {
		return nil, err
	}

	// Group 3 runs after table details are loaded (views must be loaded before triggers)
	if err := i.executeConcurrentGroup(ctx, schema, targetSchema, group3); err != nil {
		return nil, err
	}

	// Group 4 runs after views are loaded (triggers can reference views for INSTEAD OF triggers)
	if err := i.executeConcurrentGroup(ctx, schema, targetSchema, group4); err != nil {
		return nil, err
	}

	// Build indexes after views are loaded (indexes can reference materialized views)
	if err := traced(ctx, "indexes", func(ctx context.Context) error { return i.buildIndexes(ctx, schema, targetSchema) }); err != nil {
		return nil, fmt.Errorf("failed to build indexes: %w", err)
	}

	if i.clusterConfig != nil {
		if err := traced(ctx, "cluster", func(ctx context.Context) error { return i.buildCluster(ctx, schema) }); err != nil {
			return nil, err
		}
	}

	if i.inspectDatabaseOwner {
		if err := traced(ctx, "database owner", func(ctx context.Context) error { return i.buildDatabase(ctx, schema) }); err != nil {
			return nil, err
		}
	}

	// Owners go onto objects the steps above created
	if i.inspectOwners {
		if err := traced(ctx, "owners", func(ctx context.Context) error { return i.buildOwners(ctx, schema, targetSchema) }); err != nil {
			return nil, err
		}
	}

	// Normalize the IR
	normalizeIR(schema)

	return schema, nil
}

// buildShadowedOperators records the operator names in the inspected and
// managed schemas whose every overload is shadowed by a pg_catalog operator
// with the same name and operand types. pg_catalog is implicitly first on every
// search_path, so such an operator is reachable only schema-qualified:
// ruleutils always deparses it as OPERATOR(schema.op), and
// normalizeOperatorSyntax must leave that form alone instead of reducing it
// to the bare operator (issue #697).
//
// The decision is per name because the normalizer only sees the deparsed
// text, never the operand types. A name with both shadowed and unshadowed
// overloads (a custom public.->(jsonb, text) next to hstore's ->(hstore, text))
// is therefore not exempted: the unshadowed, extension-provided overload is
// the common case, and exempting the name would make every view using it
// replan forever, which is the bug this normalization fixes.
func (i *Inspector) buildShadowedOperators(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.db.QueryContext(ctx, `
SELECT o.oprname
FROM pg_catalog.pg_operator o
JOIN pg_catalog.pg_namespace n ON n.oid = o.oprnamespace
WHERE n.nspname IN ($1, $2)
GROUP BY o.oprname
HAVING bool_and(EXISTS (
    SELECT 1 FROM pg_catalog.pg_operator c
    WHERE c.oprnamespace = 'pg_catalog'::regnamespace
      AND c.oprname = o.oprname
      AND c.oprleft = o.oprleft
      AND c.oprright = o.oprright))
ORDER BY 1`, targetSchema, i.managedSchema)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		schema.Metadata.ShadowedOperators = append(schema.Metadata.ShadowedOperators, name)
	}
	return rows.Err()
}

// buildShadowedTypes records the type names in the inspected and managed
// schemas that a pg_catalog type also has, such as the row type of a table
// called "name". pg_catalog is implicitly first on every search_path, so a
// bare reference resolves to the built-in type and the schema qualifier is
// load-bearing: the routine parameter and return types that reference these
// keep it (issue #701).
func (i *Inspector) buildShadowedTypes(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.db.QueryContext(ctx, `
SELECT DISTINCT t.typname
FROM pg_catalog.pg_type t
JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
WHERE n.nspname IN ($1, $2)
  AND EXISTS (
    SELECT 1 FROM pg_catalog.pg_type c
    WHERE c.typnamespace = 'pg_catalog'::regnamespace
      AND c.typname = t.typname)
ORDER BY 1`, targetSchema, i.managedSchema)
	if err != nil {
		return err
	}
	defer rows.Close()
	i.shadowedTypes = make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		schema.Metadata.ShadowedTypes = append(schema.Metadata.ShadowedTypes, name)
		i.shadowedTypes[name] = true
	}
	return rows.Err()
}

// buildShadowedFunctions records the function and procedure names in the
// inspected and managed schemas of which at least one overload has the name
// and argument types of a pg_catalog function, such as a public.lower(text).
// pg_catalog is implicitly first on every search_path, so DROP FUNCTION
// lower(text) resolves to the built-in, and the drop must name the schema
// (issue #790). A procedure counts too: DROP PROCEDURE looks the signature up
// among all routines and stops at the catalog function.
//
// The decision is per name, as for operators: the drop is rendered from the
// normalized parameters, not from the catalog's argument types. Unlike for
// operators, any shadowed overload marks the name, since qualifying the drop
// of an overload that is not shadowed is still correct.
func (i *Inspector) buildShadowedFunctions(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.db.QueryContext(ctx, `
SELECT DISTINCT p.proname
FROM pg_catalog.pg_proc p
JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname IN ($1, $2)
  AND EXISTS (
    SELECT 1 FROM pg_catalog.pg_proc c
    WHERE c.pronamespace = 'pg_catalog'::regnamespace
      AND c.proname = p.proname
      AND c.proargtypes = p.proargtypes)
ORDER BY 1`, targetSchema, i.managedSchema)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		schema.Metadata.ShadowedFunctions = append(schema.Metadata.ShadowedFunctions, name)
	}
	return rows.Err()
}

// buildStep is one named introspection step of BuildIR. The name labels the
// step's node in the query call tree.
type buildStep struct {
	name string
	fn   func(context.Context, *IR, string) error
}

// queryGroup represents a group of steps that can be executed concurrently
type queryGroup struct {
	name  string
	steps []buildStep
}

// executeConcurrentGroup executes a group's steps concurrently, each in its
// own trace span under a span for the group
func (i *Inspector) executeConcurrentGroup(ctx context.Context, schema *IR, targetSchema string, group queryGroup) error {
	name := group.name
	if i.pinned == nil {
		name += " (concurrent)"
	}
	ctx, groupSpan := startSpan(ctx, name)
	groupSpan.concurrent = i.pinned == nil
	defer groupSpan.end()

	var eg errgroup.Group
	if i.pinned != nil {
		// A single pgx connection cannot have two active result sets.
		eg.SetLimit(1)
	}
	for _, step := range group.steps {
		eg.Go(func() error {
			return traced(ctx, step.name, func(ctx context.Context) error {
				return step.fn(ctx, schema, targetSchema)
			})
		})
	}
	if err := eg.Wait(); err != nil {
		return fmt.Errorf("%s: %w", group.name, err)
	}
	return nil
}

func (i *Inspector) buildMetadata(ctx context.Context, schema *IR) error {
	var dbVersion string
	if err := i.db.QueryRowContext(ctx, "SELECT version()").Scan(&dbVersion); err != nil {
		return err
	}

	// Extract version number from the version string
	if strings.Contains(dbVersion, "PostgreSQL") {
		parts := strings.Fields(dbVersion)
		if len(parts) >= 2 {
			dbVersion = "PostgreSQL " + parts[1]
		}
	}

	schema.Metadata = Metadata{
		DatabaseVersion: dbVersion,
	}

	return nil
}

func (i *Inspector) buildSchemas(ctx context.Context, schema *IR, targetSchema string) error {
	// Use the schema-specific query to prefilter at the database level
	schemaName, err := i.queries.GetSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	schema.getOrCreateSchema(i.safeInterfaceToString(schemaName))

	return nil
}

func (i *Inspector) buildTables(ctx context.Context, schema *IR, targetSchema string) error {
	tables, err := i.queries.GetTablesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, table := range tables {
		schemaName := i.safeInterfaceToString(table.TableSchema)
		tableName := i.safeInterfaceToString(table.TableName)
		tableType := i.safeInterfaceToString(table.TableType)
		comment := ""
		if table.TableComment.Valid {
			comment = table.TableComment.String
		}

		// No need to filter by schema since query is already schema-specific

		// Check if table should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreTable(tableName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		// Skip views as they are handled by buildViews function
		if tableType == "VIEW" {
			continue
		}

		var tType TableType
		switch tableType {
		case "BASE TABLE":
			tType = TableTypeBase
		default:
			tType = TableTypeBase
		}

		t := &Table{
			Schema:      schemaName,
			Name:        tableName,
			Type:        tType,
			Comment:     comment,
			Unlogged:    table.Relpersistence.Valid && table.Relpersistence.String == "u",
			Columns:     []*Column{},
			Constraints: make(map[string]*Constraint),
			Indexes:     make(map[string]*Index),
			Triggers:    make(map[string]*Trigger),
			Policies:    make(map[string]*RLSPolicy),
		}

		// Catalog order reflects the order of SET operations. Keep fingerprints stable.
		slices.Sort(table.StorageParameters)
		t.StorageParameters = table.StorageParameters
		dbSchema.SetTable(tableName, t)
	}

	return nil
}

func (i *Inspector) buildColumns(ctx context.Context, schema *IR, targetSchema string) error {
	columns, err := i.queries.GetColumnsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, col := range columns {
		schemaName := i.safeInterfaceToString(col.TableSchema)
		tableName := i.safeInterfaceToString(col.TableName)
		columnName := i.safeInterfaceToString(col.ColumnName)
		comment := ""
		if col.ColumnComment.Valid {
			comment = col.ColumnComment.String
		}

		// No need to filter by schema since query is already schema-specific

		dbSchema := schema.getOrCreateSchema(schemaName)
		table, exists := dbSchema.Tables[tableName]
		if !exists {
			continue // Skip columns for non-existent tables
		}

		// Get the resolved type - schema prefix and type normalization is now handled during read time
		resolvedType := i.safeInterfaceToString(col.ResolvedType)
		// Map internal PostgreSQL types to standard SQL types
		dataType := normalizePostgreSQLType(resolvedType)

		column := &Column{
			Name:       columnName,
			Position:   i.safeInterfaceToInt(col.OrdinalPosition, 0),
			DataType:   dataType,
			IsNullable: i.safeInterfaceToString(col.IsNullable) == "YES",
			Comment:    comment,
		}
		if col.InvalidNotNullConstraint.Valid {
			column.InvalidNotNullConstraint = col.InvalidNotNullConstraint.String
		}
		if col.ColumnCollation.Valid {
			column.Collation = col.ColumnCollation.String
		}

		// Handle generated columns first (attgenerated: 's' = STORED, 'v' = VIRTUAL in PG18+)
		attgenerated := i.safeInterfaceToString(col.Attgenerated)
		isGeneratedColumn := attgenerated == "s" || attgenerated == "v"
		if isGeneratedColumn {
			column.IsGenerated = true
			column.GeneratedKind = attgenerated
			if generatedExpr := i.safeInterfaceToString(col.GeneratedExpr); generatedExpr != "" {
				column.GeneratedExpr = &generatedExpr
			}
		}

		// Handle default value - keep original value as stored in database
		// Don't set default values for generated columns
		if !isGeneratedColumn {
			if defaultVal := i.safeInterfaceToString(col.ColumnDefault); defaultVal != "" && defaultVal != "<nil>" {
				column.DefaultValue = &defaultVal
			}
		}

		// Handle max length
		if maxLen := i.safeInterfaceToInt64(col.CharacterMaximumLength, -1); maxLen > 0 {
			maxLenInt := int(maxLen)
			column.MaxLength = &maxLenInt
		}

		// Handle numeric precision and scale
		if precision := i.safeInterfaceToInt64(col.NumericPrecision, -1); precision > 0 {
			precisionInt := int(precision)
			column.Precision = &precisionInt
		}

		if scale := i.safeInterfaceToInt64(col.NumericScale, -1); scale >= 0 {
			scaleInt := int(scale)
			if scaleInt > 1000 { // information_schema shows a negative scale as its 11 bits: -2 is 2046
				scaleInt -= 2048
			}
			column.Scale = &scaleInt
		}

		// Handle identity columns
		if i.safeInterfaceToString(col.IsIdentity) == "YES" {
			identity := &Identity{
				Generation: i.safeInterfaceToString(col.IdentityGeneration),
				Cycle:      i.safeInterfaceToString(col.IdentityCycle) == "YES",
			}

			if start, ok := i.safeInterfaceToInt64OK(col.IdentityStart); ok {
				identity.Start = &start
			}

			if increment, ok := i.safeInterfaceToInt64OK(col.IdentityIncrement); ok {
				identity.Increment = &increment
			}

			if maximum, ok := i.safeInterfaceToInt64OK(col.IdentityMaximum); ok {
				identity.Maximum = &maximum
			}

			if minimum, ok := i.safeInterfaceToInt64OK(col.IdentityMinimum); ok {
				identity.Minimum = &minimum
			}

			column.Identity = identity
		}

		// Check if column already exists to avoid duplicates
		columnExists := false
		for _, existingCol := range table.Columns {
			if existingCol.Name == columnName {
				columnExists = true
				break
			}
		}

		// Only add column if it doesn't already exist
		if !columnExists {
			table.Columns = append(table.Columns, column)
		}
	}

	return nil
}

func (i *Inspector) buildPartitions(ctx context.Context, schema *IR, targetSchema string) error {
	// Use the schema-specific query to prefilter at the database level
	partitions, err := i.queries.GetPartitionedTablesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, partition := range partitions {
		schemaName := partition.TableSchema
		tableName := partition.TableName
		partitionStrategy := ""
		if partition.PartitionStrategy.Valid {
			partitionStrategy = partition.PartitionStrategy.String
		}
		partitionKey := ""
		if partition.PartitionKey.Valid {
			partitionKey = partition.PartitionKey.String
		}

		// No need to filter by schema since query is already schema-specific

		dbSchema := schema.getOrCreateSchema(schemaName)
		table, exists := dbSchema.Tables[tableName]
		if !exists {
			continue // Skip partitions for non-existent tables
		}

		table.IsPartitioned = true
		table.PartitionStrategy = partitionStrategy
		table.PartitionKey = partitionKey
	}

	return nil
}

func (i *Inspector) buildConstraints(ctx context.Context, schema *IR, targetSchema string) error {
	constraints, err := i.queries.GetConstraintsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Group constraints by key to handle composite constraints
	type constraintKey struct {
		schema string
		table  string
		name   string
	}
	constraintGroups := make(map[constraintKey]*Constraint)

	for _, constraint := range constraints {
		schemaName := constraint.TableSchema
		tableName := constraint.TableName
		constraintName := constraint.ConstraintName

		// Record every constraint name present on the table - including rows
		// skipped below (ignored constraints, NOT NULL constraints on PG18+,
		// redundant CHECK (col IS NOT NULL) constraints) - so online rewrites
		// can pick collision-free names for the constraints they create.
		if table, exists := schema.getOrCreateSchema(schemaName).Tables[tableName]; exists {
			if table.AllConstraintNames == nil {
				table.AllConstraintNames = make(map[string]bool)
			}
			table.AllConstraintNames[constraintName] = true
		}

		// Skip ignored constraints early; they would be discarded anyway.
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreConstraint(constraintName) {
			if constraint.ConstraintType.String == "FOREIGN KEY" {
				if err := i.ignoredForeignKeyError(schemaName, tableName, constraintName, constraint.ForeignTableSchema.String, constraint.ForeignTableName.String); err != nil {
					return err
				}
			}
			continue
		}

		constraintType := ""
		if constraint.ConstraintType.Valid {
			constraintType = constraint.ConstraintType.String
		}

		// Extract column name from sql.NullString
		columnName := ""
		if constraint.ColumnName.Valid {
			columnName = constraint.ColumnName.String
		}

		if columnName == "" || columnName == "<nil>" {
			// CHECK and EXCLUDE constraints may have no columns (e.g., CHECK (FALSE))
			// Only skip non-CHECK/EXCLUDE constraints without columns
			if constraintType != "CHECK" && constraintType != "EXCLUDE" {
				continue
			}
		}

		key := constraintKey{
			schema: schemaName,
			table:  tableName,
			name:   constraintName,
		}

		// Get or create constraint
		c, exists := constraintGroups[key]
		if !exists {
			var cType ConstraintType
			switch constraintType {
			case "PRIMARY KEY":
				cType = ConstraintTypePrimaryKey
			case "UNIQUE":
				cType = ConstraintTypeUnique
			case "FOREIGN KEY":
				cType = ConstraintTypeForeignKey
			case "CHECK":
				cType = ConstraintTypeCheck
			case "EXCLUDE":
				cType = ConstraintTypeExclusion
			default:
				continue // Skip unknown constraint types
			}

			c = &Constraint{
				Schema:           schemaName,
				Table:            tableName,
				Name:             constraintName,
				Type:             cType,
				Columns:          []*ConstraintColumn{},
				IncludeColumns:   constraint.IncludeColumns,
				NoInherit:        constraint.NoInherit,
				IsTemporal:       constraint.IsPeriod.Bool,         // PG18 temporal constraint (WITHOUT OVERLAPS / PERIOD)
				NullsNotDistinct: constraint.NullsNotDistinct.Bool, // PG15+ UNIQUE NULLS NOT DISTINCT
				Comment:          constraint.ConstraintComment.String,
			}

			// Handle deferrable attributes. PRIMARY KEY, UNIQUE, FOREIGN KEY, and
			// EXCLUDE constraints can all be DEFERRABLE; CHECK constraints cannot
			// (condeferrable is always false for them). EXCLUDE carries the clause
			// in its full pg_get_constraintdef() text, but we still record the
			// fields so constraint comparison stays uniform across types.
			c.Deferrable = constraint.Deferrable
			c.InitiallyDeferred = constraint.InitiallyDeferred

			// Handle foreign key references
			if cType == ConstraintTypeForeignKey {
				if refSchema := i.safeInterfaceToString(constraint.ForeignTableSchema); refSchema != "" && refSchema != "<nil>" {
					c.ReferencedSchema = refSchema
				}
				if refTable := i.safeInterfaceToString(constraint.ForeignTableName); refTable != "" && refTable != "<nil>" {
					c.ReferencedTable = refTable
				}
				if deleteRule := i.safeInterfaceToString(constraint.DeleteRule); deleteRule != "" && deleteRule != "<nil>" {
					c.DeleteRule = deleteRule
				}
				// ON DELETE SET NULL/SET DEFAULT (column list) arrives as a JSON array of
				// column names (empty string when absent or on PG14). Issue #589.
				if setCols := constraint.DeleteSetColumns.String; setCols != "" {
					var cols []string
					if err := json.Unmarshal([]byte(setCols), &cols); err != nil {
						return fmt.Errorf("failed to parse delete set columns for constraint %s.%s.%s: %w", schemaName, tableName, constraintName, err)
					}
					c.DeleteSetColumns = cols
				}
				if updateRule := i.safeInterfaceToString(constraint.UpdateRule); updateRule != "" && updateRule != "<nil>" {
					c.UpdateRule = updateRule
				}
				c.MatchFull = constraint.MatchFull.Bool
			}

			// Handle check constraints
			if cType == ConstraintTypeCheck {
				if checkClause := i.safeInterfaceToString(constraint.CheckClause); checkClause != "" && checkClause != "<nil>" {
					// Skip simple NOT NULL check constraints (e.g., "CHECK ((value IS NOT NULL))")
					// as they're redundant with column definitions. Only skip if the entire
					// expression is just "identifier IS NOT NULL".
					inner := strings.TrimPrefix(strings.TrimSpace(checkClause), "CHECK ")
					inner = strings.TrimSpace(inner)
					for len(inner) > 2 && inner[0] == '(' && inner[len(inner)-1] == ')' && isBalancedParentheses(inner[1:len(inner)-1]) {
						inner = strings.TrimSpace(inner[1 : len(inner)-1])
					}
					if prefix, ok := strings.CutSuffix(inner, " IS NOT NULL"); ok {
						if !strings.Contains(strings.TrimSpace(prefix), " ") {
							continue
						}
					}

					// Use CheckClause as-is from PostgreSQL's pg_get_constraintdef(c.oid, true)
					// For NOT VALID constraints, PostgreSQL includes " NOT VALID" suffix in the output
					// We keep it as-is since we always output CHECK constraints as named table-level constraints
					c.CheckClause = checkClause
				}
			}

			// Handle exclusion constraints
			if cType == ConstraintTypeExclusion {
				if exclDef := i.safeInterfaceToString(constraint.ExclusionDefinition); exclDef != "" && exclDef != "<nil>" {
					c.ExclusionDefinition = exclDef
				}
			}

			// Set validation state from database
			c.IsValid = constraint.IsValid

			constraintGroups[key] = c
		}

		// Add column to constraint (skip for column-less constraints like CHECK (FALSE))
		if columnName != "" && columnName != "<nil>" {
			// Column position within the constraint key, from the batched query
			position := int(constraint.ConstraintPosition.Int32)

			// Check if column already exists in constraint to avoid duplicates
			columnExists := false
			for _, existingCol := range c.Columns {
				if existingCol.Name == columnName {
					columnExists = true
					break
				}
			}

			// Add column to constraint only if it doesn't exist
			if !columnExists {
				constraintCol := &ConstraintColumn{
					Name:     columnName,
					Position: position,
				}
				c.Columns = append(c.Columns, constraintCol)
			}

			// Handle foreign key referenced columns
			if c.Type == ConstraintTypeForeignKey {
				if refColumnName := i.safeInterfaceToString(constraint.ForeignColumnName); refColumnName != "" && refColumnName != "<nil>" {
					// Check if referenced column already exists to avoid duplicates
					refColumnExists := false
					for _, existingRefCol := range c.ReferencedColumns {
						if existingRefCol.Name == refColumnName {
							refColumnExists = true
							break
						}
					}

					// Add referenced column only if it doesn't exist
					if !refColumnExists {
						// Use the local column's constraint position for the referenced column.
						// The local and referenced columns are paired together in the FK definition,
						// so they must have the same position to maintain correct ordering.
						// Note: ForeignOrdinalPosition from the query is fa.attnum (column position
						// in the foreign table's definition), which is wrong - we need the constraint
						// array position, which is the same as the local column's position.
						refConstraintCol := &ConstraintColumn{
							Name:     refColumnName,
							Position: position, // Use local column's constraint position
						}
						c.ReferencedColumns = append(c.ReferencedColumns, refConstraintCol)
					}
				}
			}
		}
	}

	// Record which tables are partitions of which parents
	i.populatePartitionChildMetadata(ctx, schema, targetSchema)
	if err := i.buildInheritedConstraints(ctx, schema, targetSchema); err != nil {
		return err
	}

	// Add constraints to tables
	for key, constraint := range constraintGroups {
		dbSchema := schema.getOrCreateSchema(key.schema)
		table, exists := dbSchema.Tables[key.table]
		if exists {
			// Sort constraint columns by their position to preserve original order from database
			// This ensures constraints maintain the correct column order as defined in PostgreSQL
			if requiresPositionSorting(constraint.Type) {
				sort.Slice(constraint.Columns, func(i, j int) bool {
					return constraint.Columns[i].Position < constraint.Columns[j].Position
				})

				// Also sort referenced columns for foreign keys
				if constraint.Type == ConstraintTypeForeignKey && len(constraint.ReferencedColumns) > 0 {
					sort.Slice(constraint.ReferencedColumns, func(i, j int) bool {
						return constraint.ReferencedColumns[i].Position < constraint.ReferencedColumns[j].Position
					})
				}
			}

			table.Constraints[key.name] = constraint
		}
	}

	return nil
}

// buildInheritedConstraints records the catalog names of the PRIMARY KEY,
// UNIQUE and FOREIGN KEY constraints that partitions inherited from their
// parents. They are not managed constraints (see GetConstraintsForSchema), but
// creation planning needs their names to recreate them explicitly (issue #653)
// and partition detachment needs them to reconcile the copies the child keeps
// (issue #639).
func (i *Inspector) buildInheritedConstraints(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.queries.GetInheritedPartitionConstraintsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}
	dbSchema := schema.getOrCreateSchema(targetSchema)
	for _, row := range rows {
		table, exists := dbSchema.Tables[row.TableName]
		if !exists {
			continue
		}
		if table.InheritedConstraints == nil {
			table.InheritedConstraints = make(map[string]string)
		}
		table.InheritedConstraints[row.ParentConstraintName] = row.ConstraintName
		// The name stays recorded for planning even when the copy or its
		// parent constraint is ignored; only the comment is left unmanaged.
		if i.ignoreConfig != nil && (i.ignoreConfig.ShouldIgnoreConstraint(row.ConstraintName) || i.ignoreConfig.ShouldIgnoreConstraint(row.ParentConstraintName)) {
			continue
		}
		if comment := row.ConstraintComment.String; comment != "" {
			if table.InheritedConstraintComments == nil {
				table.InheritedConstraintComments = make(map[string]string)
			}
			table.InheritedConstraintComments[row.ConstraintName] = comment
		}
	}
	return nil
}

// requiresPositionSorting returns true if the constraint type requires columns to be sorted by position
func requiresPositionSorting(constraintType ConstraintType) bool {
	switch constraintType {
	case ConstraintTypeUnique, ConstraintTypePrimaryKey, ConstraintTypeForeignKey:
		return true
	default:
		return false
	}
}

// populatePartitionChildMetadata populates partition child metadata
// (PartitionOf, PartitionOfSchema, PartitionBound) on child tables.
func (i *Inspector) populatePartitionChildMetadata(ctx context.Context, schema *IR, targetSchema string) {
	// Get partition children information
	partitionChildren, err := i.queries.GetPartitionChildren(ctx)
	if err != nil {
		// If we can't get partition info, leave the metadata unset
		return
	}

	dbSchema := schema.getOrCreateSchema(targetSchema)

	for _, child := range partitionChildren {
		if child.ParentSchema == targetSchema {
			if parent := dbSchema.Tables[child.ParentTable]; parent != nil {
				parent.AllPartitionChildren = append(parent.AllPartitionChildren, TableDependency{
					Schema: child.ChildSchema, Name: child.ChildTable, Type: DependencyTypeTable,
				})
			}
		}
		// Only process children in the target schema
		if child.ChildSchema != targetSchema {
			continue
		}

		// Set partition child metadata on the child table
		if childTableInfo, exists := dbSchema.Tables[child.ChildTable]; exists {
			childTableInfo.PartitionOf = child.ParentTable
			childTableInfo.PartitionOfSchema = child.ParentSchema
			if child.PartitionBound.Valid {
				childTableInfo.PartitionBound = child.PartitionBound.String
			}
		}
	}
}

// buildInheritance records regular table inheritance (CREATE TABLE ...
// INHERITS): the parents of every child in the target schema, in inhseqno
// order, the children of every parent in it, and which child columns are
// shared with a parent. Partitions are handled by populatePartitionChildMetadata.
func (i *Inspector) buildInheritance(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.queries.GetInheritanceParentsForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}
	dbSchema := schema.getOrCreateSchema(targetSchema)
	children := make(map[string]*Table)
	for _, row := range rows {
		if row.ParentSchema == targetSchema {
			if parent := dbSchema.Tables[row.ParentTable]; parent != nil {
				parent.AllInheritanceChildren = append(parent.AllInheritanceChildren, TableDependency{
					Schema: row.ChildSchema, Name: row.ChildTable, Type: DependencyTypeTable,
				})
			}
		}
		if row.ChildSchema != targetSchema {
			continue
		}
		child := dbSchema.Tables[row.ChildTable]
		if child == nil {
			continue
		}
		child.Inherits = append(child.Inherits, TableRef{Schema: row.ParentSchema, Name: row.ParentTable})
		children[row.ChildTable] = child
	}
	if len(children) == 0 {
		return nil
	}
	columns, err := i.queries.GetInheritedColumnsForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}
	for _, row := range columns {
		child := children[row.TableName]
		if child == nil {
			continue
		}
		for _, column := range child.Columns {
			if column.Name == row.ColumnName {
				column.IsInherited = true
				column.IsMergedInherited = row.IsLocal
				break
			}
		}
	}
	localNotNulls, err := i.queries.GetLocalNotNullColumnsForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}
	for _, row := range localNotNulls {
		if child := children[row.TableName]; child != nil {
			for _, column := range child.Columns {
				if column.Name == row.ColumnName {
					column.IsLocalNotNull = true
					break
				}
			}
		}
	}
	checks, err := i.queries.GetInheritedChecksForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}
	for _, row := range checks {
		child := children[row.TableName]
		if child == nil {
			continue
		}
		// Not a managed constraint, but its name is taken (online rewrites
		// pick collision-free names from AllConstraintNames)
		if child.AllConstraintNames == nil {
			child.AllConstraintNames = make(map[string]bool)
		}
		child.AllConstraintNames[row.ConstraintName] = true
		if row.IsLocal {
			if child.MergedInheritedChecks == nil {
				child.MergedInheritedChecks = make(map[string]bool)
			}
			child.MergedInheritedChecks[row.ConstraintName] = true
		}
	}
	return nil
}

// buildPartitionParentColumns keeps unmanaged parents available for comparing
// inherited column properties, without adding their definitions to the IR.
func (i *Inspector) buildPartitionParentColumns(ctx context.Context, schema *IR, targetSchema string) error {
	children := make(map[string]*Table)
	for name, table := range schema.Schemas[targetSchema].Tables {
		if table.PartitionOf == "" {
			continue
		}
		parentSchema := table.PartitionOfSchema
		if parentSchema == "" {
			parentSchema = targetSchema
		}
		if s := schema.Schemas[parentSchema]; s != nil && s.Tables[table.PartitionOf] != nil {
			continue
		}
		children[name] = table
	}
	if len(children) == 0 {
		return nil
	}
	columns, err := i.queries.GetPartitionParentColumnsForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}
	for _, col := range columns {
		if table := children[col.ChildTable]; table != nil {
			column := &Column{Name: col.ColumnName, IsNullable: col.IsNullable.Bool}
			if col.ColumnDefault.Valid {
				column.DefaultValue = &col.ColumnDefault.String
			}
			table.PartitionParentColumns = append(table.PartitionParentColumns, column)
		}
	}
	return nil
}

func (i *Inspector) buildIndexes(ctx context.Context, schema *IR, targetSchema string) error {
	// Get indexes for the target schema
	indexes, err := i.queries.GetIndexesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Read all attachment edges, including children owned by constraints and
	// excluded objects. The managed-index query deliberately omits those rows.
	attachedPartitions, err := i.buildIndexAttachments(ctx, schema, targetSchema)
	if err != nil {
		return err
	}

	for _, indexRow := range indexes {
		schemaName := indexRow.Schemaname
		tableName := indexRow.Tablename
		indexName := indexRow.Indexname

		// Check if index should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreIndex(indexName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		// Extract values with null safety
		isUnique := indexRow.IsUnique
		isPrimary := indexRow.IsPrimary
		isPartial := indexRow.IsPartial.Valid && indexRow.IsPartial.Bool
		hasExpressions := indexRow.HasExpressions.Valid && indexRow.HasExpressions.Bool
		method := indexRow.Method

		// Determine index type based on properties
		indexType := IndexTypeRegular
		if isPrimary {
			indexType = IndexTypePrimary
		} else if isUnique {
			indexType = IndexTypeUnique
		}

		// Extract comment
		comment := ""
		if indexRow.IndexComment.Valid {
			comment = indexRow.IndexComment.String
		}

		index := &Index{
			Schema:             schemaName,
			Table:              tableName,
			Name:               indexName,
			Type:               indexType,
			Method:             method,
			IncludeColumns:     indexRow.IncludeColumns,
			IsPartial:          isPartial,
			IsExpression:       hasExpressions,
			Where:              "",
			StorageParameters:  indexRow.Reloptions,
			IsValid:            indexRow.IsValid,
			ParentIndex:        indexRow.ParentIndex.String,
			ParentIndexSchema:  indexRow.ParentIndexSchema.String,
			AttachedPartitions: attachedPartitions[IndexRef{Schema: schemaName, Name: indexName}],
			Comment:            comment,
			Columns:            []*IndexColumn{},
		}

		// Check for NULLS NOT DISTINCT (PostgreSQL 15+)
		if indexRow.Indexdef.Valid && strings.Contains(indexRow.Indexdef.String, "NULLS NOT DISTINCT") {
			index.NullsNotDistinct = true
		}

		// Set WHERE clause for partial indexes
		if isPartial && indexRow.PartialPredicate.Valid {
			// Use the predicate as-is from pg_get_expr, which already has proper formatting
			index.Where = indexRow.PartialPredicate.String
		}

		// Extract columns directly from query results
		// The query uses pg_get_indexdef(indexrelid, column_position, true) for each column
		// and extracts ASC/DESC from the indoption array
		// and operator class names from pg_index.indclass joined with pg_opclass
		for idx := 0; idx < len(indexRow.ColumnDefinitions); idx++ {
			columnName := indexRow.ColumnDefinitions[idx]
			direction := "ASC" // Default
			if idx < len(indexRow.ColumnDirections) {
				direction = indexRow.ColumnDirections[idx]
			}

			// Get null ordering from the ColumnNullOrderings array.
			// Only store non-default orderings: ASC defaults to NULLS LAST,
			// DESC defaults to NULLS FIRST.
			nullOrder := ""
			if idx < len(indexRow.ColumnNullOrderings) {
				no := indexRow.ColumnNullOrderings[idx]
				if (direction == "ASC" && no == "NULLS FIRST") || (direction == "DESC" && no == "NULLS LAST") {
					nullOrder = no
				}
			}

			// Get operator class from the ColumnOpclasses array
			operatorClass := ""
			if idx < len(indexRow.ColumnOpclasses) {
				operatorClass = indexRow.ColumnOpclasses[idx]
			}

			collation := ""
			if idx < len(indexRow.ColumnCollations) {
				collation = indexRow.ColumnCollations[idx]
			}

			indexColumn := &IndexColumn{
				Name:      columnName,
				Position:  idx + 1,
				Direction: direction,
				NullOrder: nullOrder,
				Operator:  operatorClass,
				Collation: collation,
			}

			index.Columns = append(index.Columns, indexColumn)
		}

		// Add index to table or materialized view
		if table, exists := dbSchema.Tables[tableName]; exists {
			// Track whether the index targets a partitioned parent. PostgreSQL does
			// not allow CREATE INDEX CONCURRENTLY on partitioned parents, so the
			// online rewrite must emit a synchronous CREATE INDEX for these.
			index.IsPartitioned = table.IsPartitioned
			table.Indexes[indexName] = index
		} else if view, exists := dbSchema.Views[tableName]; exists && view.Materialized {
			// Initialize Indexes map if nil
			if view.Indexes == nil {
				view.Indexes = make(map[string]*Index)
			}
			view.Indexes[indexName] = index
		}
	}

	return nil
}

func (i *Inspector) buildSequences(ctx context.Context, schema *IR, targetSchema string) error {
	sequences, err := i.queries.GetSequencesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, seq := range sequences {
		schemaName := seq.SequenceSchema.String
		sequenceName := seq.SequenceName.String

		// Identity sequences belong to their owning table column rather than
		// standalone sequences. Record any non-default cache size (which
		// information_schema.columns omits) before sequence ignore checks.
		if seq.OwnedByIdentity.Valid && seq.OwnedByIdentity.Bool {
			if seq.OwnedByTable.Valid && seq.OwnedByColumn.Valid &&
				seq.OwnedByTable.String != "" && seq.OwnedByColumn.String != "" &&
				seq.CacheSize.Valid && seq.CacheSize.Int64 != 1 {
				if i.identitySequenceCaches == nil {
					i.identitySequenceCaches = make(map[[3]string]int64)
				}
				i.identitySequenceCaches[[3]string{schemaName, seq.OwnedByTable.String, seq.OwnedByColumn.String}] = seq.CacheSize.Int64
			}
			continue
		}

		// Check if sequence should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreSequence(sequenceName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		// Set empty DataType for sequences that use PostgreSQL's implicit bigint default
		dataType := i.safeInterfaceToString(seq.DataType)
		if dataType == "bigint" {
			// Check if this is a default bigint by looking at min/max values
			// Default bigint sequences have min_value=1 and max_value=bigintMaxValue
			if seq.MinimumValue.Valid && seq.MinimumValue.Int64 == 1 &&
				seq.MaximumValue.Valid && seq.MaximumValue.Int64 == bigintMaxValue {
				dataType = "" // This means it was not explicitly specified
			}
		}

		seqComment := ""
		if seq.SequenceComment.Valid {
			seqComment = seq.SequenceComment.String
		}

		sequence := &Sequence{
			Schema:      schemaName,
			Name:        sequenceName,
			DataType:    dataType,
			StartValue:  seq.StartValue.Int64,
			Increment:   seq.Increment.Int64,
			CycleOption: seq.CycleOption.Bool,
			Comment:     seqComment,
		}

		// Set default values if not valid
		if !seq.StartValue.Valid {
			sequence.StartValue = 1
		}
		if !seq.Increment.Valid {
			sequence.Increment = 1
		}

		// Only set MinValue/MaxValue if they differ from the data type defaults
		if seq.MinimumValue.Valid {
			minVal := seq.MinimumValue.Int64
			// Only set if not the default (1) for this data type
			if minVal != 1 {
				sequence.MinValue = &minVal
			}
		}

		if seq.MaximumValue.Valid {
			maxVal := seq.MaximumValue.Int64
			defaultMax := getSequenceMaxValueForType(dataType)
			// Only set if not the default for this data type
			if maxVal != defaultMax {
				sequence.MaxValue = &maxVal
			}
		}

		// Set cache value if it's different from default (1)
		if seq.CacheSize.Valid && seq.CacheSize.Int64 != 1 {
			cacheVal := seq.CacheSize.Int64
			sequence.Cache = &cacheVal
		}

		// Set ownership information
		if seq.OwnedByTable.Valid {
			sequence.OwnedByTable = seq.OwnedByTable.String
		}
		if seq.OwnedByColumn.Valid {
			sequence.OwnedByColumn = seq.OwnedByColumn.String
		}

		// Skip sequences owned by an ignored table; they live and die with it
		if i.ignoreConfig != nil && sequence.OwnedByTable != "" && i.ignoreConfig.ShouldIgnoreTable(sequence.OwnedByTable) {
			continue
		}

		dbSchema.SetSequence(sequenceName, sequence)
	}

	return nil
}

func (i *Inspector) buildFunctions(ctx context.Context, schema *IR, targetSchema string) error {
	functions, err := i.queries.GetFunctionsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, fn := range functions {
		schemaName := i.safeInterfaceToString(fn.RoutineSchema)
		functionName := i.safeInterfaceToString(fn.RoutineName)
		comment := ""
		if fn.FunctionComment.Valid {
			comment = fn.FunctionComment.String
		}
		signature := i.safeInterfaceToString(fn.FunctionSignature)

		// Check if function should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreFunction(functionName) {
			continue
		}

		// Identity arguments qualified exactly as the privilege inspector names
		// a function (see buildPrivileges), so the two can be matched by name.
		identityArguments := stripSchemaQualifiersKeeping(fn.FunctionIdentityArguments.String, targetSchema, i.shadowedTypes)
		identityArguments = i.stripExtensionMemberTypeQualifiers(identityArguments)

		// Get function definition from pg_get_functiondef
		definition := i.safeInterfaceToString(fn.RoutineDefinition)

		dbSchema := schema.getOrCreateSchema(schemaName)

		// Handle volatility
		volatility := i.safeInterfaceToString(fn.Volatility)

		// Handle strictness
		isStrict := fn.IsStrict

		// Handle security definer
		isSecurityDefiner := fn.IsSecurityDefiner

		// Handle leakproof
		isLeakproof := fn.IsLeakproof

		// Handle parallel mode
		parallelMode := ""
		proparallel := i.safeInterfaceToString(fn.ParallelMode)
		switch proparallel {
		case "s":
			parallelMode = "SAFE"
		case "r":
			parallelMode = "RESTRICTED"
		case "u":
			parallelMode = "UNSAFE"
		default:
			parallelMode = "UNSAFE" // Defensive default
		}

		// ROWS estimate: pg_proc.prorows is 0 for non-set-returning functions and
		// 1000 by default for set-returning ones; like pg_dump, keep it only when
		// it differs from the default.
		rows := ""
		if fn.ReturnsSet {
			if r := i.safeInterfaceToString(fn.ResultRows); r != "" && r != "0" && r != "1000" {
				rows = r
			}
		}

		// Parse parameters from the complete signature provided by pg_get_function_arguments()
		// This signature includes all parameter information including modes, names, types, and defaults
		parameters := i.parseParametersFromSignature(signature, schemaName)

		// Preserve SET clauses from pg_proc.proconfig.
		// Each entry is a raw "key=value" pair (e.g., "search_path=public", "TimeZone=UTC").
		setConfig := fn.SetConfig

		function := &Function{
			Schema:              schemaName,
			Name:                functionName,
			Definition:          definition,
			QualifiedDefinition: fn.QualifiedRoutineDefinition.String,
			ReturnType:          i.stripSameSchemaPrefixFromReturnType(i.safeInterfaceToString(fn.DataType), schemaName),
			Language:            i.safeInterfaceToString(fn.ExternalLanguage),
			Comment:             comment,
			Parameters:          parameters,
			IdentityArguments:   identityArguments,
			Volatility:          volatility,
			IsStrict:            isStrict,
			IsSecurityDefiner:   isSecurityDefiner,
			IsLeakproof:         isLeakproof,
			Parallel:            parallelMode,
			Rows:                rows,
			SetConfig:           setConfig,
		}
		// Like pg_dump, keep COST only when it differs from the default.
		if cost := fn.ExecutionCost.String; cost != "0" && cost != function.DefaultCost() {
			function.Cost = cost
		}

		// Use name(arguments) as key to support function overloading
		// This allows multiple functions with the same name but different signatures
		functionKey := functionName + "(" + function.GetArguments() + ")"
		dbSchema.SetFunction(functionKey, function)
		if i.inspectOwners {
			function.Owner = fn.FunctionOwner.String
		}
	}

	return nil
}

func (i *Inspector) buildFunctionDependencies(ctx context.Context, schema *IR, targetSchema string) error {
	deps, err := i.queries.GetFunctionDependencies(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	dbSchema := schema.Schemas[targetSchema]
	if dbSchema == nil {
		return nil
	}

	// The argument lists are format_type renderings of the input types; strip
	// the function's own schema from each, as parseParametersFromSignature
	// does for the Parameters that Function.GetArguments joins, so the keys
	// match on both sides.
	argKey := func(args sql.NullString, routineSchema string) string {
		if !args.Valid || args.String == "" {
			return ""
		}
		var types []string
		for _, t := range splitParameterString(args.String) {
			if t = strings.TrimSpace(t); t != "" {
				types = append(types, i.stripSameSchemaPrefix(t, routineSchema))
			}
		}
		return strings.Join(types, ", ")
	}

	// Build a map of dependencies by dependent function key
	depMap := make(map[string][]string)
	for _, dep := range deps {
		dependentKey := dep.DependentName + "(" + argKey(dep.DependentArgs, dep.DependentSchema) + ")"

		// Store as schema.name(args) for cross-schema support
		referencedKey := dep.ReferencedSchema + "." + dep.ReferencedName + "(" + argKey(dep.ReferencedArgs, dep.ReferencedSchema) + ")"
		depMap[dependentKey] = append(depMap[dependentKey], referencedKey)
	}

	// Assign dependencies to functions
	for funcKey, fn := range dbSchema.Functions {
		if deps, ok := depMap[funcKey]; ok {
			fn.Dependencies = deps
		}
	}

	// Types the functions depend on (signature, SQL-standard body, parameter
	// defaults), keyed the same way; used to order drops.
	typeDeps, err := i.queries.GetFunctionTypeDependencies(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}
	typeDepMap := make(map[string][]string)
	for _, dep := range typeDeps {
		key := dep.FunctionName + "(" + argKey(dep.FunctionArgs, dep.FunctionSchema) + ")"
		typeDepMap[key] = append(typeDepMap[key], dep.TypeSchema+"."+dep.TypeName)
	}
	for funcKey, fn := range dbSchema.Functions {
		if deps, ok := typeDepMap[funcKey]; ok {
			sort.Strings(deps)
			fn.TypeDependencies = slices.Compact(deps)
		}
	}

	return nil
}

// splitParameterString splits a parameter string by commas, but respects quotes,
// parentheses, and brackets. This handles complex defaults like '{1,2,3}' or '{"key": "value"}'
func splitParameterString(signature string) []string {
	var params []string
	var current strings.Builder
	depth := 0       // Track nesting depth of (), [], {}
	inQuote := false // Track if we're inside a string literal

	i := 0
	for i < len(signature) {
		ch := rune(signature[i])

		switch ch {
		case '\'':
			// Toggle quote state, but handle escaped quotes
			if !inQuote {
				inQuote = true
				current.WriteRune(ch)
				i++
			} else {
				// Check if this is an escaped quote (two single quotes)
				if i+1 < len(signature) && signature[i+1] == '\'' {
					current.WriteRune(ch)
					current.WriteRune('\'')
					i += 2 // Skip both quotes
				} else {
					inQuote = false
					current.WriteRune(ch)
					i++
				}
			}
		case '(', '[', '{':
			if !inQuote {
				depth++
			}
			current.WriteRune(ch)
			i++
		case ')', ']', '}':
			if !inQuote {
				depth--
			}
			current.WriteRune(ch)
			i++
		case ',':
			if !inQuote && depth == 0 {
				// This comma is a parameter separator
				params = append(params, strings.TrimSpace(current.String()))
				current.Reset()
			} else {
				// This comma is inside quotes or nested structure
				current.WriteRune(ch)
			}
			i++
		default:
			current.WriteRune(ch)
			i++
		}
	}

	// Add the last parameter
	if current.Len() > 0 {
		params = append(params, strings.TrimSpace(current.String()))
	}

	return params
}

// multiWordTypeNames are the type names PostgreSQL prints as several words in
// an argument list (format_type without a type modifier).
var multiWordTypeNames = map[string]bool{
	"bit varying":                 true,
	"character varying":           true,
	"double precision":            true,
	"time with time zone":         true,
	"time without time zone":      true,
	"timestamp with time zone":    true,
	"timestamp without time zone": true,
}

// isMultiWordTypeName reports whether text, a parameter without its mode and
// default, is one of those types and nothing else, so the parameter has no
// name. An array of the type counts.
//
// The first word cannot be a parameter name instead. PostgreSQL prints a name
// that is a keyword of a type (bit, character, time, timestamp) in double
// quotes, and what follows "double" would have to be a type called precision,
// which it prints quoted for the same reason.
func isMultiWordTypeName(text string) bool {
	text = strings.ToLower(text)
	for strings.HasSuffix(text, "[]") {
		text = strings.TrimSuffix(text, "[]")
	}
	return multiWordTypeNames[text]
}

// parseParametersFromSignature parses function signature string into Parameter structs
// Example signature: "order_id integer, discount_percent numeric DEFAULT 0"
// Or with modes: "IN order_id integer, OUT result integer"
func (i *Inspector) parseParametersFromSignature(signature string, routineSchema string) []*Parameter {
	if signature == "" {
		return nil
	}

	var parameters []*Parameter
	position := 1

	// Split by comma to get individual parameters (smart split that respects quotes/brackets)
	paramStrings := splitParameterString(signature)
	for _, paramStr := range paramStrings {
		paramStr = strings.TrimSpace(paramStr)
		if paramStr == "" {
			continue
		}

		param := &Parameter{
			Mode:     "IN", // Default mode
			Position: position,
		}

		// Look for DEFAULT clause first
		defaultIdx := strings.Index(strings.ToUpper(paramStr), " DEFAULT ")
		if defaultIdx != -1 {
			// Extract default value
			defaultValue := strings.TrimSpace(paramStr[defaultIdx+9:]) // " DEFAULT " is 9 chars
			param.DefaultValue = &defaultValue
			paramStr = strings.TrimSpace(paramStr[:defaultIdx])
		}

		// Split into parts and check for mode prefix
		parts := strings.Fields(paramStr)
		if len(parts) == 0 {
			continue
		}

		// Check if first part is a mode keyword (IN, OUT, INOUT, VARIADIC, TABLE)
		firstPart := strings.ToUpper(parts[0])
		startIdx := 0
		if firstPart == "IN" || firstPart == "OUT" || firstPart == "INOUT" || firstPart == "VARIADIC" || firstPart == "TABLE" {
			param.Mode = firstPart
			startIdx = 1
		}

		// Parse name and type from remaining parts
		remainingParts := parts[startIdx:]
		if isMultiWordTypeName(strings.Join(remainingParts, " ")) {
			// Only type, no name: the words are all of one type
			param.DataType = strings.Join(remainingParts, " ")
		} else if len(remainingParts) >= 2 {
			param.Name = remainingParts[0]
			param.DataType = strings.Join(remainingParts[1:], " ")
		} else if len(remainingParts) == 1 {
			// Only type, no name
			param.DataType = remainingParts[0]
		}

		// Normalize type by stripping schema prefix if it matches the routine's schema
		// This ensures consistent comparison between database and source SQL representations
		param.DataType = i.stripSameSchemaPrefix(param.DataType, routineSchema)

		parameters = append(parameters, param)
		position++
	}

	return parameters
}

// stripSameSchemaPrefix removes schema qualification from a type name if the schema
// matches the routine's schema. This normalizes PostgreSQL's behavior of returning
// schema-qualified type names (e.g., "public.order_status") to unqualified names
// (e.g., "order_status") when the type is in the same schema as the function/procedure.
//
// Cross-schema type references are preserved (e.g., "utils.priority_level" stays qualified
// when the function is in the "public" schema).
//
// This ensures consistent comparison between database inspection (which may return qualified
// names) and source SQL (which typically uses unqualified names for same-schema types).
func (i *Inspector) stripSameSchemaPrefix(typeName, routineSchema string) string {
	if typeName == "" {
		return typeName
	}

	if routineSchema != "" {
		if stripped, ok := stripSchemaPrefixIfMatches(typeName, routineSchema); ok {
			if IsShadowedTypeName(stripped, i.shadowedTypes) {
				return typeName
			}
			return stripped
		}
	}

	// Also strip a prefix matching managedSchema specifically - never any
	// other schema, even one that hosts an installed extension - and only
	// when the specific type is a catalog-verified extension member (see
	// populateExtensionSchemas).
	//
	// Scoping to managedSchema (rather than "any known extension schema", or
	// gating on routineSchema looking like a temp schema) matters because
	// when introspecting pgschema's own temporary comparison schema, every
	// object's routineSchema is that temp schema's literal name regardless
	// of which real schema it represents - so a routine genuinely declared
	// in some other, unmanaged schema (e.g. "app") that merely takes a
	// parameter of managedSchema's extension type (e.g. "domain.vector")
	// would also have routineSchema equal to the temp schema string during
	// that introspection. Checking only against managedSchema itself (never
	// looping every known extension schema, and never keying off
	// routineSchema's shape) is what correctly leaves that genuine
	// cross-schema reference qualified on both the temp and real-target
	// sides, while still stripping a type that's genuinely in managedSchema
	// wherever it's introspected from (issue #518, PR #608 review
	// feedback).
	//
	// The extension-membership check matters because a schema can host both
	// extension-owned and ordinary user-defined objects (e.g. an "exts"
	// schema with both pgvector's "vector" and an unrelated user-defined
	// "exts.status" type) - only the former is safe to treat as
	// automatically resolvable without qualification (PR #608 review
	// feedback).
	if i.managedSchema != "" && i.extensionSchemas[i.managedSchema] {
		if stripped, ok := stripSchemaPrefixIfMatches(typeName, i.managedSchema); ok {
			// extensionOwnedTypes is keyed by the raw, unquoted pg_type.typname
			// (see populateExtensionSchemas), so a quoted mixed-case type (e.g.
			// stripped == "\"Vector\"") must be unquoted before the membership
			// lookup - comparing the quoted form would never match and silently
			// leave every quoted extension-member type qualified (PR #608 review
			// feedback). stripped itself (still quoted, if it was quoted) is what
			// gets returned, so a valid identifier is preserved either way.
			baseType := unquoteIdentifier(strings.TrimSuffix(stripped, "[]"))
			if i.extensionOwnedTypes[i.managedSchema+"."+baseType] {
				return stripped
			}
		}
	}

	// No matching prefix - return as-is (could be cross-schema type or already unqualified)
	return typeName
}

// stripSameSchemaPrefixFromReturnType applies stripSameSchemaPrefix to a
// function return type, decomposing SETOF and TABLE(...) forms the same way
// stripSchemaFromReturnType (ir/normalize.go) does, so an extension-owned
// type appearing directly, under SETOF, or as a TABLE(...) column type is
// normalized consistently with parameter types. Without this, a function
// declared as e.g. "RETURNS vector" would still compare as
// "RETURNS domain.vector" on the temp-schema side vs "RETURNS vector" on the
// real target side, causing the same spurious drop+recreate that motivated
// stripSameSchemaPrefix itself (PR #608 review feedback: return types were
// previously only normalized against the routine's own schema, later in
// normalizeFunction, which has no extension-schema knowledge).
func (i *Inspector) stripSameSchemaPrefixFromReturnType(returnType, routineSchema string) string {
	if returnType == "" {
		return returnType
	}

	if len(returnType) > 6 && strings.EqualFold(returnType[:6], "SETOF ") {
		rest := strings.TrimSpace(returnType[6:])
		stripped := i.stripSameSchemaPrefix(rest, routineSchema)
		if stripped != rest {
			return returnType[:6] + stripped
		}
		return returnType
	}

	if strings.HasPrefix(returnType, "TABLE(") && strings.HasSuffix(returnType, ")") {
		inner := returnType[6 : len(returnType)-1]
		parts := splitTableColumns(inner)
		var newParts []string
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			name, typePart := splitColumnNameAndType(part)
			if typePart != "" {
				newParts = append(newParts, name+" "+i.stripSameSchemaPrefix(typePart, routineSchema))
			} else {
				newParts = append(newParts, part)
			}
		}
		return "TABLE(" + strings.Join(newParts, ", ") + ")"
	}

	return i.stripSameSchemaPrefix(returnType, routineSchema)
}

// stripSchemaPrefixIfMatches strips a "schema." or "\"schema\"." prefix from
// typeName if it matches schemaName, reporting whether a strip happened.
func stripSchemaPrefixIfMatches(typeName, schemaName string) (string, bool) {
	// Remove quotes from schema name for comparison
	unquotedSchema := schemaName
	if strings.HasPrefix(schemaName, `"`) && strings.HasSuffix(schemaName, `"`) {
		unquotedSchema = schemaName[1 : len(schemaName)-1]
	}

	// Handle quoted schema prefix: "schema".typename
	quotedPrefix := fmt.Sprintf(`"%s".`, unquotedSchema)
	if strings.HasPrefix(typeName, quotedPrefix) {
		return typeName[len(quotedPrefix):], true
	}

	// Handle unquoted schema prefix: schema.typename
	unquotedPrefix := unquotedSchema + "."
	if strings.HasPrefix(typeName, unquotedPrefix) {
		return typeName[len(unquotedPrefix):], true
	}

	return typeName, false
}

// populateExtensionSchemas records which schemas host at least one installed
// extension on this connection, and which specific types are catalog-verified
// members of an extension (e.g. pgvector's "vector"), for use by
// stripSameSchemaPrefix and buildPrivileges. Extensions are database-wide, so
// this runs once per BuildIR call rather than per schema/target.
func (i *Inspector) populateExtensionSchemas(ctx context.Context) error {
	schemaRows, err := i.db.QueryContext(ctx,
		`SELECT DISTINCT n.nspname
		 FROM pg_catalog.pg_extension e
		 JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace`)
	if err != nil {
		return err
	}
	defer schemaRows.Close()

	extensionSchemas := make(map[string]bool)
	for schemaRows.Next() {
		var schemaName string
		if err := schemaRows.Scan(&schemaName); err != nil {
			return err
		}
		extensionSchemas[schemaName] = true
	}
	if err := schemaRows.Err(); err != nil {
		return err
	}

	// pg_depend with deptype='e' identifies objects that are genuine members
	// of an extension (as opposed to merely living in a schema an extension
	// happens to also occupy - a schema can hold both).
	typeRows, err := i.db.QueryContext(ctx,
		`SELECT n.nspname, t.typname
		 FROM pg_catalog.pg_depend d
		 JOIN pg_catalog.pg_type t ON t.oid = d.objid
		 JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
		 WHERE d.deptype = 'e'
		   AND d.classid = 'pg_type'::regclass
		   AND d.refclassid = 'pg_extension'::regclass`)
	if err != nil {
		return err
	}
	defer typeRows.Close()

	extensionOwnedTypes := make(map[string]bool)
	for typeRows.Next() {
		var schemaName, typeName string
		if err := typeRows.Scan(&schemaName, &typeName); err != nil {
			return err
		}
		extensionOwnedTypes[schemaName+"."+typeName] = true
	}
	if err := typeRows.Err(); err != nil {
		return err
	}

	i.extensionSchemas = extensionSchemas
	i.extensionOwnedTypes = extensionOwnedTypes
	return nil
}

// stripSameSchemaPrefixFromList is stripSameSchemaPrefix for a comma-separated
// argument list such as pg_get_function_identity_arguments output (used for
// aggregate identity args/signatures - see buildAggregates). It strips a
// schema qualifier only where an identifier token equal to the schema (bare or
// quote_ident form) directly precedes a dot, so a schema that needs quoting
// ("MySchema".v) normalizes like public.v while quoted names that merely
// contain the schema text ("public.foo") are left intact. Also applies
// managedSchema's extension-membership-aware stripping (same as
// stripExtensionMemberTypeQualifiers uses for privileges) - without this, an
// aggregate over an extension-owned type (e.g. "domain.vector") would key as
// "vector" on the real side but stay "domain.vector" on the temp side and be
// spuriously dropped/recreated (PR #608 review feedback).
func (i *Inspector) stripSameSchemaPrefixFromList(list, schema string) string {
	return i.stripExtensionMemberTypeQualifiers(stripSchemaQualifiersKeeping(list, schema, i.shadowedTypes))
}

// stripExtensionMemberTypeQualifiers drops a "<managedSchema>." qualifier
// from s only where the identifier immediately following it is a
// catalog-verified extension member of managedSchema specifically (see
// populateExtensionSchemas / extensionOwnedTypes) - never any other schema,
// even one that hosts some other installed extension, and never an ordinary
// object that merely lives in managedSchema without being an extension
// member. Scoping to managedSchema alone (rather than looping every known
// extension schema) is what keeps a genuinely cross-schema reference to
// another schema's extension type qualified, on both the temp-schema and
// real-target sides (PR #608 review feedback - see stripSameSchemaPrefix's
// comment for the full rationale, which applies identically here).
func (i *Inspector) stripExtensionMemberTypeQualifiers(s string) string {
	if s == "" || i.managedSchema == "" || !i.extensionSchemas[i.managedSchema] || len(i.extensionOwnedTypes) == 0 {
		return s
	}
	extSchema := i.managedSchema

	// A regex over raw text can't tell a genuine "<schema>.<type>" qualifier
	// from the same bytes appearing inside an unrelated quoted identifier
	// (e.g. a parameter literally named "domain.vector"), and can't match a
	// quoted schema ("Domain".vector) at all. Use the same single-pass,
	// quoted-identifier-aware tokenizer as StripSchemaQualifiers instead,
	// with one token of lookahead to check extension membership before
	// deciding whether to strip (PR #608 review feedback).
	var out strings.Builder
	out.Grow(len(s))
	pos := 0
	for pos < len(s) {
		token, end := scanIdentToken(s, pos)
		if isIdentToken(token) && end < len(s) && s[end] == '.' && unquoteIdentifier(token) == extSchema {
			nextTok, nextEnd := scanIdentToken(s, end+1)
			if isIdentToken(nextTok) && i.extensionOwnedTypes[extSchema+"."+unquoteIdentifier(nextTok)] {
				out.WriteString(nextTok)
				pos = nextEnd
				continue
			}
		}
		out.WriteString(token)
		pos = end
	}
	return out.String()
}

// scanIdentToken extracts one token from s starting at pos, using the same
// rules as StripSchemaQualifiers: a quoted identifier (honoring "" escapes),
// a run of identifier characters, or a single other byte. Returns the token
// and the position right after it.
func scanIdentToken(s string, pos int) (token string, end int) {
	start := pos
	switch {
	case s[pos] == '"':
		pos++
		for pos < len(s) {
			if s[pos] == '"' {
				if pos+1 < len(s) && s[pos+1] == '"' {
					pos += 2
					continue
				}
				pos++
				break
			}
			pos++
		}
	case isIdentChar(s[pos]):
		for pos < len(s) && isIdentChar(s[pos]) {
			pos++
		}
	default:
		pos++
	}
	return s[start:pos], pos
}

// isIdentToken reports whether token (as returned by scanIdentToken) is an
// identifier - quoted or bare - rather than a single punctuation byte.
func isIdentToken(token string) bool {
	return token != "" && (token[0] == '"' || isIdentChar(token[0]))
}

// oidToTypeName maps PostgreSQL type OIDs to standard SQL type names.
// Reference: https://github.com/postgres/postgres/blob/master/src/include/catalog/pg_type.dat
var oidToTypeName = map[int64]string{
	16:   "boolean",
	20:   "bigint",
	21:   "smallint",
	23:   "integer",
	25:   "text",
	1043: "character varying",
	1082: "date",
	1114: "timestamp without time zone", // Will be normalized later
	1184: "timestamp with time zone",
	1700: "numeric",
	2950: "uuid",
}

// lookupTypeNameFromOID converts PostgreSQL type OID to type name
func (i *Inspector) lookupTypeNameFromOID(oid int64) string {
	if typeName, exists := oidToTypeName[oid]; exists {
		return typeName
	}

	// For unknown OIDs, return a placeholder
	// In a real implementation, this could query pg_type
	return fmt.Sprintf("oid_%d", oid)
}

func (i *Inspector) buildProcedures(ctx context.Context, schema *IR, targetSchema string) error {
	procedures, err := i.queries.GetProceduresForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, proc := range procedures {
		schemaName := i.safeInterfaceToString(proc.RoutineSchema)
		procedureName := i.safeInterfaceToString(proc.RoutineName)
		comment := ""
		if proc.ProcedureComment.Valid {
			comment = proc.ProcedureComment.String
		}
		signature := i.safeInterfaceToString(proc.ProcedureSignature)

		// Check if procedure should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreProcedure(procedureName) {
			continue
		}

		// Get procedure definition from pg_get_functiondef
		definition := i.safeInterfaceToString(proc.RoutineDefinition)

		dbSchema := schema.getOrCreateSchema(schemaName)

		// Parse parameters from signature (same approach as functions)
		parameters := i.parseParametersFromSignature(signature, schemaName)

		procedure := &Procedure{
			Schema:              schemaName,
			Name:                procedureName,
			Definition:          definition,
			QualifiedDefinition: proc.QualifiedRoutineDefinition.String,
			Language:            i.safeInterfaceToString(proc.ExternalLanguage),
			IdentityArguments:   i.stripSameSchemaPrefixFromList(proc.ProcedureIdentityArguments.String, targetSchema),
			IsSecurityDefiner:   proc.IsSecurityDefiner,
			SetConfig:           proc.SetConfig,
			Comment:             comment,
			Parameters:          parameters,
		}

		// Use name(arguments) as key to support procedure overloading
		// This allows multiple procedures with the same name but different signatures
		procedureKey := procedureName + "(" + procedure.GetArguments() + ")"
		dbSchema.SetProcedure(procedureKey, procedure)
		if i.inspectOwners {
			procedure.Owner = proc.ProcedureOwner.String
		}
	}

	return nil
}

func (i *Inspector) buildAggregates(ctx context.Context, schema *IR, targetSchema string) error {
	aggregates, err := i.queries.GetAggregatesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, agg := range aggregates {
		schemaName := agg.AggregateSchema
		aggregateName := agg.AggregateName

		// Identity args (types only) drive the DROP/COMMENT signature and the overload key.
		// Strip the aggregate's own schema prefix here so the key and Arguments agree.
		identityArgs := i.stripSameSchemaPrefixFromList(i.safeInterfaceToString(agg.AggregateIdentityArgs), schemaName)

		// agginitval/aggminitval are nullable: preserve NULL (nil) vs explicit '' so an
		// INITCOND/MINITCOND of empty string is not silently dropped.
		var initialCondition *string
		if agg.InitialCondition.Valid {
			v := agg.InitialCondition.String
			initialCondition = &v
		}
		var minitialCondition *string
		if agg.MinitialCondition.Valid {
			v := agg.MinitialCondition.String
			minitialCondition = &v
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		// Identity args, signature, and return type come from pg_get_function_*
		// and format_type, which qualify a type only when it is outside the
		// search_path, so the same aggregate can inspect as sum_v(v) on one side
		// of a plan and sum_v(public.v) on the other. Strip the aggregate's own
		// schema from those, mirroring function parameters. The state types are
		// qualified explicitly by the query and stripped (or kept for
		// --qualify-schema) by the diff layer, so they are left as is.
		aggregate := &Aggregate{
			Schema:     schemaName,
			Name:       aggregateName,
			Arguments:  identityArgs,
			Signature:  i.stripSameSchemaPrefixFromList(i.safeInterfaceToString(agg.AggregateSignature), schemaName),
			Kind:       i.safeInterfaceToString(agg.AggregateKind),
			ReturnType: i.stripSameSchemaPrefix(i.safeInterfaceToString(agg.AggregateReturnType), schemaName),
			Parallel:   i.safeInterfaceToString(agg.Parallel),

			TransitionFunction: i.safeInterfaceToString(agg.TransitionFunction),
			StateType:          i.safeInterfaceToString(agg.StateType),
			StateSpace:         int(agg.StateSpace),
			InitialCondition:   initialCondition,

			FinalFunction:   i.safeInterfaceToString(agg.FinalFunction),
			FinalFuncExtra:  agg.FinalFuncExtra,
			FinalFuncModify: i.safeInterfaceToString(agg.FinalFuncModify),

			CombineFunction:  i.safeInterfaceToString(agg.CombineFunction),
			SerialFunction:   i.safeInterfaceToString(agg.SerialFunction),
			DeserialFunction: i.safeInterfaceToString(agg.DeserialFunction),

			MTransitionFunction:    i.safeInterfaceToString(agg.MtransitionFunction),
			MInvTransitionFunction: i.safeInterfaceToString(agg.MinvTransitionFunction),
			MStateType:             i.safeInterfaceToString(agg.MstateType),
			MStateSpace:            int(agg.MstateSpace),
			MFinalFunction:         i.safeInterfaceToString(agg.MfinalFunction),
			MFinalFuncExtra:        agg.MfinalFuncExtra,
			MFinalFuncModify:       i.safeInterfaceToString(agg.MfinalFuncModify),
			MInitialCondition:      minitialCondition,

			SortOperator: i.safeInterfaceToString(agg.SortOperator),

			Comment: i.safeInterfaceToString(agg.AggregateComment),
		}

		// Check if aggregate should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreAggregate(aggregateName) {
			continue
		}

		// Use name(arguments) as key to support aggregate overloading,
		// mirroring how functions and procedures are keyed.
		aggregateKey := aggregateName + "(" + identityArgs + ")"
		dbSchema.SetAggregate(aggregateKey, aggregate)
		if i.inspectOwners {
			aggregate.Owner = agg.AggregateOwner.String
		}
	}

	return nil
}

func (i *Inspector) buildViews(ctx context.Context, schema *IR, targetSchema string) error {
	views, err := i.queries.GetViewsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	for _, view := range views {
		schemaName := view.TableSchema
		viewName := view.TableName
		comment := ""
		if view.ViewComment.Valid {
			comment = view.ViewComment.String
		}

		// Check if view should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreView(viewName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		var definition string
		if view.ViewDefinition.Valid {
			definition = view.ViewDefinition.String
			// Strip trailing semicolon from pg_get_viewdef() output for consistency with parser
			definition = strings.TrimSuffix(definition, ";")
		}

		// View column names and types in attnum order, from the batched query
		columns := view.ColumnNames
		columnTypes := view.ColumnTypes

		var columnComments map[string]string
		for idx, c := range view.ColumnComments {
			if c == "" || idx >= len(columns) {
				continue
			}
			if columnComments == nil {
				columnComments = make(map[string]string)
			}
			columnComments[columns[idx]] = c
		}

		// Copy and sort reloptions for deterministic comparison and output
		options := append([]string(nil), view.Reloptions...)
		sort.Strings(options)

		v := &View{
			Schema:         schemaName,
			Name:           viewName,
			Definition:     definition,
			Columns:        columns,
			ColumnTypes:    columnTypes,
			Options:        options,
			Comment:        comment,
			ColumnComments: columnComments,
			Materialized:   view.IsMaterialized.Valid && view.IsMaterialized.Bool,
		}

		dbSchema.SetView(viewName, v)
	}

	return nil
}

// extractWhenClauseFromTriggerDef extracts the WHEN clause from a trigger definition
// returned by pg_get_triggerdef(). The format is:
// "CREATE TRIGGER name ... WHEN (condition) EXECUTE FUNCTION ..."
func extractWhenClauseFromTriggerDef(triggerDef string) string {
	// Find "WHEN (" in the definition
	whenIdx := strings.Index(strings.ToUpper(triggerDef), "WHEN (")
	if whenIdx == -1 {
		return ""
	}

	// Start after "WHEN "
	start := whenIdx + 5 // len("WHEN ")

	// Find the matching closing parenthesis before " EXECUTE"
	// We need to count parentheses to handle nested expressions
	parenCount := 0
	inParen := false
	end := -1

	for i := start; i < len(triggerDef); i++ {
		switch triggerDef[i] {
		case '(':
			parenCount++
			inParen = true
		case ')':
			parenCount--
			if parenCount == 0 && inParen {
				end = i + 1
				break
			}
		}
		if end != -1 {
			break
		}
	}

	if end == -1 {
		return ""
	}

	return strings.TrimSpace(triggerDef[start:end])
}

// extractUpdateColumnsFromTriggerDef extracts column names from UPDATE OF col1, col2 in a trigger definition
// returned by pg_get_triggerdef(). The format is:
// "CREATE TRIGGER name BEFORE INSERT OR UPDATE OF col1, col2 ON table ..."
func extractUpdateColumnsFromTriggerDef(triggerDef string) []string {
	upper := strings.ToUpper(triggerDef)
	updateOfIdx := strings.Index(upper, "UPDATE OF ")
	if updateOfIdx == -1 {
		return nil
	}

	// Start after "UPDATE OF "
	start := updateOfIdx + len("UPDATE OF ")

	// Find " ON " which terminates the event/column list
	onIdx := strings.Index(upper[start:], " ON ")
	if onIdx == -1 {
		return nil
	}

	// Extract the column list substring
	colListStr := strings.TrimSpace(triggerDef[start : start+onIdx])

	// Handle potential " OR " separating additional events after the columns
	// e.g., "UPDATE OF col1, col2 OR DELETE ON ..."
	// We need to check if there's an OR followed by another event keyword
	eventKeywords := []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"}
	parts := strings.Split(colListStr, " OR ")
	// Only keep the first part (column list); the rest would be other events
	if len(parts) > 1 {
		// Check if subsequent parts are event keywords
		for i := 1; i < len(parts); i++ {
			trimmed := strings.TrimSpace(strings.ToUpper(parts[i]))
			isEvent := false
			for _, kw := range eventKeywords {
				if trimmed == kw || strings.HasPrefix(trimmed, kw+" ") {
					isEvent = true
					break
				}
			}
			if isEvent {
				colListStr = strings.TrimSpace(parts[0])
				break
			}
		}
	}

	// Split by comma and trim each column name
	rawCols := strings.Split(colListStr, ",")
	var columns []string
	for _, col := range rawCols {
		col = strings.TrimSpace(col)
		if col != "" {
			columns = append(columns, col)
		}
	}

	return columns
}

// extractFunctionCallFromTriggerDef extracts the function call (with arguments) from a trigger definition
// returned by pg_get_triggerdef(). The format is:
// "... EXECUTE FUNCTION function_name(arg1, arg2)"
func extractFunctionCallFromTriggerDef(triggerDef string) string {
	// Find "EXECUTE FUNCTION" or "EXECUTE PROCEDURE" in the definition
	executeIdx := strings.Index(strings.ToUpper(triggerDef), "EXECUTE FUNCTION ")
	if executeIdx == -1 {
		executeIdx = strings.Index(strings.ToUpper(triggerDef), "EXECUTE PROCEDURE ")
		if executeIdx == -1 {
			return ""
		}
	}

	// Start after "EXECUTE FUNCTION " or "EXECUTE PROCEDURE "
	start := strings.Index(triggerDef[executeIdx:], " ") + executeIdx + 1 // Skip "EXECUTE"
	start = strings.Index(triggerDef[start:], " ") + start + 1            // Skip "FUNCTION"/"PROCEDURE"

	// The function call extends to the end of the definition (or a semicolon
	// outside an argument literal, if present)
	var call strings.Builder
	for _, seg := range splitQuotedSegments(triggerDef[start:]) {
		if seg[0] != '\'' && seg[0] != '"' {
			if semiIdx := strings.Index(seg, ";"); semiIdx != -1 {
				call.WriteString(seg[:semiIdx])
				break
			}
		}
		call.WriteString(seg)
	}

	return strings.TrimSpace(call.String())
}

func (i *Inspector) buildTriggers(ctx context.Context, schema *IR, targetSchema string) error {
	triggers, err := i.queries.GetTriggersForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Process each trigger from pg_trigger catalog
	for _, triggerRow := range triggers {
		tableName := triggerRow.EventObjectTable
		schemaName := triggerRow.TriggerSchema
		triggerName := triggerRow.TriggerName

		// Check if the trigger should be ignored (e.g. triggers that an extension
		// automatically creates on tracked tables). Ignored triggers are excluded
		// from dump, plan generation, and drift detection alike.
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreTrigger(triggerName) {
			continue
		}

		// Find where to store this trigger: table, view, or ignored external table
		targetDBSchema := schema.getOrCreateSchema(schemaName)
		var triggerMap map[string]*Trigger

		if table, exists := targetDBSchema.Tables[tableName]; exists {
			triggerMap = table.Triggers
		} else if view, exists := targetDBSchema.Views[tableName]; exists {
			// Trigger on a view (e.g., INSTEAD OF triggers)
			if view.Triggers == nil {
				view.Triggers = make(map[string]*Trigger)
			}
			triggerMap = view.Triggers
		} else if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreTable(tableName) {
			// Check if the table is ignored - if so, create external table stub to hold trigger
			// This allows users to manage triggers on externally-managed tables
			table := &Table{
				Schema:      schemaName,
				Name:        tableName,
				Type:        TableTypeBase,
				IsExternal:  true,
				Columns:     []*Column{},
				Constraints: make(map[string]*Constraint),
				Indexes:     make(map[string]*Index),
				Triggers:    make(map[string]*Trigger),
				Policies:    make(map[string]*RLSPolicy),
			}
			targetDBSchema.Tables[tableName] = table
			triggerMap = table.Triggers
		} else {
			// Relation doesn't exist and isn't ignored - skip this trigger
			continue
		}

		// Decode trigger type bitmask to extract timing, events, and level
		timing := i.decodeTriggerTiming(triggerRow.TriggerType)
		events := i.decodeTriggerEvents(triggerRow.TriggerType)
		level := i.decodeTriggerLevel(triggerRow.TriggerType)

		// Extract function call with arguments from trigger definition
		functionCall := ""
		if triggerRow.TriggerDefinition.Valid {
			functionCall = extractFunctionCallFromTriggerDef(triggerRow.TriggerDefinition.String)
		}
		// Fallback to basic function name if extraction failed
		if functionCall == "" {
			functionCall = triggerRow.FunctionName + "()"
			if triggerRow.FunctionSchema != schemaName {
				// Include schema qualifier if different from trigger's schema
				functionCall = triggerRow.FunctionSchema + "." + functionCall
			}
		}

		// Extract WHEN clause from trigger definition
		condition := ""
		if triggerRow.TriggerDefinition.Valid {
			condition = extractWhenClauseFromTriggerDef(triggerRow.TriggerDefinition.String)
		}

		// Extract UPDATE OF columns from trigger definition (only for triggers with UPDATE events)
		var updateColumns []string
		if triggerRow.TriggerDefinition.Valid && triggerRow.TriggerType&triggerTypeUpdate != 0 {
			updateColumns = extractUpdateColumnsFromTriggerDef(triggerRow.TriggerDefinition.String)
		}

		// Extract transition table names
		oldTable := ""
		if triggerRow.OldTable.Valid {
			oldTable = triggerRow.OldTable.String
		}
		newTable := ""
		if triggerRow.NewTable.Valid {
			newTable = triggerRow.NewTable.String
		}

		// Extract comment
		comment := ""
		if triggerRow.TriggerComment.Valid {
			comment = triggerRow.TriggerComment.String
		}

		// Extract enabled state from tgenabled: 'O' = origin (Postgres default), 'D' = disabled,
		// 'R' = replica, 'A' = always.
		var tgenabled string
		switch v := triggerRow.TriggerEnabled.(type) {
		case string:
			tgenabled = v
		case []byte:
			tgenabled = string(v)
		}
		enabledState := TriggerEnabledOrigin
		switch tgenabled {
		case "D":
			enabledState = TriggerEnabledDisabled
		case "R":
			enabledState = TriggerEnabledReplica
		case "A":
			enabledState = TriggerEnabledAlways
		}

		// Determine if this is a constraint trigger
		oid, ok := triggerRow.TriggerConstraintOid.(int64)
		isConstraint := ok && oid != 0
		deferrable := triggerRow.TriggerDeferrable
		initDeferred := triggerRow.TriggerInitdeferred

		// Create trigger object
		trigger := &Trigger{
			Schema:            schemaName,
			Name:              triggerName,
			Table:             tableName,
			Timing:            timing,
			Events:            events,
			UpdateColumns:     updateColumns,
			Level:             level,
			Function:          functionCall,
			Condition:         condition,
			OldTable:          oldTable,
			NewTable:          newTable,
			IsConstraint:      isConstraint,
			Deferrable:        deferrable,
			InitiallyDeferred: initDeferred,
			Comment:           comment,
			EnabledState:      enabledState,
		}

		// Add trigger to the appropriate map
		triggerMap[triggerName] = trigger
	}

	return nil
}

// decodeTriggerTiming decodes trigger timing from pg_trigger.tgtype bitmask
func (i *Inspector) decodeTriggerTiming(tgtype int16) TriggerTiming {
	if tgtype&triggerTypeInstead != 0 {
		return TriggerTimingInsteadOf
	}
	if tgtype&triggerTypeBefore != 0 {
		return TriggerTimingBefore
	}
	// If neither BEFORE nor INSTEAD, then it's AFTER
	return TriggerTimingAfter
}

// decodeTriggerEvents decodes trigger events from pg_trigger.tgtype bitmask
func (i *Inspector) decodeTriggerEvents(tgtype int16) []TriggerEvent {
	var events []TriggerEvent

	if tgtype&triggerTypeInsert != 0 {
		events = append(events, TriggerEventInsert)
	}
	if tgtype&triggerTypeUpdate != 0 {
		events = append(events, TriggerEventUpdate)
	}
	if tgtype&triggerTypeDelete != 0 {
		events = append(events, TriggerEventDelete)
	}
	if tgtype&triggerTypeTruncate != 0 {
		events = append(events, TriggerEventTruncate)
	}

	return events
}

// decodeTriggerLevel decodes trigger level from pg_trigger.tgtype bitmask
func (i *Inspector) decodeTriggerLevel(tgtype int16) TriggerLevel {
	if tgtype&triggerTypeRow != 0 {
		return TriggerLevelRow
	}
	return TriggerLevelStatement
}

func (i *Inspector) buildRLSPolicies(ctx context.Context, schema *IR, targetSchema string) error {
	// Get RLS enabled tables for the target schema
	rlsTables, err := i.queries.GetRLSTablesForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}

	// Mark tables as RLS enabled/forced
	for _, rlsTable := range rlsTables {
		dbSchema := schema.getOrCreateSchema(rlsTable.Schemaname)
		if table, exists := dbSchema.Tables[rlsTable.Tablename]; exists {
			// Query filters by rowsecurity = true, so this is always true
			table.RLSEnabled = true
			table.RLSForced = rlsTable.Rowforced
		}
	}

	// Get RLS policies for the target schema
	policies, err := i.queries.GetRLSPoliciesForSchema(ctx, targetSchema)
	if err != nil {
		return err
	}

	// Process policies
	for _, policyRow := range policies {
		schemaName := policyRow.Schemaname
		tableName := policyRow.Tablename
		policyName := policyRow.Policyname

		var pCommand PolicyCommand
		if policyRow.Cmd.Valid {
			switch policyRow.Cmd.String {
			case "SELECT":
				pCommand = PolicyCommandSelect
			case "INSERT":
				pCommand = PolicyCommandInsert
			case "UPDATE":
				pCommand = PolicyCommandUpdate
			case "DELETE":
				pCommand = PolicyCommandDelete
			case "ALL":
				pCommand = PolicyCommandAll
			default:
				pCommand = PolicyCommandAll
			}
		} else {
			pCommand = PolicyCommandAll
		}

		// Determine if policy is permissive
		permissive := policyRow.Permissive == "PERMISSIVE"

		policy := &RLSPolicy{
			Schema:     schemaName,
			Table:      tableName,
			Name:       policyName,
			Command:    pCommand,
			Permissive: permissive,
			Roles:      policyRow.Roles,
		}

		if policyRow.Qual.Valid {
			policy.Using = policyRow.Qual.String
		}

		if policyRow.WithCheck.Valid {
			policy.WithCheck = policyRow.WithCheck.String
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		if table, exists := dbSchema.Tables[tableName]; exists {
			table.Policies[policyName] = policy
		}
	}

	return nil
}

func (i *Inspector) buildTypes(ctx context.Context, schema *IR, targetSchema string) error {
	types, err := i.queries.GetTypesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Get domains
	domains, err := i.queries.GetDomainsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Get domain constraints
	domainConstraints, err := i.queries.GetDomainConstraintsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Get range types
	rangeTypes, err := i.queries.GetRangeTypesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Get enum values for ENUM types
	enumValues, err := i.queries.GetEnumValuesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Get columns for composite types
	compositeColumns, err := i.queries.GetCompositeTypeColumnsForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	// Create maps for efficient lookup
	enumValuesMap := make(map[string][]string)
	compositeColumnsMap := make(map[string][]*TypeColumn)
	domainConstraintsMap := make(map[string][]*DomainConstraint)

	// Process enum values
	for _, enumVal := range enumValues {
		key := fmt.Sprintf("%s.%s", enumVal.TypeSchema, enumVal.TypeName)
		enumValuesMap[key] = append(enumValuesMap[key], enumVal.EnumValue)
	}

	// Process composite columns
	for _, col := range compositeColumns {
		key := fmt.Sprintf("%s.%s", col.TypeSchema, col.TypeName)
		position := i.safeInterfaceToInt(col.ColumnPosition, 0)

		dataType := ""
		if col.ColumnType.Valid {
			dataType = col.ColumnType.String
		}

		typeCol := &TypeColumn{
			Name:     col.ColumnName,
			DataType: dataType,
			Position: position,
		}

		compositeColumnsMap[key] = append(compositeColumnsMap[key], typeCol)
	}

	// Process domain constraints
	for _, constraint := range domainConstraints {
		key := fmt.Sprintf("%s.%s", i.safeInterfaceToString(constraint.DomainSchema), i.safeInterfaceToString(constraint.DomainName))
		constraintName := i.safeInterfaceToString(constraint.ConstraintName)
		constraintDef := i.safeInterfaceToString(constraint.ConstraintDefinition)

		// Skip NOT NULL constraints as they are already captured in the NotNull boolean field
		if constraintDef == "NOT NULL" {
			continue
		}

		domainConstraint := &DomainConstraint{
			Name:       constraintName,
			Definition: constraintDef,
		}

		domainConstraintsMap[key] = append(domainConstraintsMap[key], domainConstraint)
	}

	// Create types
	for _, t := range types {
		schemaName := t.TypeSchema
		typeName := t.TypeName
		typeKindStr := ""
		if t.TypeKind.Valid {
			typeKindStr = t.TypeKind.String
		}
		typeKind := TypeKind(typeKindStr)
		comment := ""
		if t.TypeComment.Valid {
			comment = t.TypeComment.String
		}

		// Check if type should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreType(typeName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		customType := &Type{
			Schema:  schemaName,
			Name:    typeName,
			Kind:    typeKind,
			Comment: comment,
		}

		key := fmt.Sprintf("%s.%s", schemaName, typeName)

		switch typeKind {
		case TypeKindEnum:
			customType.EnumValues = enumValuesMap[key]
		case TypeKindComposite:
			customType.Columns = compositeColumnsMap[key]
		}

		dbSchema.SetType(typeName, customType)
	}

	// Create domains
	for _, d := range domains {
		schemaName := i.safeInterfaceToString(d.DomainSchema)
		domainName := i.safeInterfaceToString(d.DomainName)
		baseType := i.safeInterfaceToString(d.BaseType)
		notNull := i.safeInterfaceToBool(d.NotNull, false)
		defaultValue := i.safeInterfaceToString(d.DefaultValue)
		comment := ""
		if d.DomainComment.Valid {
			comment = d.DomainComment.String
		}

		// Check if domain (type) should be ignored
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreType(domainName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(schemaName)

		key := fmt.Sprintf("%s.%s", schemaName, domainName)
		constraints := domainConstraintsMap[key]

		domainType := &Type{
			Schema:      schemaName,
			Name:        domainName,
			Kind:        TypeKindDomain,
			Comment:     comment,
			BaseType:    baseType,
			Collation:   i.safeInterfaceToString(d.DomainCollation),
			NotNull:     notNull,
			Default:     defaultValue,
			Constraints: constraints,
		}

		dbSchema.SetType(domainName, domainType)
	}

	// Create range types. The auto-created multirange and array types are not
	// types of their own: they are dropped with the range and never listed.
	for _, r := range rangeTypes {
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreType(r.TypeName) {
			continue
		}

		dbSchema := schema.getOrCreateSchema(r.TypeSchema)
		dbSchema.SetType(r.TypeName, &Type{
			Schema:             r.TypeSchema,
			Name:               r.TypeName,
			Kind:               TypeKindRange,
			Comment:            r.TypeComment.String,
			Subtype:            r.Subtype.String,
			SubtypeOpclass:     r.SubtypeOpclass.String,
			Collation:          r.Collation.String,
			Canonical:          r.Canonical.String,
			SubtypeDiff:        r.SubtypeDiff.String,
			MultirangeTypeName: r.MultirangeTypeName.String,
		})
	}

	return nil
}

// Helper methods

// pgCatalogTriggerFunctions contains the hard-coded list of built-in PostgreSQL trigger functions
// that exist in the pg_catalog schema. These functions should always be schema-qualified
// to maintain consistency between parser and inspector outputs.
var pgCatalogTriggerFunctions = map[string]bool{
	"suppress_redundant_updates_trigger": true,
	"tsvector_update_trigger":            true,
	"tsvector_update_trigger_column":     true,
}

func (i *Inspector) extractFunctionFromStatement(statement string) string {
	// Extract complete function call from "EXECUTE FUNCTION function_name(...)"
	if strings.Contains(statement, "EXECUTE FUNCTION ") {
		parts := strings.Split(statement, "EXECUTE FUNCTION ")
		if len(parts) > 1 {
			funcPart := strings.TrimSpace(parts[1])

			// Check if this is a pg_catalog built-in function that needs schema qualification
			if needsSchemaQualification := i.shouldAddPgCatalogPrefix(funcPart); needsSchemaQualification {
				// Add pg_catalog prefix if it's missing
				if !strings.HasPrefix(funcPart, "pg_catalog.") {
					funcPart = "pg_catalog." + funcPart
				}
			}

			// Return the complete function call including parameters
			return funcPart
		}
	}
	return statement
}

// shouldAddPgCatalogPrefix determines if a function name should be prefixed with pg_catalog.
// It extracts the base function name and checks if it's in the list of built-in trigger functions.
func (i *Inspector) shouldAddPgCatalogPrefix(funcCall string) bool {
	// Extract just the function name (before the opening parenthesis)
	funcName := funcCall
	if parenIndex := strings.Index(funcCall, "("); parenIndex != -1 {
		funcName = funcCall[:parenIndex]
	}

	// Remove any existing schema qualification to get the base name
	if dotIndex := strings.LastIndex(funcName, "."); dotIndex != -1 {
		funcName = funcName[dotIndex+1:]
	}

	// Check if it's a pg_catalog built-in function
	return pgCatalogTriggerFunctions[funcName]
}

// validateSchema checks that the schema exists and records its quoted name.
func (i *Inspector) validateSchema(ctx context.Context, schemaName string, quotedName *string) error {
	query := `
		SELECT pg_catalog.quote_ident(schema_name)
		FROM information_schema.schemata 
		WHERE schema_name = $1
		  AND schema_name NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
		  AND schema_name NOT LIKE 'pg_temp_%'
		  AND schema_name NOT LIKE 'pg_toast_temp_%'`

	err := i.db.QueryRowContext(ctx, query, schemaName).Scan(quotedName)
	if err == sql.ErrNoRows {
		return fmt.Errorf("schema '%s' does not exist in the database", schemaName)
	}
	if err != nil {
		return fmt.Errorf("failed to check if schema '%s' exists: %w", schemaName, err)
	}

	return nil
}

// buildPrivileges retrieves explicit privilege grants for objects in the schema
func (i *Inspector) buildPrivileges(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.queries.GetPrivilegesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return fmt.Errorf("failed to query privileges: %w", err)
	}

	// Group privileges by (object_type, object_name, grantee, is_grantable)
	type privKey struct {
		ObjectType      string
		ObjectName      string
		Grantee         string
		WithGrantOption bool
	}

	grouped := make(map[privKey][]string)

	for _, row := range rows {
		objectName := row.ObjectName.String
		objectType := row.ObjectType.String
		privilegeType := row.PrivilegeType.String

		// Routine privilege signatures are rendered directly in SQL (see
		// GetPrivilegesForSchema), so they never go through
		// stripSameSchemaPrefix the way parseParametersFromSignature does. Strip it
		// here too: routine's own schema always, plus managedSchema's extension-member
		// types specifically (stripExtensionMemberTypeQualifiers is itself scoped to
		// managedSchema - see its comment and stripSameSchemaPrefix's for why a
		// genuinely cross-schema or non-member privilege signature must keep its
		// qualifier).
		if objectType == "FUNCTION" || objectType == "PROCEDURE" || objectType == "AGGREGATE" {
			objectName = stripSchemaQualifiersKeeping(objectName, targetSchema, i.shadowedTypes)
			objectName = i.stripExtensionMemberTypeQualifiers(objectName)
		}
		owner := row.Owner.String
		isGrantable := row.IsGrantable.Valid && row.IsGrantable.Bool

		// The query resolves the grantee ("PUBLIC" for the public pseudo-role);
		// an empty name means the role no longer exists, so skip the privilege.
		grantee := row.GranteeName.String
		if grantee == "" {
			continue
		}

		// Skip owner grants (owners implicitly have all privileges)
		if grantee == owner {
			continue
		}

		// Skip privileges for ignored grantees
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnorePrivilege(grantee) {
			continue
		}

		// Skip privileges for ignored objects (e.g., ignored functions should have their privileges ignored too)
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnorePrivilegeByObjectType(objectName, objectType) {
			continue
		}

		// Check for default PUBLIC grants that should be excluded
		if grantee == "PUBLIC" {
			if (objectType == "FUNCTION" || objectType == "PROCEDURE" || objectType == "AGGREGATE") && privilegeType == "EXECUTE" {
				// Skip default PUBLIC EXECUTE on routines.
				continue
			}
			if objectType == "TYPE" && privilegeType == "USAGE" {
				// Default PUBLIC USAGE on types - skip
				continue
			}
		}

		key := privKey{
			ObjectType:      objectType,
			ObjectName:      objectName,
			Grantee:         grantee,
			WithGrantOption: isGrantable,
		}

		grouped[key] = append(grouped[key], privilegeType)
	}

	// Convert to Privilege structs
	var privileges []*Privilege
	for key, privs := range grouped {
		// Sort privileges for deterministic output
		sort.Strings(privs)

		var objType PrivilegeObjectType
		switch key.ObjectType {
		case "TABLE":
			objType = PrivilegeObjectTypeTable
		case "VIEW":
			objType = PrivilegeObjectTypeView
		case "SEQUENCE":
			objType = PrivilegeObjectTypeSequence
		case "FUNCTION":
			objType = PrivilegeObjectTypeFunction
		case "AGGREGATE":
			objType = PrivilegeObjectTypeAggregate
		case "PROCEDURE":
			objType = PrivilegeObjectTypeProcedure
		case "TYPE":
			objType = PrivilegeObjectTypeType
		default:
			continue
		}

		p := &Privilege{
			ObjectType:      objType,
			ObjectName:      key.ObjectName,
			Grantee:         key.Grantee,
			Privileges:      privs,
			WithGrantOption: key.WithGrantOption,
		}
		privileges = append(privileges, p)
	}

	// Sort for deterministic output
	sort.Slice(privileges, func(i, j int) bool {
		if privileges[i].ObjectType != privileges[j].ObjectType {
			return privileges[i].ObjectType < privileges[j].ObjectType
		}
		if privileges[i].ObjectName != privileges[j].ObjectName {
			return privileges[i].ObjectName < privileges[j].ObjectName
		}
		return privileges[i].Grantee < privileges[j].Grantee
	})

	// Now check for revoked default privileges (routines/types where PUBLIC has no access)
	revokedDefaults, err := i.buildRevokedDefaultPrivileges(ctx, targetSchema)
	if err != nil {
		return fmt.Errorf("failed to build revoked default privileges: %w", err)
	}

	// Assign to schema
	s, ok := schema.GetSchema(targetSchema)
	if ok {
		s.Privileges = privileges
		s.RevokedDefaultPrivileges = revokedDefaults
	}

	return nil
}

// buildRevokedDefaultPrivileges finds objects where default PUBLIC grants have been explicitly revoked
func (i *Inspector) buildRevokedDefaultPrivileges(ctx context.Context, targetSchema string) ([]*RevokedDefaultPrivilege, error) {
	rows, err := i.queries.GetRevokedDefaultPrivilegesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("failed to query revoked default privileges: %w", err)
	}

	var revoked []*RevokedDefaultPrivilege
	for _, row := range rows {
		objectName := row.ObjectName.String
		objectType := row.ObjectType.String

		if objectType == "FUNCTION" || objectType == "PROCEDURE" || objectType == "AGGREGATE" {
			objectName = i.stripSameSchemaPrefixFromList(objectName, targetSchema)
		}

		// Skip revoked default privileges for ignored objects
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnorePrivilegeByObjectType(objectName, objectType) {
			continue
		}

		var objType PrivilegeObjectType
		var privs []string
		switch objectType {
		case "FUNCTION", "PROCEDURE", "AGGREGATE":
			objType = PrivilegeObjectType(objectType)
			privs = []string{"EXECUTE"}
		case "TYPE":
			objType = PrivilegeObjectTypeType
			privs = []string{"USAGE"}
		default:
			continue
		}

		r := &RevokedDefaultPrivilege{
			ObjectType: objType,
			ObjectName: objectName,
			Privileges: privs,
		}
		revoked = append(revoked, r)
	}

	return revoked, nil
}

// buildDefaultPrivileges retrieves default privileges for the schema
func (i *Inspector) buildDefaultPrivileges(ctx context.Context, schema *IR, targetSchema string) error {
	privileges, err := i.queries.GetDefaultPrivilegesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return err
	}

	if len(privileges) == 0 {
		return nil
	}

	// Group privileges by (owner_role, object_type, grantee, is_grantable)
	type privKey struct {
		OwnerRole       string
		ObjectType      string
		Grantee         string
		WithGrantOption bool
	}

	grouped := make(map[privKey][]string)
	for _, p := range privileges {
		if !p.OwnerRole.Valid || !p.ObjectType.Valid || !p.Grantee.Valid || !p.PrivilegeType.Valid {
			continue
		}

		// Skip default privileges for ignored grantees
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnoreDefaultPrivilege(p.Grantee.String) {
			continue
		}

		key := privKey{
			OwnerRole:       p.OwnerRole.String,
			ObjectType:      p.ObjectType.String,
			Grantee:         p.Grantee.String,
			WithGrantOption: p.IsGrantable.Valid && p.IsGrantable.Bool,
		}

		grouped[key] = append(grouped[key], p.PrivilegeType.String)
	}

	// Convert to DefaultPrivilege structs
	var defaultPrivileges []*DefaultPrivilege
	for key, privs := range grouped {
		// Sort privileges for deterministic IR output
		sort.Strings(privs)
		dp := &DefaultPrivilege{
			OwnerRole:       key.OwnerRole,
			ObjectType:      DefaultPrivilegeObjectType(key.ObjectType),
			Grantee:         key.Grantee,
			Privileges:      privs,
			WithGrantOption: key.WithGrantOption,
		}
		defaultPrivileges = append(defaultPrivileges, dp)
	}

	// Sort for deterministic output (by owner_role, then object_type, then grantee)
	sort.Slice(defaultPrivileges, func(i, j int) bool {
		if defaultPrivileges[i].OwnerRole != defaultPrivileges[j].OwnerRole {
			return defaultPrivileges[i].OwnerRole < defaultPrivileges[j].OwnerRole
		}
		if defaultPrivileges[i].ObjectType != defaultPrivileges[j].ObjectType {
			return defaultPrivileges[i].ObjectType < defaultPrivileges[j].ObjectType
		}
		return defaultPrivileges[i].Grantee < defaultPrivileges[j].Grantee
	})

	// Assign to schema
	s, ok := schema.GetSchema(targetSchema)
	if ok {
		s.DefaultPrivileges = defaultPrivileges
	}

	return nil
}

// Helper functions for safe type conversion from interface{}

func (i *Inspector) safeInterfaceToString(val interface{}) string {
	if val == nil {
		return ""
	}
	if sqlVal, ok := val.(sql.NullString); ok {
		if sqlVal.Valid {
			return sqlVal.String
		}
		return ""
	}
	return fmt.Sprintf("%s", val)
}

func (i *Inspector) safeInterfaceToInt(val interface{}, defaultVal int) int {
	if val == nil {
		return defaultVal
	}
	if sqlVal, ok := val.(sql.NullInt64); ok {
		if sqlVal.Valid {
			return int(sqlVal.Int64)
		}
		return defaultVal
	}
	if intVal, ok := val.(int64); ok {
		return int(intVal)
	}
	if intVal, ok := val.(int32); ok {
		return int(intVal)
	}
	if intVal, ok := val.(int); ok {
		return intVal
	}
	return defaultVal
}

func (i *Inspector) safeInterfaceToInt64OK(val interface{}) (int64, bool) {
	if val == nil {
		return 0, false
	}
	if sqlVal, ok := val.(sql.NullInt64); ok {
		return sqlVal.Int64, sqlVal.Valid
	}
	if sqlVal, ok := val.(sql.NullString); ok {
		if !sqlVal.Valid {
			return 0, false
		}
		if parsedVal, err := strconv.ParseInt(sqlVal.String, 10, 64); err == nil {
			return parsedVal, true
		}
		return 0, false
	}
	if intVal, ok := val.(int64); ok {
		return intVal, true
	}
	if intVal, ok := val.(int32); ok {
		return int64(intVal), true
	}
	if intVal, ok := val.(int); ok {
		return int64(intVal), true
	}
	// Handle string/byte types (information_schema returns numeric values as strings)
	if strVal, ok := val.(string); ok {
		if parsedVal, err := strconv.ParseInt(strVal, 10, 64); err == nil {
			return parsedVal, true
		}
	}
	if byteVal, ok := val.([]byte); ok {
		if parsedVal, err := strconv.ParseInt(string(byteVal), 10, 64); err == nil {
			return parsedVal, true
		}
	}
	return 0, false
}

func (i *Inspector) safeInterfaceToInt64(val interface{}, defaultVal int64) int64 {
	if v, ok := i.safeInterfaceToInt64OK(val); ok {
		return v
	}
	return defaultVal
}

func (i *Inspector) safeInterfaceToBool(val interface{}, defaultVal bool) bool {
	if val == nil {
		return defaultVal
	}
	if sqlVal, ok := val.(sql.NullBool); ok {
		if sqlVal.Valid {
			return sqlVal.Bool
		}
		return defaultVal
	}
	if boolVal, ok := val.(bool); ok {
		return boolVal
	}
	if strVal := i.safeInterfaceToString(val); strVal != "" {
		return strVal == "YES" || strVal == "true" || strVal == "t"
	}
	return defaultVal
}

// getSequenceMaxValueForType returns the default maximum value for a sequence based on its data type
func getSequenceMaxValueForType(dataType string) int64 {
	switch dataType {
	case "smallint":
		return smallintMaxValue
	case "integer":
		return integerMaxValue
	default:
		// bigint is the default for sequences when no type is specified
		return bigintMaxValue
	}
}

// buildColumnPrivileges retrieves column-level privilege grants for the schema
func (i *Inspector) buildColumnPrivileges(ctx context.Context, schema *IR, targetSchema string) error {
	rows, err := i.queries.GetColumnPrivilegesForSchema(ctx, sql.NullString{String: targetSchema, Valid: true})
	if err != nil {
		return fmt.Errorf("failed to query column privileges: %w", err)
	}

	// Group by (table, grantee, privilege_type, is_grantable) to collect columns
	// Then further group by column set to combine privilege types
	type colPrivKey struct {
		TableName       string
		Grantee         string
		WithGrantOption bool
	}

	// First, collect all column->privileges for each (table, grantee, grant_option)
	type columnPrivs struct {
		Columns    map[string][]string // column_name -> []privilege_type
		Privileges map[string]bool     // unique privilege types
	}
	grouped := make(map[colPrivKey]*columnPrivs)

	for _, row := range rows {
		tableName := row.TableName
		columnName := row.ColumnName
		privilegeType := row.PrivilegeType.String
		isGrantable := row.IsGrantable.Valid && row.IsGrantable.Bool

		// The query resolves the grantee ("PUBLIC" for the public pseudo-role);
		// an empty name means the role no longer exists, so skip the privilege.
		grantee := row.GranteeName.String
		if grantee == "" {
			continue
		}

		// Skip column privileges for ignored grantees
		if i.ignoreConfig != nil && i.ignoreConfig.ShouldIgnorePrivilege(grantee) {
			continue
		}

		// Skip column privileges for ignored tables/views
		if i.ignoreConfig != nil && (i.ignoreConfig.ShouldIgnoreTable(tableName) || i.ignoreConfig.ShouldIgnoreView(tableName)) {
			continue
		}

		key := colPrivKey{
			TableName:       tableName,
			Grantee:         grantee,
			WithGrantOption: isGrantable,
		}

		if grouped[key] == nil {
			grouped[key] = &columnPrivs{
				Columns:    make(map[string][]string),
				Privileges: make(map[string]bool),
			}
		}

		grouped[key].Columns[columnName] = append(grouped[key].Columns[columnName], privilegeType)
		grouped[key].Privileges[privilegeType] = true
	}

	// Convert to ColumnPrivilege structs
	// Group columns that have the same set of privileges
	var columnPrivileges []*ColumnPrivilege
	for key, cp := range grouped {
		// For each unique set of privileges, collect columns that have exactly those privileges
		// First, normalize: for each column, get its sorted privilege set as a key
		privSetToColumns := make(map[string][]string)
		for col, privs := range cp.Columns {
			sort.Strings(privs)
			privKey := strings.Join(privs, ",")
			privSetToColumns[privKey] = append(privSetToColumns[privKey], col)
		}

		// Create a ColumnPrivilege for each unique privilege set
		for privKey, cols := range privSetToColumns {
			sort.Strings(cols) // Sort columns for deterministic output
			privs := strings.Split(privKey, ",")

			p := &ColumnPrivilege{
				TableName:       key.TableName,
				Columns:         cols,
				Grantee:         key.Grantee,
				Privileges:      privs,
				WithGrantOption: key.WithGrantOption,
			}
			columnPrivileges = append(columnPrivileges, p)
		}
	}

	// Sort for deterministic output
	sort.Slice(columnPrivileges, func(i, j int) bool {
		if columnPrivileges[i].TableName != columnPrivileges[j].TableName {
			return columnPrivileges[i].TableName < columnPrivileges[j].TableName
		}
		// Sort by first column name for determinism
		iCols := strings.Join(columnPrivileges[i].Columns, ",")
		jCols := strings.Join(columnPrivileges[j].Columns, ",")
		if iCols != jCols {
			return iCols < jCols
		}
		return columnPrivileges[i].Grantee < columnPrivileges[j].Grantee
	})

	// Assign to schema
	s, ok := schema.GetSchema(targetSchema)
	if ok {
		s.ColumnPrivileges = columnPrivileges
	}

	return nil
}
