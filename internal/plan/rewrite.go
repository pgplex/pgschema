package plan

import (
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
)

// RewriteStep represents a single step in a rewrite operation
type RewriteStep struct {
	SQL                 string     `json:"sql,omitempty"`
	CanRunInTransaction bool       `json:"can_run_in_transaction"`
	Directive           *Directive `json:"directive,omitempty"`
	// RequiresIsolation forces this step into its own execution group, i.e. its
	// own implicit transaction. VALIDATE CONSTRAINT steps require this: the
	// preceding ADD ... NOT VALID must commit before validation runs, otherwise
	// the strong lock taken by ADD is held through the validation table scan
	// and the rewrite loses its online property.
	RequiresIsolation bool `json:"-"`
}

// generateRewrite generates rewrite steps for a diff if online operations are enabled.
// targetMajorVersion is the target database's PostgreSQL major version (0 if unknown);
// version-gated rewrites fall back to the portable pattern when it is below the
// required version or unknown. currentIR is the target database's current state
// (nil-safe); rewrites consult it to pick constraint names that don't collide
// with existing constraints, including ones invisible to the IR.
func generateRewrite(d diff.Diff, newlyCreatedTables map[string]bool, newlyCreatedMaterializedViews map[string]bool, targetMajorVersion int, currentIR *ir.IR) []RewriteStep {
	// Dispatch to specific rewrite generators based on diff type and source
	switch d.Type {
	case diff.DiffTypeTableIndex:
		switch d.Operation {
		case diff.DiffOperationCreate:
			if index, ok := d.Source.(*ir.Index); ok {
				// Skip rewrite for indexes on newly created tables
				tableKey := diff.Path(index.Schema, index.Table)
				if newlyCreatedTables[tableKey] {
					return nil // No rewrite needed for indexes on new tables
				}
				return generateIndexRewrite(index)
			}
		case diff.DiffOperationAlter:
			// For index changes, the source might be an IndexDiff or could be an Index for replacement
			if indexDiff, ok := d.Source.(*diff.IndexDiff); ok {
				return generateIndexChangeRewrite(indexDiff)
			} else if index, ok := d.Source.(*ir.Index); ok {
				// This handles index replacements where the source is the new index
				return generateIndexChangeRewriteFromIndex(index)
			}
		}
	case diff.DiffTypeMaterializedViewIndex:
		switch d.Operation {
		case diff.DiffOperationCreate:
			if index, ok := d.Source.(*ir.Index); ok {
				// Skip rewrite for indexes on newly created materialized views
				mvKey := diff.Path(index.Schema, index.Table)
				if newlyCreatedMaterializedViews[mvKey] {
					return nil // No rewrite needed for indexes on new materialized views
				}
				return generateIndexRewrite(index)
			}
		case diff.DiffOperationAlter:
			// For index changes, handle similarly to table indexes
			if indexDiff, ok := d.Source.(*diff.IndexDiff); ok {
				return generateIndexChangeRewrite(indexDiff)
			} else if index, ok := d.Source.(*ir.Index); ok {
				// This handles index replacements where the source is the new index
				return generateIndexChangeRewriteFromIndex(index)
			}
		}
	case diff.DiffTypeTableConstraint:
		if d.Operation == diff.DiffOperationCreate {
			if constraint, ok := d.Source.(*ir.Constraint); ok {
				// Skip rewrite for constraints on newly created tables
				tableKey := diff.Path(constraint.Schema, constraint.Table)
				if newlyCreatedTables[tableKey] {
					return nil // No rewrite needed for constraints on new tables
				}
				switch constraint.Type {
				case ir.ConstraintTypeCheck:
					return generateConstraintRewrite(constraint)
				case ir.ConstraintTypeForeignKey:
					return generateForeignKeyRewrite(constraint)
				}
			}
		}
	case diff.DiffTypeTableColumn:
		if d.Operation == diff.DiffOperationAlter {
			if columnDiff, ok := d.Source.(*diff.ColumnDiff); ok {
				// Check if this is a NOT NULL addition AND this specific statement is for SET NOT NULL
				// Multiple statements can be generated from the same ColumnDiff (e.g., SET NOT NULL + SET DEFAULT),
				// so we must only rewrite the statement that actually contains SET NOT NULL
				// Keep a new partition column and its overrides together. An
				// isolated validation could commit ADD COLUMN or a DETACH
				// earlier in the same group before the override succeeds.
				if !columnDiff.AddedByPartitionParent && columnDiff.Old.IsNullable && !columnDiff.New.IsNullable {
					// Verify this diff's SQL actually contains SET NOT NULL
					for _, stmt := range d.Statements {
						if strings.Contains(stmt.SQL, "SET NOT NULL") {
							return generateColumnNotNullRewrite(columnDiff, d.Path, targetMajorVersion, currentIR)
						}
					}
				}
				// A pending VALIDATE CONSTRAINT for a NOT VALID NOT NULL constraint
				// (issue #564) must run in its own transaction like every other
				// VALIDATE step, so the scan is not batched with lock-taking DDL.
				if !columnDiff.New.IsNullable && columnDiff.Old.InvalidNotNullConstraint != "" {
					for _, stmt := range d.Statements {
						if strings.Contains(stmt.SQL, "VALIDATE CONSTRAINT") {
							return []RewriteStep{{
								SQL:                 stmt.SQL,
								CanRunInTransaction: true,
								RequiresIsolation:   true,
							}}
						}
					}
				}
				// Check if identity is being added or changed on an existing column
				// This includes: adding identity, or changing identity generation (drop + re-add)
				if columnDiff.New.Identity != nil {
					// Verify this diff's SQL actually contains ADD GENERATED
					for _, stmt := range d.Statements {
						if strings.Contains(stmt.SQL, "ADD GENERATED") {
							return generateColumnIdentityRewrite(columnDiff, d.Path)
						}
					}
				}
			}
		}
	}

	return nil
}

// generateIndexRewrite generates rewrite steps for CREATE INDEX operations
func generateIndexRewrite(index *ir.Index) []RewriteStep {
	// PostgreSQL rejects CREATE INDEX CONCURRENTLY on partitioned parents
	// (SQLSTATE 0A000). Fall back to the canonical synchronous CREATE INDEX
	// (returning nil here makes the plan emit the non-concurrent statement).
	if index.IsPartitioned {
		return nil
	}

	// Generate concurrent SQL
	concurrentSQL := generateIndexSQL(index, true) // With CONCURRENTLY
	waitSQL := generateIndexWaitQueryWithName(index.Schema, index.Name)

	return []RewriteStep{
		{
			SQL:                 concurrentSQL,
			CanRunInTransaction: false, // CONCURRENTLY cannot run in transaction
		},
		{
			SQL:                 waitSQL,
			CanRunInTransaction: true,
			Directive: &Directive{
				Type:    DirectiveTypeWait,
				Message: fmt.Sprintf("Creating index %s", index.Name),
			},
		},
	}
}

// generateIndexChangeRewriteFromIndex generates rewrite steps for index replacement when source is new index
func generateIndexChangeRewriteFromIndex(index *ir.Index) []RewriteStep {
	// PostgreSQL rejects CREATE INDEX CONCURRENTLY on partitioned parents
	// (SQLSTATE 0A000). Fall back to the canonical synchronous DROP/CREATE
	// (returning nil here makes the plan emit the non-concurrent statements).
	if index.IsPartitioned {
		return nil
	}

	// For index replacements, we need to create new index, wait, drop old, rename
	tempIndexName := diff.OnlineIndexTempName(index.Name)

	// Create temporary index with new definition
	tempIndex := *index
	tempIndex.Name = tempIndexName
	concurrentSQL := generateIndexSQL(&tempIndex, true)
	waitSQL := generateIndexWaitQueryWithName(index.Schema, tempIndexName)

	// Drop old index and rename new one. Use IF EXISTS because a same-plan
	// DROP COLUMN step may already have implicitly dropped this index
	// (PostgreSQL drops indexes that depend on a dropped column), which
	// would otherwise make this bare DROP INDEX fail with SQLSTATE 42704.
	// Mirrors internal/diff/index.go's non-online DROP INDEX IF EXISTS.
	// See issue #509 / #384.
	dropSQL := fmt.Sprintf("DROP INDEX IF EXISTS %s;", ir.QuoteIdentifier(index.Name))
	renameSQL := fmt.Sprintf("ALTER INDEX %s RENAME TO %s;", ir.QuoteIdentifier(tempIndexName), ir.QuoteIdentifier(index.Name))

	return []RewriteStep{
		{
			SQL:                 concurrentSQL,
			CanRunInTransaction: false,
		},
		{
			SQL:                 waitSQL,
			CanRunInTransaction: true,
			Directive: &Directive{
				Type:    DirectiveTypeWait,
				Message: fmt.Sprintf("Creating index %s", tempIndexName),
			},
		},
		{
			SQL:                 dropSQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 renameSQL,
			CanRunInTransaction: true,
		},
	}
}

// generateIndexChangeRewrite generates rewrite steps for index modifications
func generateIndexChangeRewrite(indexDiff *diff.IndexDiff) []RewriteStep {
	// A valid candidate from an earlier rewrite already holds the desired
	// definition. The canonical DROP/RENAME pair adopts it; a fresh concurrent
	// build would only repeat the finished work. (#672)
	if indexDiff.ReusedCandidate != "" {
		return nil
	}

	// An invalid index whose definition already matches is rebuilt in place
	// by the canonical REINDEX INDEX CONCURRENTLY, in its own group because it
	// cannot run inside a transaction. (#598)
	if indexDiff.InvalidRebuild {
		return []RewriteStep{{
			SQL:                 fmt.Sprintf("REINDEX INDEX CONCURRENTLY %s;", ir.QuoteIdentifier(indexDiff.New.Name)),
			CanRunInTransaction: false,
		}}
	}

	// PostgreSQL rejects CREATE INDEX CONCURRENTLY on partitioned parents
	// (SQLSTATE 0A000). Fall back to the canonical synchronous DROP/CREATE
	// (returning nil here makes the plan emit the non-concurrent statements).
	if indexDiff.New.IsPartitioned {
		return nil
	}

	// For index changes, we need to create new index, wait, drop old, rename
	tempIndexName := diff.OnlineIndexTempName(indexDiff.New.Name)

	// Create temporary index with new definition
	tempIndex := *indexDiff.New
	tempIndex.Name = tempIndexName
	concurrentSQL := generateIndexSQL(&tempIndex, true)
	waitSQL := generateIndexWaitQueryWithName(indexDiff.New.Schema, tempIndexName)

	// Drop old index and rename new one. Use IF EXISTS because a same-plan
	// DROP COLUMN step may already have implicitly dropped this index
	// (PostgreSQL drops indexes that depend on a dropped column), which
	// would otherwise make this bare DROP INDEX fail with SQLSTATE 42704.
	// Mirrors internal/diff/index.go's non-online DROP INDEX IF EXISTS.
	// See issue #509 / #384.
	dropSQL := fmt.Sprintf("DROP INDEX IF EXISTS %s;", ir.QuoteIdentifier(indexDiff.Old.Name))
	renameSQL := fmt.Sprintf("ALTER INDEX %s RENAME TO %s;", ir.QuoteIdentifier(tempIndexName), ir.QuoteIdentifier(indexDiff.New.Name))

	return []RewriteStep{
		{
			SQL:                 concurrentSQL,
			CanRunInTransaction: false,
		},
		{
			SQL:                 waitSQL,
			CanRunInTransaction: true,
			Directive: &Directive{
				Type:    DirectiveTypeWait,
				Message: fmt.Sprintf("Creating index %s", tempIndexName),
			},
		},
		{
			SQL:                 dropSQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 renameSQL,
			CanRunInTransaction: true,
		},
	}
}

// generateConstraintRewrite generates rewrite steps for CHECK constraint operations
func generateConstraintRewrite(constraint *ir.Constraint) []RewriteStep {
	tableName := getTableNameWithSchema(constraint.Schema, constraint.Table)

	noInheritSuffix := ""
	if constraint.NoInherit {
		noInheritSuffix = " NO INHERIT"
	}
	notValidSQL := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s %s%s NOT VALID;",
		tableName, ir.QuoteIdentifier(constraint.Name), constraint.CheckClause, noInheritSuffix)
	validateSQL := fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;",
		tableName, ir.QuoteIdentifier(constraint.Name))

	return []RewriteStep{
		{
			SQL:                 notValidSQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 validateSQL,
			CanRunInTransaction: true,
			RequiresIsolation:   true,
		},
	}
}

// generateForeignKeyRewrite generates rewrite steps for FOREIGN KEY constraint operations
func generateForeignKeyRewrite(constraint *ir.Constraint) []RewriteStep {
	tableName := getTableNameWithSchema(constraint.Schema, constraint.Table)

	// Build foreign key clause
	var columnNames []string
	for _, col := range constraint.Columns {
		columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
	}
	if constraint.IsTemporal && len(columnNames) > 0 {
		columnNames[len(columnNames)-1] = "PERIOD " + columnNames[len(columnNames)-1]
	}

	var refColumnNames []string
	for _, col := range constraint.ReferencedColumns {
		refColumnNames = append(refColumnNames, ir.QuoteIdentifier(col.Name))
	}
	if constraint.IsTemporal && len(refColumnNames) > 0 {
		refColumnNames[len(refColumnNames)-1] = "PERIOD " + refColumnNames[len(refColumnNames)-1]
	}

	refTableName := getTableNameWithSchema(constraint.ReferencedSchema, constraint.ReferencedTable)

	fkClause := fmt.Sprintf("FOREIGN KEY (%s) REFERENCES %s (%s)",
		joinStrings(columnNames, ", "),
		refTableName,
		joinStrings(refColumnNames, ", "))

	if constraint.MatchFull {
		fkClause += " MATCH FULL"
	}

	// Add ON UPDATE/DELETE clauses if specified (in correct order)
	if constraint.UpdateRule != "" && constraint.UpdateRule != "NO ACTION" {
		fkClause += fmt.Sprintf(" ON UPDATE %s", constraint.UpdateRule)
	}
	if constraint.DeleteRule != "" && constraint.DeleteRule != "NO ACTION" {
		fkClause += fmt.Sprintf(" ON DELETE %s", constraint.DeleteRule)
		// SET NULL / SET DEFAULT column list (PG15+, issue #589)
		if len(constraint.DeleteSetColumns) > 0 {
			var setCols []string
			for _, col := range constraint.DeleteSetColumns {
				setCols = append(setCols, ir.QuoteIdentifier(col))
			}
			fkClause += fmt.Sprintf(" (%s)", joinStrings(setCols, ", "))
		}
	}

	// Add DEFERRABLE clauses if specified
	if constraint.Deferrable {
		fkClause += " DEFERRABLE"
		if constraint.InitiallyDeferred {
			fkClause += " INITIALLY DEFERRED"
		}
	}

	notValidSQL := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s %s NOT VALID;",
		tableName, ir.QuoteIdentifier(constraint.Name), fkClause)
	validateSQL := fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;",
		tableName, ir.QuoteIdentifier(constraint.Name))

	return []RewriteStep{
		{
			SQL:                 notValidSQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 validateSQL,
			CanRunInTransaction: true,
			RequiresIsolation:   true,
		},
	}
}

// generateColumnNotNullRewrite generates rewrite steps for SET NOT NULL operations
func generateColumnNotNullRewrite(_ *diff.ColumnDiff, path string, targetMajorVersion int, currentIR *ir.IR) []RewriteStep {
	// Parse path (schema.table.column) to extract schema, table, and column names
	parts := diff.SplitPath(path)
	if len(parts) != 3 {
		// Fallback: should not happen, but return empty if path format is unexpected
		return nil
	}

	schema := parts[0]
	table := parts[1]
	column := parts[2]

	tableName := getTableNameWithSchema(schema, table)
	quotedColumn := ir.QuoteIdentifier(column)

	// Constraint names already present on the table, including ones invisible
	// to the IR (e.g. a leftover CHECK (col IS NOT NULL) from a manual online
	// migration, which the inspector deliberately skips). The ADD CONSTRAINT
	// statements below must not reuse an occupied name or apply fails with
	// SQLSTATE 42710.
	takenNames := existingConstraintNames(currentIR, schema, table)

	// PostgreSQL 18+ supports invalid NOT NULL constraints natively, replacing
	// the four-step CHECK constraint dance with two statements and a single
	// ACCESS EXCLUSIVE acquisition. The constraint name matches what PostgreSQL
	// auto-generates for a NOT NULL column in CREATE TABLE, so the migrated
	// table converges with a freshly created one. The constraint is invisible
	// to the IR (the inspector tracks nullability via attnotnull and skips
	// contype='n' rows), so it causes no drift either way.
	if targetMajorVersion >= 18 {
		nativeConstraintName := chooseConstraintName(fmt.Sprintf("%s_%s_not_null", table, column), takenNames)
		addNotNullSQL := fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s NOT NULL %s NOT VALID;",
			tableName, ir.QuoteIdentifier(nativeConstraintName), quotedColumn)
		validateSQL := fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;",
			tableName, ir.QuoteIdentifier(nativeConstraintName))

		return []RewriteStep{
			{
				SQL:                 addNotNullSQL,
				CanRunInTransaction: true,
			},
			{
				SQL:                 validateSQL,
				CanRunInTransaction: true,
				RequiresIsolation:   true,
			},
		}
	}

	constraintName := chooseConstraintName(fmt.Sprintf("%s_not_null", column), takenNames)

	// Step 1: Add CHECK constraint with NOT VALID
	addConstraintSQL := fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s IS NOT NULL) NOT VALID;",
		tableName, ir.QuoteIdentifier(constraintName), quotedColumn)

	// Step 2: Validate the constraint
	validateConstraintSQL := fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;",
		tableName, ir.QuoteIdentifier(constraintName))

	// Step 3: Set column to NOT NULL
	setNotNullSQL := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL;",
		tableName, quotedColumn)

	// Step 4: Drop CHECK constraint
	dropConstraintSQL := fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;",
		tableName, ir.QuoteIdentifier(constraintName))

	return []RewriteStep{
		{
			SQL:                 addConstraintSQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 validateConstraintSQL,
			CanRunInTransaction: true,
			RequiresIsolation:   true,
		},
		{
			SQL:                 setNotNullSQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 dropConstraintSQL,
			CanRunInTransaction: true,
		},
	}
}

// generateColumnIdentityRewrite generates rewrite steps for ADD GENERATED AS IDENTITY operations
// It syncs the identity sequence with existing data to prevent conflicts
func generateColumnIdentityRewrite(columnDiff *diff.ColumnDiff, path string) []RewriteStep {
	// Parse path (schema.table.column) to extract schema, table, and column names
	parts := diff.SplitPath(path)
	if len(parts) != 3 {
		return nil
	}
	schema := parts[0]
	table := parts[1]
	column := parts[2]

	tableName := getTableNameWithSchema(schema, table)

	quotedColumn := ir.QuoteIdentifier(column)

	// Step 1: Add identity column
	addIdentitySQL := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s ADD %s;",
		tableName, quotedColumn, diff.FormatIdentityClause(columnDiff.New))

	// Step 2: Sync sequence with existing in-range rows while leaving empty
	// tables (or tables with only out-of-range rows) at their configured
	// START WITH and respecting direction and bounds.
	spec := diff.ResolveIdentitySequenceSpec(columnDiff.New)
	var setvalSQL string
	if spec.Ascending {
		whereClause := ""
		if spec.EffectiveMax < spec.TypeMax {
			whereClause = fmt.Sprintf(" WHERE %s <= %d", quotedColumn, spec.EffectiveMax)
		}
		setvalSQL = fmt.Sprintf("SELECT setval(pg_get_serial_sequence('%s', '%s'), MAX(%s), true) FROM %s%s HAVING MAX(%s) >= %d;",
			tableName, column, quotedColumn, tableName, whereClause, quotedColumn, spec.EffectiveStart)
	} else {
		whereClause := ""
		if spec.EffectiveMin > spec.TypeMin {
			whereClause = fmt.Sprintf(" WHERE %s >= %d", quotedColumn, spec.EffectiveMin)
		}
		setvalSQL = fmt.Sprintf("SELECT setval(pg_get_serial_sequence('%s', '%s'), MIN(%s), true) FROM %s%s HAVING MIN(%s) <= %d;",
			tableName, column, quotedColumn, tableName, whereClause, quotedColumn, spec.EffectiveStart)
	}

	return []RewriteStep{
		{
			SQL:                 addIdentitySQL,
			CanRunInTransaction: true,
		},
		{
			SQL:                 setvalSQL,
			CanRunInTransaction: true,
		},
	}
}

// generateIndexSQL generates CREATE INDEX statement
func generateIndexSQL(index *ir.Index, isConcurrent bool) string {
	var sql strings.Builder

	sql.WriteString("CREATE")
	if index.Type == ir.IndexTypeUnique {
		sql.WriteString(" UNIQUE")
	}
	sql.WriteString(" INDEX")
	if isConcurrent {
		sql.WriteString(" CONCURRENTLY")
	}
	sql.WriteString(" IF NOT EXISTS ")
	sql.WriteString(ir.QuoteIdentifier(index.Name))
	sql.WriteString(" ON ")

	tableName := getTableNameWithSchema(index.Schema, index.Table)
	sql.WriteString(tableName)

	if index.Method != "" && index.Method != "btree" {
		sql.WriteString(" USING ")
		sql.WriteString(index.Method)
	}

	sql.WriteString(" (")

	var columnParts []string
	for _, col := range index.Columns {
		part := col.Name
		if col.Collation != "" {
			part += " COLLATE " + ir.StripSchemaQualifiers(col.Collation, index.Schema)
		}
		if col.Operator != "" {
			part += " " + col.Operator
		}
		if col.Direction != "" && col.Direction != "ASC" {
			part += " " + col.Direction
		}
		if col.NullOrder != "" {
			part += " " + col.NullOrder
		}
		columnParts = append(columnParts, part)
	}

	sql.WriteString(joinStrings(columnParts, ", "))
	sql.WriteString(")")

	if len(index.IncludeColumns) > 0 {
		sql.WriteString(" INCLUDE (")
		sql.WriteString(strings.Join(index.IncludeColumns, ", "))
		sql.WriteString(")")
	}

	if index.NullsNotDistinct && index.Type == ir.IndexTypeUnique {
		sql.WriteString(" NULLS NOT DISTINCT")
	}

	if len(index.StorageParameters) > 0 {
		sql.WriteString(" WITH (")
		sql.WriteString(strings.Join(index.StorageParameters, ", "))
		sql.WriteString(")")
	}

	if index.Where != "" {
		sql.WriteString(" WHERE ")
		sql.WriteString(index.Where)
	}

	sql.WriteString(";")
	return sql.String()
}

// generateIndexWaitQueryWithName creates a wait query for monitoring concurrent index creation.
// The query is schema-qualified so an invalid index of the same name in another
// schema (e.g. a failed CREATE INDEX CONCURRENTLY left behind in a sibling
// tenant schema) cannot make apply hang forever. See issue #641.
//
// The schema is matched by pg_namespace.nspname against an escaped string
// literal rather than a '...'::regnamespace cast, which would case-fold
// unquoted mixed-case names and break on embedded quotes.
func generateIndexWaitQueryWithName(schemaName, indexName string) string {
	return fmt.Sprintf(`SELECT 
    COALESCE(i.indisvalid, false) as done,
    CASE 
        WHEN p.blocks_total > 0 THEN p.blocks_done * 100 / p.blocks_total
        ELSE 0
    END as progress
FROM pg_class c
JOIN pg_namespace n ON c.relnamespace = n.oid
LEFT JOIN pg_index i ON c.oid = i.indexrelid
LEFT JOIN pg_stat_progress_create_index p ON c.oid = p.index_relid
WHERE c.relname = %s
  AND n.nspname = %s;`, quoteSQLLiteral(indexName), quoteSQLLiteral(schemaName))
}

// quoteSQLLiteral returns s as a single-quoted SQL string literal, doubling
// embedded single quotes.
func quoteSQLLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// Helper functions

// existingConstraintNames returns the set of constraint names present on the
// given table in the current database state, including constraints invisible
// to the IR. Returns an empty set when the IR, schema, or table is unknown.
func existingConstraintNames(currentIR *ir.IR, schema, table string) map[string]bool {
	if currentIR == nil {
		return nil
	}
	dbSchema, ok := currentIR.Schemas[schema]
	if !ok {
		return nil
	}
	t, ok := dbSchema.Tables[table]
	if !ok {
		return nil
	}
	return t.AllConstraintNames
}

// chooseConstraintName returns base if it is not taken on the table, otherwise
// base with the smallest positive integer suffix that is free (base1, base2,
// ...), mirroring PostgreSQL's own ChooseConstraintName collision handling.
func chooseConstraintName(base string, taken map[string]bool) string {
	if !taken[base] {
		return base
	}
	for n := 1; ; n++ {
		candidate := fmt.Sprintf("%s%d", base, n)
		if !taken[candidate] {
			return candidate
		}
	}
}

func getTableNameWithSchema(schema, table string) string {
	quotedTable := ir.QuoteIdentifier(table)
	if schema != "" && schema != "public" {
		return fmt.Sprintf("%s.%s", ir.QuoteIdentifier(schema), quotedTable)
	}
	return quotedTable
}

func joinStrings(strs []string, sep string) string {
	if len(strs) == 0 {
		return ""
	}
	if len(strs) == 1 {
		return strs[0]
	}

	var result strings.Builder
	result.WriteString(strs[0])
	for _, s := range strs[1:] {
		result.WriteString(sep)
		result.WriteString(s)
	}
	return result.String()
}
