package diff

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// stripSchemaPrefix removes the schema prefix from a type name if it matches the target schema.
// It handles both simple type names (e.g., "schema.typename") and type casts within expressions
// (e.g., "'value'::schema.typename" -> "'value'::typename").
func stripSchemaPrefix(typeName, targetSchema string) string {
	return stripSchemaPrefixMode(typeName, targetSchema, false)
}

// stripTypeSchemaPrefix is stripSchemaPrefixMode for a type reference, except
// that it keeps the prefix on a type a pg_catalog type shadows: the bare name
// would resolve to the built-in type (issue #701).
func stripTypeSchemaPrefix(typeName, targetSchema string, qualifySchema bool, shadowedTypes map[string]bool) string {
	stripped := stripSchemaPrefixMode(typeName, targetSchema, qualifySchema)
	if stripped != typeName && ir.IsShadowedTypeName(stripped, shadowedTypes) {
		return typeName
	}
	return stripped
}

// stripDefaultSchemaPrefix is stripSchemaPrefixMode for a default expression,
// except that a cast to a type a pg_catalog type shadows keeps its prefix
// (issue #701).
func stripDefaultSchemaPrefix(value, targetSchema string, qualifySchema bool, shadowedTypes map[string]bool) string {
	stripped := stripSchemaPrefixMode(value, targetSchema, qualifySchema)
	if stripped == value || len(shadowedTypes) == 0 || !strings.Contains(value, "::") {
		return stripped
	}
	pattern := `::` + regexp.QuoteMeta(targetSchema+".")
	if quoted := ir.QuoteIdentifier(targetSchema); quoted != targetSchema {
		pattern = `::(?:` + regexp.QuoteMeta(targetSchema+".") + `|` + regexp.QuoteMeta(quoted+".") + `)`
	}
	return ir.StripCastQualifiers(value, regexp.MustCompile(pattern), shadowedTypes, "")
}

// stripSchemaPrefixMode is like stripSchemaPrefix, but when qualifySchema is true the
// target-schema prefix is preserved (not stripped) so type names stay fully qualified.
func stripSchemaPrefixMode(typeName, targetSchema string, qualifySchema bool) string {
	if qualifySchema {
		return typeName
	}
	if typeName == "" || targetSchema == "" {
		return typeName
	}

	// The inspector emits schema prefixes on type references via quote_ident, so
	// the prefix is quoted when the schema name requires it (e.g. "My Schema").
	// Strip both the raw and quote_ident forms so default (smart-qualification)
	// output omits the target-schema prefix regardless of whether it needs quoting.
	// QuoteIdentifier is a no-op for names that don't require quoting, so the two
	// forms coincide for the common lowercase case.
	forms := []string{targetSchema}
	if quoted := ir.QuoteIdentifier(targetSchema); quoted != targetSchema {
		forms = append(forms, quoted)
	}
	for _, schema := range forms {
		// Check if the type has the target schema prefix at the beginning
		prefix := schema + "."
		if after, found := strings.CutPrefix(typeName, prefix); found {
			return after
		}

		// Also handle type casts within expressions: ::schema.typename -> ::typename
		// This is needed for function parameter default values like 'value'::schema.enum_type
		castPrefix := "::" + schema + "."
		if strings.Contains(typeName, castPrefix) {
			return strings.ReplaceAll(typeName, castPrefix, "::")
		}
	}

	return typeName
}

// stripTempSchemaPrefix removes temporary embedded postgres schema prefixes (pgschema_tmp_*).
// These are used internally during plan generation and should not appear in output DDL.
func stripTempSchemaPrefix(value string) string {
	if value == "" {
		return value
	}

	// Pattern: ::pgschema_tmp_YYYYMMDD_HHMMSS_XXXXXXXX.typename -> ::typename
	// We look for ::pgschema_tmp_ followed by anything until the next dot
	idx := strings.Index(value, "::pgschema_tmp_")
	if idx == -1 {
		return value
	}

	// Find the dot after pgschema_tmp_*
	dotIdx := strings.Index(value[idx+15:], ".")
	if dotIdx == -1 {
		return value
	}

	// Replace ::pgschema_tmp_XXX.typename with ::typename
	prefix := value[idx : idx+15+dotIdx+1] // includes the trailing dot
	return strings.ReplaceAll(value, prefix, "::")
}

// sortConstraintColumnsByPosition sorts constraint columns by their position
func sortConstraintColumnsByPosition(columns []*ir.ConstraintColumn) []*ir.ConstraintColumn {
	sorted := make([]*ir.ConstraintColumn, len(columns))
	copy(sorted, columns)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Position < sorted[j].Position
	})
	return sorted
}

// diffTriggers compares triggers between two tables and populates the diff
// recreatedColumns names the columns applied as DROP COLUMN + ADD COLUMN; a
// trigger depending on one of them is dropped and created again. (#591)
func diffTriggers(oldTable, newTable *ir.Table, diff *tableDiff, recreatedColumns map[string]bool) {
	oldTriggers := make(map[string]*ir.Trigger)
	newTriggers := make(map[string]*ir.Trigger)

	if oldTable.Triggers != nil {
		for name, trigger := range oldTable.Triggers {
			oldTriggers[name] = trigger
		}
	}

	if newTable.Triggers != nil {
		for name, trigger := range newTable.Triggers {
			newTriggers[name] = trigger
		}
	}

	// Find added triggers
	for name, trigger := range newTriggers {
		if _, exists := oldTriggers[name]; !exists {
			diff.AddedTriggers = append(diff.AddedTriggers, trigger)
		}
	}

	// Find dropped triggers
	for name, trigger := range oldTriggers {
		if _, exists := newTriggers[name]; !exists {
			diff.DroppedTriggers = append(diff.DroppedTriggers, trigger)
		}
	}

	// Find modified triggers (structural changes, comment-only, or enabled-state-only)
	for name, newTrigger := range newTriggers {
		if oldTrigger, exists := oldTriggers[name]; exists {
			// A trigger whose WHEN condition or UPDATE OF list names a column
			// being re-created blocks the DROP COLUMN (SQLSTATE 2BP01). It is
			// dropped in the drop phase and created again from the desired
			// state after the column is back. (#591)
			if triggerReferencesColumns(oldTrigger, recreatedColumns) {
				diff.DroppedTriggers = append(diff.DroppedTriggers, oldTrigger)
				diff.AddedTriggers = append(diff.AddedTriggers, newTrigger)
				continue
			}
			structurallyEqual := triggersEqual(oldTrigger, newTrigger)
			commentChanged := oldTrigger.Comment != newTrigger.Comment
			enabledChanged := oldTrigger.EnabledState != newTrigger.EnabledState
			if !structurallyEqual || commentChanged || enabledChanged {
				diff.ModifiedTriggers = append(diff.ModifiedTriggers, &triggerDiff{
					Old: oldTrigger,
					New: newTrigger,
				})
			}
		}
	}
}

// diffTables compares two tables and returns the differences
// targetSchema is used to normalize type names before comparison
// targetMajorVersion is the target database's PostgreSQL major version (0 if
// unknown); it decides whether a generated-column expression change can use
// SET EXPRESSION AS (PG17+) or must re-create the column (issue #591).
func diffTables(oldTable, newTable *ir.Table, targetSchema string, targetMajorVersion int) *tableDiff {
	return diffTablesWithTables(oldTable, newTable, targetSchema, targetMajorVersion, nil, nil)
}

// diffTablesWithTables is diffTables with the old and new states' tables
// (keyed by schema.name) available, which a child's inheritance parent
// change needs to tell the columns it still gets from a retained parent
// from the ones it gains or loses with the change (see inherit.go).
func diffTablesWithTables(oldTable, newTable *ir.Table, targetSchema string, targetMajorVersion int, oldTables, newTables map[string]*ir.Table) *tableDiff {
	diff := &tableDiff{
		Table:               newTable,
		AddedColumns:        []*ir.Column{},
		DroppedColumns:      []*ir.Column{},
		ModifiedColumns:     []*ColumnDiff{},
		AddedConstraints:    []*ir.Constraint{},
		DroppedConstraints:  []*ir.Constraint{},
		ModifiedConstraints: []*ConstraintDiff{},
		AddedIndexes:        []*ir.Index{},
		DroppedIndexes:      []*ir.Index{},
		ModifiedIndexes:     []*IndexDiff{},
		AddedTriggers:       []*ir.Trigger{},
		DroppedTriggers:     []*ir.Trigger{},
		ModifiedTriggers:    []*triggerDiff{},
		AddedPolicies:       []*ir.RLSPolicy{},
		DroppedPolicies:     []*ir.RLSPolicy{},
		ModifiedPolicies:    []*policyDiff{},
		RLSChanges:          []*rlsChange{},
	}

	// Build maps for efficient lookup
	oldColumns := make(map[string]*ir.Column)
	newColumns := make(map[string]*ir.Column)

	for _, column := range oldTable.Columns {
		oldColumns[column.Name] = column
	}

	for _, column := range newTable.Columns {
		newColumns[column.Name] = column
	}

	// Check for inheritance parent changes (see inherit.go). A column the
	// child gets from a parent it keeps is the parent's to add, drop and
	// alter; the child only sets its DEFAULT and NOT NULL. When the parents
	// stay the same every inherited column is such a column; when they
	// change, only those a retained parent defines.
	diffInherits(diff, oldTable, newTable)
	retained := retainedParents(oldTable, newTable)
	fromRetainedParent := func(tables map[string]*ir.Table, table *ir.Table, column *ir.Column) bool {
		if !column.IsInherited {
			return false
		}
		if !diff.InheritsChanged {
			return true
		}
		return parentDefinesColumn(tables, retained, column.Name)
	}

	// Find added columns
	partitionSource := partitionColumnSource(oldTable, newTable, oldTables, newTables)
	partitionParent := newTables[partitionParentKey(newTable)]
	arriveFromPartitionParent := func(name string, column *ir.Column) {
		if partitionSource == nil {
			return
		}
		sourceColumn := findColumn(partitionSource, name)
		if sourceColumn == nil {
			return
		}
		if diff.PartitionAddedColumns == nil {
			diff.PartitionAddedColumns = make(map[string]bool)
		}
		diff.PartitionAddedColumns[name] = true

		arrived := *sourceColumn
		// NOT NULL changes recurse from intermediate parents too. Defaults
		// are local, so compare against the column as added by the source.
		if parentColumn := findColumn(partitionParent, name); parentColumn != nil {
			arrived.IsNullable = parentColumn.IsNullable
		}
		// The added-column pass emits the partition's comment.
		arrived.Comment = column.Comment
		if inheritedColumnChanged(&arrived, column) {
			diff.ModifiedColumns = append(diff.ModifiedColumns, &ColumnDiff{
				Old:                    &arrived,
				New:                    column,
				Inherited:              true,
				AddedByPartitionParent: true,
			})
		}
	}
	for name, column := range newColumns {
		if _, exists := oldColumns[name]; exists {
			continue
		}
		if fromRetainedParent(newTables, newTable, column) {
			// The parent adds it; only a comment is the child's own, and
			// the parent's diff re-applies the DEFAULT and NOT NULL
			if column.Comment != "" {
				arrived := *column
				arrived.Comment = ""
				diff.ModifiedColumns = append(diff.ModifiedColumns, &ColumnDiff{Old: &arrived, New: column, Inherited: true})
			}
			continue
		}

		diff.AddedColumns = append(diff.AddedColumns, column)
		arriveFromPartitionParent(name, column)
	}

	// Find dropped columns. An attached partition has every column of its parent
	// and no others, so the parent's DROP COLUMN removes them.
	partitionDroppedColumns := make(map[string]bool)
	for name, column := range oldColumns {
		if _, exists := newColumns[name]; !exists {
			if fromRetainedParent(oldTables, oldTable, column) {
				continue
			}
			diff.DroppedColumns = append(diff.DroppedColumns, column)
			if partitionSource != nil {
				partitionDroppedColumns[name] = true
			}
		}
	}

	// Find modified columns. A generation-clause change that PostgreSQL cannot
	// ALTER in place is applied as DROP COLUMN + ADD COLUMN instead (issue #591);
	// recreatedColumns drives the re-creation of their dependent objects below.
	recreatedColumns := make(map[string]bool)
	typeChangedColumns := make(map[string]bool)
	for name, newColumn := range newColumns {
		if oldColumn, exists := oldColumns[name]; exists {
			if oldColumn.IsInherited && fromRetainedParent(newTables, newTable, newColumn) {
				if inheritedColumnChanged(oldColumn, newColumn) {
					diff.ModifiedColumns = append(diff.ModifiedColumns, &ColumnDiff{
						Old:       oldColumn,
						New:       newColumn,
						Inherited: true,
					})
				}
				// The parent's ALTER ... TYPE changes this column too, so a view
				// reading it here blocks that ALTER all the same (#707).
				if columnTypeChanged(oldColumn, newColumn, targetSchema) {
					typeChangedColumns[name] = true
				}
				continue
			}
			var oldSourceColumn, sourceColumn *ir.Column
			if partitionSource != nil {
				oldSourceColumn = findColumn(oldTables[partitionSource.Schema+"."+partitionSource.Name], name)
				sourceColumn = findColumn(partitionSource, name)
			}
			suppliedByParent := oldSourceColumn != nil && sourceColumn != nil && !columnsEqual(oldSourceColumn, sourceColumn, targetSchema)
			if suppliedByParent && generatedColumnNeedsRecreate(oldSourceColumn, sourceColumn, targetMajorVersion) {
				diff.DroppedColumns = append(diff.DroppedColumns, oldColumn)
				partitionDroppedColumns[name] = true
				diff.AddedColumns = append(diff.AddedColumns, newColumn)
				arriveFromPartitionParent(name, newColumn)
				recreatedColumns[name] = true
				continue
			}
			if suppliedByParent {
				diff.AfterPartitionParent = true
				if columnTypeChanged(oldColumn, newColumn, targetSchema) {
					typeChangedColumns[name] = true
				}
				arrived := columnAfterPartitionParent(oldColumn, oldSourceColumn, sourceColumn, targetSchema)
				if inheritedColumnChanged(arrived, newColumn) {
					diff.ModifiedColumns = append(diff.ModifiedColumns, &ColumnDiff{Old: arrived, New: newColumn, Inherited: true})
				}
				continue
			}
			if !columnsEqual(oldColumn, newColumn, targetSchema) {
				if generatedColumnNeedsRecreate(oldColumn, newColumn, targetMajorVersion) {
					diff.DroppedColumns = append(diff.DroppedColumns, oldColumn)
					diff.AddedColumns = append(diff.AddedColumns, newColumn)
					recreatedColumns[name] = true
					continue
				}
				if columnTypeChanged(oldColumn, newColumn, targetSchema) {
					typeChangedColumns[name] = true
				}
				diff.ModifiedColumns = append(diff.ModifiedColumns, &ColumnDiff{
					Old: oldColumn,
					New: newColumn,
				})
			}
		}
	}

	if len(partitionDroppedColumns) > 0 {
		diff.PartitionDroppedColumns = partitionDroppedColumns
		diff.AfterPartitionParent = true
	}
	if len(recreatedColumns) > 0 {
		diff.RecreatedColumns = recreatedColumns
	}
	if len(typeChangedColumns) > 0 {
		diff.TypeChangedColumns = typeChangedColumns
	}

	// Compare constraints
	oldConstraints := make(map[string]*ir.Constraint)
	newConstraints := make(map[string]*ir.Constraint)

	if oldTable.Constraints != nil {
		for name, constraint := range oldTable.Constraints {
			oldConstraints[name] = constraint
		}
	}

	if newTable.Constraints != nil {
		for name, constraint := range newTable.Constraints {
			newConstraints[name] = constraint
		}
	}

	// Find added constraints
	for name, constraint := range newConstraints {
		if _, exists := oldConstraints[name]; !exists {
			diff.AddedConstraints = append(diff.AddedConstraints, constraint)
		}
	}

	// Find dropped constraints
	for name, constraint := range oldConstraints {
		if _, exists := newConstraints[name]; !exists {
			diff.DroppedConstraints = append(diff.DroppedConstraints, constraint)
		}
	}

	// Find modified constraints
	for name, newConstraint := range newConstraints {
		if oldConstraint, exists := oldConstraints[name]; exists {
			// A constraint on a re-created column goes away with DROP COLUMN, so
			// it must be added back once the column exists again. Listing it as
			// dropped (the DROP statement itself is skipped, see
			// constraintDroppedWithColumns) also lets
			// planFKRecreationForReplacedConstraints re-bind foreign keys that
			// depend on a unique/PK constraint among them. (#591)
			// An EXCLUDE constraint can reference the column only through an
			// expression, which conkey records as 0, so its definition text is
			// checked as well; its DROP is then emitted explicitly (before the
			// column drop) because constraintDroppedWithColumns will not skip it.
			if constraintDroppedWithColumns(newConstraint, recreatedColumns) || exclusionReferencesColumns(oldConstraint, recreatedColumns) {
				diff.DroppedConstraints = append(diff.DroppedConstraints, oldConstraint)
				diff.AddedConstraints = append(diff.AddedConstraints, newConstraint)
				continue
			}
			if !constraintsStructurallyEqual(oldConstraint, newConstraint) {
				diff.ModifiedConstraints = append(diff.ModifiedConstraints, &ConstraintDiff{
					Old: oldConstraint,
					New: newConstraint,
				})
			} else if oldConstraint.Comment != newConstraint.Comment {
				diff.ConstraintCommentChanges = append(diff.ConstraintCommentChanges, &ConstraintDiff{
					Old: oldConstraint,
					New: newConstraint,
				})
			}
		}
	}

	if partitionSource != nil {
		diff.dropChecksSuppliedByPartitionParent(oldTable, newTable, oldTables, newTables)
	}

	// Compare indexes
	oldIndexes := make(map[string]*ir.Index)
	newIndexes := make(map[string]*ir.Index)

	for _, index := range oldTable.Indexes {
		oldIndexes[index.Name] = index
	}

	for _, index := range newTable.Indexes {
		newIndexes[index.Name] = index
	}

	// Find added indexes
	for name, index := range newIndexes {
		if _, exists := oldIndexes[name]; !exists {
			diff.AddedIndexes = append(diff.AddedIndexes, index)
		}
	}

	// Find dropped indexes
	for name, index := range oldIndexes {
		if _, exists := newIndexes[name]; !exists {
			diff.DroppedIndexes = append(diff.DroppedIndexes, index)
		}
	}

	// Find modified indexes (comment changes and structural changes)
	for name, newIndex := range newIndexes {
		if oldIndex, exists := oldIndexes[name]; exists {
			// DROP COLUMN removes every index on a re-created column, so the
			// desired-state index is created afresh afterwards. The old
			// definition decides, and it is dropped explicitly as well: the
			// DROP uses IF EXISTS, so it is a no-op when the column drop
			// already took the index, and it still removes the old index
			// when the textual dependency check was a false positive. (#591)
			if indexReferencesColumns(oldIndex, recreatedColumns) {
				diff.DroppedIndexes = append(diff.DroppedIndexes, oldIndex)
				diff.AddedIndexes = append(diff.AddedIndexes, newIndex)
				continue
			}
			structurallyEqual := indexesStructurallyEqual(oldIndex, newIndex)
			commentChanged := oldIndex.Comment != newIndex.Comment

			// If only comments changed, treat as modification
			if structurallyEqual && commentChanged {
				diff.ModifiedIndexes = append(diff.ModifiedIndexes, &IndexDiff{
					Old: oldIndex,
					New: newIndex,
				})
			} else if !structurallyEqual {
				// If structure changed, treat as drop + add for proper online handling
				diff.DroppedIndexes = append(diff.DroppedIndexes, oldIndex)
				diff.AddedIndexes = append(diff.AddedIndexes, newIndex)
			}
		}
	}

	// Compare triggers
	diffTriggers(oldTable, newTable, diff, recreatedColumns)

	// Compare policies
	oldPolicies := make(map[string]*ir.RLSPolicy)
	newPolicies := make(map[string]*ir.RLSPolicy)

	if oldTable.Policies != nil {
		for name, policy := range oldTable.Policies {
			oldPolicies[name] = policy
		}
	}

	if newTable.Policies != nil {
		for name, policy := range newTable.Policies {
			newPolicies[name] = policy
		}
	}

	// Find added policies
	for name, policy := range newPolicies {
		if _, exists := oldPolicies[name]; !exists {
			diff.AddedPolicies = append(diff.AddedPolicies, policy)
		}
	}

	// Find dropped policies
	for name, policy := range oldPolicies {
		if _, exists := newPolicies[name]; !exists {
			diff.DroppedPolicies = append(diff.DroppedPolicies, policy)
		}
	}

	// Find modified policies
	for name, newPolicy := range newPolicies {
		if oldPolicy, exists := oldPolicies[name]; exists {
			// A policy whose expressions name a column being re-created blocks
			// the DROP COLUMN (SQLSTATE 2BP01); it is dropped before the column
			// and created again from the desired state afterwards. (#591)
			if policyReferencesColumns(oldPolicy, recreatedColumns) {
				diff.DroppedPolicies = append(diff.DroppedPolicies, oldPolicy)
				diff.AddedPolicies = append(diff.AddedPolicies, newPolicy)
				continue
			}
			if !policiesEqual(oldPolicy, newPolicy) {
				diff.ModifiedPolicies = append(diff.ModifiedPolicies, &policyDiff{
					Old: oldPolicy,
					New: newPolicy,
				})
			}
		}
	}

	// Check for RLS enable/disable and force changes
	if oldTable.RLSEnabled != newTable.RLSEnabled || oldTable.RLSForced != newTable.RLSForced {
		change := &rlsChange{
			Table: newTable,
		}
		if oldTable.RLSEnabled != newTable.RLSEnabled {
			change.Enabled = &newTable.RLSEnabled
		}
		// Only track FORCE changes if RLS is not being disabled
		// (disabling RLS implicitly clears FORCE, making NO FORCE redundant)
		if oldTable.RLSForced != newTable.RLSForced && newTable.RLSEnabled {
			change.Forced = &newTable.RLSForced
		}
		diff.RLSChanges = append(diff.RLSChanges, change)
	}

	// Check for table comment changes
	if oldTable.Comment != newTable.Comment {
		diff.CommentChanged = true
		diff.OldComment = oldTable.Comment
		diff.NewComment = newTable.Comment
	}

	// Check for persistence (UNLOGGED/LOGGED) changes
	if oldTable.Unlogged != newTable.Unlogged {
		diff.PersistenceChanged = true
	}

	diff.StorageChanges = relationOptionChanges(oldTable.StorageParameters, newTable.StorageParameters)

	// Check for partition parent or bound changes (#639)
	diffPartition(diff, oldTable, newTable)

	// Return nil if no changes
	// A column retyped through its parent changes nothing here, but its views
	// still have to be recreated around the parent's ALTER (#707).
	if len(diff.AddedColumns) == 0 && len(diff.DroppedColumns) == 0 &&
		len(diff.ModifiedColumns) == 0 && len(diff.TypeChangedColumns) == 0 && len(diff.AddedConstraints) == 0 &&
		len(diff.DroppedConstraints) == 0 && len(diff.ModifiedConstraints) == 0 &&
		len(diff.ConstraintCommentChanges) == 0 &&
		len(diff.AddedIndexes) == 0 && len(diff.DroppedIndexes) == 0 &&
		len(diff.ModifiedIndexes) == 0 && len(diff.AddedTriggers) == 0 &&
		len(diff.DroppedTriggers) == 0 && len(diff.ModifiedTriggers) == 0 &&
		len(diff.AddedPolicies) == 0 && len(diff.DroppedPolicies) == 0 &&
		len(diff.ModifiedPolicies) == 0 && len(diff.RLSChanges) == 0 &&
		len(diff.StorageChanges) == 0 &&
		!diff.CommentChanged && !diff.PersistenceChanged && !diff.PartitionChanged &&
		!diff.InheritsChanged {
		return nil
	}

	return diff
}

// diffExternalTable compares two external tables and returns only trigger differences
// External tables are not managed by pgschema, so we only track triggers on them
func diffExternalTable(oldTable, newTable *ir.Table) *tableDiff {
	diff := &tableDiff{
		Table:               newTable,
		AddedColumns:        []*ir.Column{},
		DroppedColumns:      []*ir.Column{},
		ModifiedColumns:     []*ColumnDiff{},
		AddedConstraints:    []*ir.Constraint{},
		DroppedConstraints:  []*ir.Constraint{},
		ModifiedConstraints: []*ConstraintDiff{},
		AddedIndexes:        []*ir.Index{},
		DroppedIndexes:      []*ir.Index{},
		ModifiedIndexes:     []*IndexDiff{},
		AddedTriggers:       []*ir.Trigger{},
		DroppedTriggers:     []*ir.Trigger{},
		ModifiedTriggers:    []*triggerDiff{},
		AddedPolicies:       []*ir.RLSPolicy{},
		DroppedPolicies:     []*ir.RLSPolicy{},
		ModifiedPolicies:    []*policyDiff{},
		RLSChanges:          []*rlsChange{},
	}

	// For external tables, only compare triggers (not table structure)
	diffTriggers(oldTable, newTable, diff, nil)

	// Return nil if no trigger changes
	if len(diff.AddedTriggers) == 0 && len(diff.DroppedTriggers) == 0 && len(diff.ModifiedTriggers) == 0 {
		return nil
	}

	return diff
}

type deferredConstraint struct {
	table      *ir.Table
	constraint *ir.Constraint
}

// generateCreateTablesSQL generates CREATE TABLE statements with co-located indexes, policies, and RLS.
// Policies that reference other new tables in the same migration or newly added functions
// (via USING/WITH CHECK expressions) are deferred for creation after all tables and functions
// exist (#373). All other policies are emitted inline.
// It returns deferred policies and foreign key constraints that should be applied after dependent objects exist.
// Tables are assumed to be pre-sorted in topological order for dependency-aware creation.
func generateCreateTablesSQL(
	tables []*ir.Table,
	targetSchema string,
	collector *diffCollector,
	existingTables map[string]bool,
	shouldDeferPolicy func(*ir.RLSPolicy) bool,
	suppressedInlineFKs map[string]bool,
	allNewTables map[string]*ir.Table,
	partitionIndexes *partitionIndexCreationPlan,
	parentAddedColumns map[string]map[string]bool,
) ([]*ir.RLSPolicy, []*deferredConstraint) {
	var deferredPolicies []*ir.RLSPolicy
	var deferredConstraints []*deferredConstraint
	createdTables := make(map[string]bool, len(tables))

	// Process tables in the provided order (already topologically sorted)
	for _, table := range tables {
		// Create the table, deferring FK constraints that reference not-yet-created tables
		tableStatements, created, tableDeferred := generateTableSQL(table, targetSchema, collector.qualifySchema, createdTables, existingTables, suppressedInlineFKs, allNewTables, partitionIndexes)
		deferredConstraints = append(deferredConstraints, tableDeferred...)

		// Create context for this statement
		context := &diffContext{
			Type:                DiffTypeTable,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s", table.Schema, table.Name),
			Source:              table,
			CanRunInTransaction: true, // CREATE TABLE can run in a transaction
		}

		// A child's local DEFAULT / NOT NULL on inherited columns belong to
		// the same step, unless a parent still has to add the column
		// (see inherit.go)
		var statements []SQLStatement
		for _, sql := range tableStatements {
			statements = append(statements, SQLStatement{SQL: sql, CanRunInTransaction: true})
		}
		for _, override := range inheritedColumnOverrideSQL(table, targetSchema, collector.qualifySchema, allNewTables, parentAddedColumns) {
			statements = append(statements, SQLStatement{SQL: override, CanRunInTransaction: true})
		}
		collector.collectStatements(context, statements)

		// Add table comment
		if table.Comment != "" {
			tableName := qualifyEntityNameMode(table.Schema, table.Name, targetSchema, collector.qualifySchema)
			sql := fmt.Sprintf("COMMENT ON TABLE %s IS %s;", tableName, quoteString(table.Comment))

			// Create context for this statement
			context := &diffContext{
				Type:                DiffTypeTableComment,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s", table.Schema, table.Name),
				Source:              table,
				CanRunInTransaction: true,
			}

			collector.collect(context, sql)
		}

		// Add column comments
		for _, column := range table.Columns {
			if column.Comment != "" {
				tableName := qualifyColumnCommentTable(table.Schema, table.Name, targetSchema, collector.qualifySchema)
				sql := fmt.Sprintf("COMMENT ON COLUMN %s.%s IS %s;", tableName, ir.QuoteIdentifier(column.Name), quoteString(column.Comment))

				// Create context for this statement
				context := &diffContext{
					Type:                DiffTypeTableColumnComment,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s.%s", table.Schema, table.Name, column.Name),
					Source:              table,
					CanRunInTransaction: true,
				}

				collector.collect(context, sql)
			}
		}

		// Add comments on the constraints created with the table above. Deferred
		// and postponed constraints get theirs where they are created (#674).
		for _, constraint := range created {
			if constraint.Comment != "" {
				generateConstraintComment(constraint, targetSchema, DiffOperationCreate, collector)
			}
		}

		// Convert map to slice for indexes
		indexes := make([]*ir.Index, 0, len(table.Indexes))
		for _, index := range table.Indexes {
			if !partitionIndexes.contains(index) {
				indexes = append(indexes, index)
			}
		}
		generateCreateIndexesSQL(indexes, targetSchema, collector)

		// Handle RLS enable/force changes (before creating policies) - only for diff scenarios
		if table.RLSEnabled || table.RLSForced {
			change := &rlsChange{Table: table}
			if table.RLSEnabled {
				enabled := true
				change.Enabled = &enabled
			}
			if table.RLSForced {
				forced := true
				change.Forced = &forced
			}
			rlsChanges := []*rlsChange{change}
			generateRLSChangesSQL(rlsChanges, targetSchema, collector)
		}

		// Collect policies: defer those that reference other new tables or new functions (#373),
		// emit the rest inline with their parent table.
		if len(table.Policies) > 0 {
			var inlinePolicies []*ir.RLSPolicy
			policyNames := sortedKeys(table.Policies)
			for _, name := range policyNames {
				policy := table.Policies[name]
				// A policy on a table whose keys are postponed may parse against
				// them (GROUP BY functional dependency), so it follows them.
				if (shouldDeferPolicy != nil && shouldDeferPolicy(policy)) || partitionIndexes.hierarchyRoot(table) != "" {
					deferredPolicies = append(deferredPolicies, policy)
				} else {
					inlinePolicies = append(inlinePolicies, policy)
				}
			}

			if len(inlinePolicies) > 0 {
				generateCreatePoliciesSQL(inlinePolicies, targetSchema, collector)
			}
		}

		createdTables[fmt.Sprintf("%s.%s", table.Schema, table.Name)] = true
		partitionIndexes.tableCreated(table, targetSchema, collector)
	}

	return deferredPolicies, deferredConstraints
}

func generateDeferredConstraintsSQL(deferred []*deferredConstraint, targetSchema string, collector *diffCollector) {
	for _, item := range deferred {
		constraint := item.constraint
		if constraint == nil || item.table == nil || constraint.Name == "" {
			continue
		}

		columns := sortConstraintColumnsByPosition(constraint.Columns)
		var columnNames []string
		for _, col := range columns {
			columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
		}
		if constraint.IsTemporal && len(columnNames) > 0 {
			columnNames[len(columnNames)-1] = "PERIOD " + columnNames[len(columnNames)-1]
		}

		tableName := getTableNameWithSchemaMode(item.table.Schema, item.table.Name, targetSchema, collector.qualifySchema)
		sql := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s FOREIGN KEY (%s) %s;",
			tableName,
			ir.QuoteIdentifier(constraint.Name),
			strings.Join(columnNames, ", "),
			generateForeignKeyClauseMode(constraint, targetSchema, false, collector.qualifySchema),
		)

		context := &diffContext{
			Type:                DiffTypeTableConstraint,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s.%s", item.table.Schema, item.table.Name, constraint.Name),
			Source:              constraint,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
		if constraint.Comment != "" {
			generateConstraintComment(constraint, targetSchema, DiffOperationCreate, collector)
		}
	}
}

// generateModifyTablesSQL generates ALTER TABLE statements
// deferredFKs holds "schema.table.constraint" keys of added foreign keys that
// are emitted by the post-add step instead of with their table's changes.
func generateModifyTablesSQL(diffs []*tableDiff, droppedTables []*ir.Table, fkPreDrops []*ir.Constraint, deferredFKs map[string]bool, targetSchema string, collector *diffCollector) {
	// Build a set of tables being dropped (CASCADE will remove their dependent FK constraints)
	droppedTableSet := make(map[string]bool, len(droppedTables))
	for _, t := range droppedTables {
		droppedTableSet[t.Schema+"."+t.Name] = true
	}

	// Build a set of FKs already dropped in the pre-drop step because they were
	// bound to a unique/PK constraint being replaced (#439)
	preDroppedFKSet := make(map[string]bool, len(fkPreDrops))
	for _, fk := range fkPreDrops {
		preDroppedFKSet[constraintPathKey(fk)] = true
	}

	// Diffs are already sorted by the Diff operation
	for _, diff := range diffs {
		// Build a set of columns being dropped (DROP COLUMN will remove dependent constraints)
		droppedColumnSet := make(map[string]bool, len(diff.DroppedColumns))
		for _, column := range diff.DroppedColumns {
			droppedColumnSet[column.Name] = true
		}

		// Pass collector to generateAlterTableStatements to collect with proper context
		diff.generateAlterTableStatements(targetSchema, collector, droppedTableSet, droppedColumnSet, preDroppedFKSet, deferredFKs)
	}
}

// planFKRecreationForReplacedConstraints handles foreign keys that depend on a
// unique/primary-key constraint this migration drops or recreates. Postgres
// ties a foreign key to the specific unique constraint it was created against,
// so the constraint cannot be dropped while the FK exists (SQLSTATE 2BP01),
// and an FK created while the old constraint still exists binds to it. (#439)
//
// It returns:
//   - preDrops: old-state FKs bound to a replaced constraint, to drop before
//     the table modifications. The drop/modify entries they cover are skipped
//     at emission time (see generateAlterTableStatements) so they are not
//     dropped twice.
//   - postAdds: desired-state FKs to (re)create after the table modifications,
//     once the replacement constraint exists.
//   - suppressedInlineFKs: FKs on newly added tables (keyed by
//     schema.table.constraint) that must be left out of CREATE TABLE — emitted
//     inline they would bind to the old constraint before the replacement runs.
//     They are recreated via postAdds instead.
//
// Note: Postgres matches an FK's referenced columns to a unique constraint as
// a column set, not an ordered list — FOREIGN KEY (x, y) REFERENCES t (b, a)
// is valid against UNIQUE (a, b) — so matching here is order-insensitive.
func planFKRecreationForReplacedConstraints(modifiedTables []*tableDiff, addedTables []*ir.Table, oldTables, newTables map[string]*ir.Table) (preDrops []*ir.Constraint, postAdds []*deferredConstraint, suppressedInlineFKs map[string]bool) {
	// Unique/PK constraints removed by this migration, keyed by their table
	replaced := make(map[string][]*ir.Constraint)
	// Standalone unique indexes that DROP COLUMN removes along with a
	// re-created column; a foreign key can be bound to such an index just like
	// to a unique constraint. (#591)
	replacedUniqueIndexes := make(map[string][]*ir.Index)
	for _, td := range modifiedTables {
		key := td.Table.Schema + "." + td.Table.Name
		if oldTable := oldTables[key]; oldTable != nil && len(td.RecreatedColumns) > 0 {
			for _, name := range sortedKeys(oldTable.Indexes) {
				idx := oldTable.Indexes[name]
				if idx.Type == ir.IndexTypeUnique && !idx.IsPartial && indexReferencesColumns(idx, td.RecreatedColumns) {
					replacedUniqueIndexes[key] = append(replacedUniqueIndexes[key], idx)
				}
			}
		}
		for _, c := range td.DroppedConstraints {
			if c.Type == ir.ConstraintTypeUnique || c.Type == ir.ConstraintTypePrimaryKey {
				replaced[key] = append(replaced[key], c)
			}
		}
		// Modified unique/PK constraints are recreated via DROP + ADD
		for _, cd := range td.ModifiedConstraints {
			if cd.Old.Type == ir.ConstraintTypeUnique || cd.Old.Type == ir.ConstraintTypePrimaryKey {
				replaced[key] = append(replaced[key], cd.Old)
			}
		}
	}

	// Unique/PK constraints and unique indexes newly added to existing tables
	// in this migration. These are emitted in the modify phase, so FKs in new
	// tables that depend on them must be deferred past CREATE TABLE (issue #506).
	addedConstraints := make(map[string][]*ir.Constraint)
	addedUniqueIndexes := make(map[string][]*ir.Index)
	for _, td := range modifiedTables {
		key := td.Table.Schema + "." + td.Table.Name
		for _, c := range td.AddedConstraints {
			if c.Type == ir.ConstraintTypeUnique || c.Type == ir.ConstraintTypePrimaryKey {
				addedConstraints[key] = append(addedConstraints[key], c)
			}
		}
		for _, idx := range td.AddedIndexes {
			if idx.Type == ir.IndexTypeUnique && !idx.IsPartial {
				addedUniqueIndexes[key] = append(addedUniqueIndexes[key], idx)
			}
		}
	}

	// Unique/PK constraints a table gains by being attached as a partition: the
	// copies of its new parent's keys exist only once ATTACH PARTITION has run,
	// after the table modifications, so FKs that reference the table through
	// them wait for the attach the same way (#639). When the attached table is
	// itself partitioned, ATTACH creates the copies on its partitions too, at
	// any depth, so they gain the same keys.
	keysFromAttach := make(map[string][]*ir.Constraint)
	for _, td := range modifiedTables {
		if !td.PartitionChanged || td.Table.PartitionOf == "" {
			continue
		}
		parent := newTables[partitionParentKey(td.Table)]
		if parent == nil {
			continue
		}
		key := td.Table.Schema + "." + td.Table.Name
		for _, c := range effectiveConstraints(newTables, parent) {
			if c.Type == ir.ConstraintTypeUnique || c.Type == ir.ConstraintTypePrimaryKey {
				keysFromAttach[key] = append(keysFromAttach[key], c)
			}
		}
	}
	attachedKeys := make(map[string][]*ir.Constraint, len(keysFromAttach))
	for key, keys := range keysFromAttach {
		attachedKeys[key] = keys
	}
	for _, tableKey := range sortedKeys(newTables) {
		if _, attached := attachedKeys[tableKey]; attached {
			continue
		}
		for ancestor := newTables[tableKey]; ancestor != nil && ancestor.PartitionOf != ""; {
			ancestorKey := partitionParentKey(ancestor)
			if keys, ok := attachedKeys[ancestorKey]; ok {
				keysFromAttach[tableKey] = append(keysFromAttach[tableKey], keys...)
				break
			}
			ancestor = newTables[ancestorKey]
		}
	}

	if len(replaced) == 0 && len(replacedUniqueIndexes) == 0 && len(addedConstraints) == 0 && len(addedUniqueIndexes) == 0 && len(keysFromAttach) == 0 {
		return nil, nil, nil
	}

	// Existing FKs bound to a replaced constraint
	for _, tableKey := range sortedKeys(oldTables) {
		oldTable := oldTables[tableKey]
		newTable := newTables[tableKey]
		if newTable == nil {
			continue // table is dropped before the modify phase; its FKs go with it
		}
		for _, name := range sortedKeys(oldTable.Constraints) {
			fk := oldTable.Constraints[name]
			if fk.Type != ir.ConstraintTypeForeignKey {
				continue
			}
			newFK := newTable.Constraints[name]
			oldBound := fkReferencesAnyConstraint(fk, replaced[fkReferencedTableKey(fk)]) ||
				fkReferencesAnyUniqueIndex(fk, replacedUniqueIndexes[fkReferencedTableKey(fk)])
			// A changed FK whose new definition targets a replaced constraint,
			// or a key its referenced table only gains by being attached as a
			// partition (#639), must also wait for it, even if its old
			// definition was bound elsewhere.
			newBound := newFK != nil && !constraintsStructurallyEqual(fk, newFK) &&
				(fkReferencesAnyConstraint(newFK, replaced[fkReferencedTableKey(newFK)]) ||
					fkReferencesAnyUniqueIndex(newFK, replacedUniqueIndexes[fkReferencedTableKey(newFK)]) ||
					fkReferencesAnyUniqueIndex(newFK, addedUniqueIndexes[fkReferencedTableKey(newFK)]) ||
					fkReferencesAnyConstraint(newFK, keysFromAttach[fkReferencedTableKey(newFK)]))
			if !oldBound && !newBound {
				continue
			}

			preDrops = append(preDrops, fk)
			if newFK != nil {
				postAdds = append(postAdds, &deferredConstraint{table: newTable, constraint: newFK})
			}
		}
	}

	// FKs on newly added tables that target a replaced or newly-added constraint
	// (or unique index): keep them out of CREATE TABLE (create phase runs before
	// the modify phase) and add them after the modify phase instead (#439, #506).
	suppressedInlineFKs = make(map[string]bool)
	for _, table := range addedTables {
		for _, name := range sortedKeys(table.Constraints) {
			fk := table.Constraints[name]
			if fk.Type != ir.ConstraintTypeForeignKey {
				continue
			}
			refKey := fkReferencedTableKey(fk)
			if !fkReferencesAnyConstraint(fk, replaced[refKey]) &&
				!fkReferencesAnyUniqueIndex(fk, replacedUniqueIndexes[refKey]) &&
				!fkReferencesAnyConstraint(fk, addedConstraints[refKey]) &&
				!fkReferencesAnyUniqueIndex(fk, addedUniqueIndexes[refKey]) &&
				!fkReferencesAnyConstraint(fk, keysFromAttach[refKey]) {
				continue
			}
			suppressedInlineFKs[constraintPathKey(fk)] = true
			postAdds = append(postAdds, &deferredConstraint{table: table, constraint: fk})
		}
	}

	// FKs newly added to existing tables that target a unique index this
	// migration creates, whether rebuilt with a re-created column or new: the
	// ALTER TABLE ... ADD CONSTRAINT would run before the index exists
	// (always for a self-reference, and depending on table order otherwise),
	// so they are deferred the same way (#591, #506); likewise FKs that target
	// a key the referenced table only gains by being attached (#639).
	for _, td := range modifiedTables {
		for _, fk := range td.AddedConstraints {
			if fk.Type != ir.ConstraintTypeForeignKey {
				continue
			}
			refKey := fkReferencedTableKey(fk)
			if !fkReferencesAnyUniqueIndex(fk, replacedUniqueIndexes[refKey]) &&
				!fkReferencesAnyUniqueIndex(fk, addedUniqueIndexes[refKey]) &&
				!fkReferencesAnyConstraint(fk, keysFromAttach[refKey]) {
				continue
			}
			suppressedInlineFKs[constraintPathKey(fk)] = true
			postAdds = append(postAdds, &deferredConstraint{table: td.Table, constraint: fk})
		}
	}

	sort.Slice(preDrops, func(i, j int) bool {
		return constraintPathKey(preDrops[i]) < constraintPathKey(preDrops[j])
	})
	postAdds = topologicallySortDeferredConstraints(postAdds)
	return preDrops, postAdds, suppressedInlineFKs
}

// constraintPathKey returns the schema-qualified identity of a constraint.
func constraintPathKey(c *ir.Constraint) string {
	return c.Schema + "." + c.Table + "." + c.Name
}

// fkReferencedTableKey returns the schema-qualified key of the table an FK references.
func fkReferencedTableKey(fk *ir.Constraint) string {
	refSchema := fk.ReferencedSchema
	if refSchema == "" {
		refSchema = fk.Schema
	}
	return refSchema + "." + fk.ReferencedTable
}

// fkReferencesAnyConstraint reports whether the FK's referenced columns match
// the column set of any of the given unique/PK constraints.
func fkReferencesAnyConstraint(fk *ir.Constraint, candidates []*ir.Constraint) bool {
	refCols := make(map[string]bool, len(fk.ReferencedColumns))
	for _, col := range fk.ReferencedColumns {
		refCols[col.Name] = true
	}
	for _, c := range candidates {
		if len(c.Columns) != len(refCols) {
			continue
		}
		matched := true
		for _, col := range c.Columns {
			if !refCols[col.Name] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// fkReferencesAnyUniqueIndex reports whether the FK's referenced columns match
// the column set of any of the given unique indexes.
func fkReferencesAnyUniqueIndex(fk *ir.Constraint, candidates []*ir.Index) bool {
	refCols := make(map[string]bool, len(fk.ReferencedColumns))
	for _, col := range fk.ReferencedColumns {
		refCols[col.Name] = true
	}
	for _, idx := range candidates {
		if len(idx.Columns) != len(refCols) {
			continue
		}
		matched := true
		for _, col := range idx.Columns {
			if !refCols[col.Name] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// generateDropRecreatedFKsSQL drops foreign keys bound to unique/PK constraints
// being replaced. Must run before the table modifications. (#439)
func generateDropRecreatedFKsSQL(fks []*ir.Constraint, targetSchema string, collector *diffCollector) {
	for _, fk := range fks {
		tableName := getTableNameWithSchema(fk.Schema, fk.Table, targetSchema)
		sql := fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", tableName, ir.QuoteIdentifier(fk.Name))

		context := &diffContext{
			Type:                DiffTypeTableConstraint,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("%s.%s.%s", fk.Schema, fk.Table, fk.Name),
			Source:              fk,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
	}
}

// generateDropTablesSQL generates DROP TABLE statements
// Tables are assumed to be pre-sorted in reverse topological order for dependency-aware dropping
func generateDropTablesSQL(tables []*ir.Table, targetSchema string, collector *diffCollector) {
	// Process tables in the provided order (already reverse topologically sorted)
	for _, table := range tables {
		tableName := qualifyEntityName(table.Schema, table.Name, targetSchema)
		sql := fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", tableName)

		// Create context for this statement
		context := &diffContext{
			Type:                DiffTypeTable,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("%s.%s", table.Schema, table.Name),
			Source:              table,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)
	}
}

// generateTableSQL generates CREATE TABLE statement and returns any deferred FK constraints
// It returns the CREATE TABLE statement followed by the ALTER TABLE statements
// that add the keys it cannot inline, the constraints that these statements
// create, and the foreign keys deferred until their referenced table exists.
func generateTableSQL(table *ir.Table, targetSchema string, qualifySchema bool, createdTables map[string]bool, existingTables map[string]bool, suppressedInlineFKs map[string]bool, allTables map[string]*ir.Table, partitionIndexes *partitionIndexCreationPlan) ([]string, []*ir.Constraint, []*deferredConstraint) {
	// Only include table name without schema if it's in the target schema (unless
	// forced qualification is on).
	tableName := ir.QualifyEntityNameWithQuotesMode(table.Schema, table.Name, targetSchema, qualifySchema)

	tableSuffix := ""
	if table.IsPartitioned && table.PartitionStrategy != "" && table.PartitionKey != "" {
		tableSuffix = fmt.Sprintf(" PARTITION BY %s (%s)", table.PartitionStrategy, table.PartitionKey)
	}

	if len(table.StorageParameters) > 0 {
		tableSuffix += " WITH (" + strings.Join(table.StorageParameters, ", ") + ")"
	}

	// Partition children: emit PARTITION OF instead of standalone CREATE TABLE.
	// Columns and inherited constraints come from the parent automatically;
	// only child-specific constraints (conparentid = 0) remain in the IR.
	if table.PartitionOf != "" && table.PartitionBound != "" {
		parentSchema := table.PartitionOfSchema
		if parentSchema == "" {
			parentSchema = table.Schema
		}
		parentName := ir.QualifyEntityNameWithQuotesMode(parentSchema, table.PartitionOf, targetSchema, qualifySchema)

		// Include child-specific column overrides and constraints in the PARTITION OF statement.
		var elementParts []string

		// Detect per-child column overrides (DEFAULT, NOT NULL) by comparing against the parent.
		parentKey := parentSchema + "." + table.PartitionOf
		parentColumns := table.PartitionParentColumns
		if parentTable, ok := allTables[parentKey]; ok {
			parentColumns = parentTable.Columns
		}
		if len(parentColumns) > 0 {
			parentCols := make(map[string]*ir.Column, len(parentColumns))
			for _, col := range parentColumns {
				parentCols[col.Name] = col
			}
			for _, col := range table.Columns {
				parentCol := parentCols[col.Name]
				if parentCol == nil {
					continue
				}
				var overrides []string
				childDefault := ""
				parentDefault := ""
				if col.DefaultValue != nil {
					childDefault = *col.DefaultValue
				}
				if parentCol.DefaultValue != nil {
					parentDefault = *parentCol.DefaultValue
				}
				if childDefault != parentDefault {
					if col.DefaultValue != nil {
						overrides = append(overrides, fmt.Sprintf("DEFAULT %s", *col.DefaultValue))
					}
				}
				if !col.IsNullable && parentCol.IsNullable {
					overrides = append(overrides, "NOT NULL")
				}
				if len(overrides) > 0 {
					elementParts = append(elementParts, fmt.Sprintf("    %s %s", ir.QuoteIdentifier(col.Name), strings.Join(overrides, " ")))
				}
			}
		}

		constraintParts, added, created, deferred := newTableConstraintsSQL(table, tableName, targetSchema, qualifySchema, createdTables, existingTables, suppressedInlineFKs, partitionIndexes)

		createPrefix := "CREATE TABLE IF NOT EXISTS"
		if table.Unlogged {
			createPrefix = "CREATE UNLOGGED TABLE IF NOT EXISTS"
		}

		allParts := append(elementParts, constraintParts...)
		var sql string
		if len(allParts) > 0 {
			sql = fmt.Sprintf("%s %s PARTITION OF %s (\n%s\n) %s%s;",
				createPrefix, tableName, parentName, strings.Join(allParts, ",\n"), table.PartitionBound, tableSuffix)
		} else {
			sql = fmt.Sprintf("%s %s PARTITION OF %s %s%s;", createPrefix, tableName, parentName, table.PartitionBound, tableSuffix)
		}
		return append([]string{sql}, added...), created, deferred
	}

	var parts []string
	createPrefix := "CREATE TABLE IF NOT EXISTS"
	if table.Unlogged {
		createPrefix = "CREATE UNLOGGED TABLE IF NOT EXISTS"
	}
	parts = append(parts, fmt.Sprintf("%s %s (", createPrefix, tableName))

	// Add columns. Inherited ones come from the parents named in INHERITS;
	// their local DEFAULT / NOT NULL follow the CREATE TABLE, unless the
	// child declares the column itself (see inherit.go).
	var columnParts []string
	for _, column := range table.Columns {
		if column.IsInherited && !inheritedColumnDeclaredInline(table, column, allTables) {
			continue
		}
		// Build column definition with SERIAL detection
		var builder strings.Builder
		writeColumnDefinitionToBuilder(&builder, table, column, targetSchema, qualifySchema, partitionIndexes)
		if inlineDeclarationNeedsDefaultNull(table, column, allTables) {
			builder.WriteString(" DEFAULT NULL")
		}
		columnParts = append(columnParts, fmt.Sprintf("    %s", builder.String()))
	}

	// Add LIKE clauses
	for _, likeClause := range table.LikeClauses {
		likeTableName := ir.QualifyEntityNameWithQuotesMode(likeClause.SourceSchema, likeClause.SourceTable, targetSchema, qualifySchema)
		likeSQL := fmt.Sprintf("LIKE %s", likeTableName)
		if likeClause.Options != "" {
			likeSQL += " " + likeClause.Options
		}
		columnParts = append(columnParts, fmt.Sprintf("    %s", likeSQL))
	}

	// Add constraints inline in the correct order (PRIMARY KEY, UNIQUE, FOREIGN KEY)
	constraintParts, added, created, deferred := newTableConstraintsSQL(table, tableName, targetSchema, qualifySchema, createdTables, existingTables, suppressedInlineFKs, partitionIndexes)
	columnParts = append(columnParts, constraintParts...)

	// CHECK constraints the child declares as well as inherits (see inherit.go)
	for _, def := range mergedInheritedCheckSQL(table, targetSchema, qualifySchema, allTables) {
		columnParts = append(columnParts, fmt.Sprintf("    %s", def))
	}

	parts = append(parts, strings.Join(columnParts, ",\n"))

	parts = append(parts, ")"+inheritsClauseSQL(table, targetSchema, qualifySchema)+tableSuffix+";")

	return append([]string{strings.Join(parts, "\n")}, added...), created, deferred
}

// newTableConstraintsSQL renders the constraints of a new table: the
// definitions inlined in its CREATE TABLE and the ALTER TABLE statements that
// must follow it. It also returns the constraints that these create and the
// foreign keys deferred until their referenced table exists.
func newTableConstraintsSQL(table *ir.Table, tableName string, targetSchema string, qualifySchema bool, createdTables map[string]bool, existingTables map[string]bool, suppressedInlineFKs map[string]bool, partitionIndexes *partitionIndexCreationPlan) ([]string, []string, []*ir.Constraint, []*deferredConstraint) {
	var inline, added []string
	var created []*ir.Constraint
	var deferred []*deferredConstraint
	inlinedIndexes := make(map[string]bool)
	currentKey := fmt.Sprintf("%s.%s", table.Schema, table.Name)
	for _, constraint := range getInlineConstraintsForTable(table) {
		// FKs bound to a unique/PK constraint being replaced by this migration
		// are created after the replacement instead (issue #439)
		if suppressedInlineFKs[constraintPathKey(constraint)] || partitionIndexes.defersConstraint(table, constraint) {
			continue
		}
		if shouldDeferConstraint(table, constraint, currentKey, createdTables, existingTables) ||
			partitionIndexes.defersForeignKey(table, constraint) {
			deferred = append(deferred, &deferredConstraint{
				table:      table,
				constraint: constraint,
			})
			continue
		}
		constraintDef := generateConstraintSQL(constraint, targetSchema, qualifySchema)
		if constraintDef == "" {
			continue
		}
		created = append(created, constraint)
		// CREATE TABLE silently drops an index constraint equal to an earlier
		// one (transformIndexConstraints in parse_utilcmd.c); ALTER TABLE keeps
		// it (issue #446).
		if key := indexConstraintKey(constraint); key != "" {
			if inlinedIndexes[key] {
				added = append(added, fmt.Sprintf("ALTER TABLE %s\nADD %s;", tableName, constraintDef))
				continue
			}
			inlinedIndexes[key] = true
		}
		inline = append(inline, fmt.Sprintf("    %s", constraintDef))
	}
	return inline, added, created, deferred
}

func shouldDeferConstraint(table *ir.Table, constraint *ir.Constraint, currentKey string, createdTables map[string]bool, existingTables map[string]bool) bool {
	if constraint == nil || constraint.Type != ir.ConstraintTypeForeignKey {
		return false
	}

	refSchema := constraint.ReferencedSchema
	if refSchema == "" {
		refSchema = table.Schema
	}
	if constraint.ReferencedTable == "" {
		return false
	}
	refKey := fmt.Sprintf("%s.%s", refSchema, constraint.ReferencedTable)
	if refKey == currentKey {
		// Self-referencing FK: safe to inline only if it targets the PK.
		// If it targets a non-PK UNIQUE constraint, defer it so the
		// UNIQUE exists before the FK is validated.
		return !selfRefFKTargetsPK(table, constraint)
	}

	// Check if the referenced table exists (either being created or already exists)
	if existingTables != nil && existingTables[refKey] {
		return false // Table exists, no need to defer
	}
	if createdTables != nil && createdTables[refKey] {
		return false // Table already created in this operation
	}

	// Referenced table doesn't exist yet, defer the constraint
	return true
}

// selfRefFKTargetsPK checks whether a self-referencing FK's referenced columns
// match the table's primary key columns in position order. Order matters for
// composite keys: PK (a,b) and UNIQUE (b,a) are different targets.
func selfRefFKTargetsPK(table *ir.Table, fk *ir.Constraint) bool {
	var pk *ir.Constraint
	for _, c := range table.Constraints {
		if c.Type == ir.ConstraintTypePrimaryKey {
			pk = c
			break
		}
	}
	if pk == nil {
		return false
	}
	if len(fk.ReferencedColumns) != len(pk.Columns) {
		return false
	}
	pkSorted := sortConstraintColumnsByPosition(pk.Columns)
	refSorted := sortConstraintColumnsByPosition(fk.ReferencedColumns)
	for i := range pkSorted {
		if pkSorted[i].Name != refSorted[i].Name {
			return false
		}
	}
	return true
}

// referencesIncludeKeyAddedHere reports whether constraint is a foreign key on
// this table that references a PRIMARY KEY or UNIQUE constraint with INCLUDE
// columns this migration adds to the same table.
func (td *tableDiff) referencesIncludeKeyAddedHere(constraint *ir.Constraint) bool {
	if constraint.Type != ir.ConstraintTypeForeignKey || constraint.ReferencedTable != td.Table.Name {
		return false
	}
	if constraint.ReferencedSchema != "" && constraint.ReferencedSchema != td.Table.Schema {
		return false
	}
	referenced := make(map[string]bool, len(constraint.ReferencedColumns))
	for _, column := range constraint.ReferencedColumns {
		referenced[column.Name] = true
	}
	for _, key := range td.AddedConstraints {
		if key.Type != ir.ConstraintTypePrimaryKey && key.Type != ir.ConstraintTypeUnique {
			continue
		}
		if len(key.IncludeColumns) == 0 || len(key.Columns) != len(referenced) {
			continue
		}
		matched := true
		for _, column := range key.Columns {
			if !referenced[column.Name] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// constraintDroppedWithColumns reports whether dropping any column in droppedColumnSet
// will implicitly remove the constraint. PostgreSQL drops dependent constraints as part
// of ALTER TABLE ... DROP COLUMN, so emitting an explicit DROP CONSTRAINT would be redundant.
func constraintDroppedWithColumns(constraint *ir.Constraint, droppedColumnSet map[string]bool) bool {
	if constraint == nil || len(droppedColumnSet) == 0 {
		return false
	}

	for _, column := range constraint.Columns {
		if droppedColumnSet[column.Name] {
			return true
		}
	}
	for _, column := range constraint.IncludeColumns {
		if droppedColumnSet[column] {
			return true
		}
	}

	return false
}

// collectDropPolicy emits DROP POLICY for a policy of this table.
// generateChildConstraintDropsSQL emits, right after this table dropped the
// named CHECK constraint, the drops of the copies its inheritance children
// also declared and therefore keep (see planInheritanceEffects).
func (td *tableDiff) generateChildConstraintDropsSQL(name string, targetSchema string, collector *diffCollector) {
	for _, drop := range td.ChildConstraintDrops {
		if drop.constraint != name {
			continue
		}
		childName := getTableNameWithSchema(drop.table.Schema, drop.table.Name, targetSchema)
		collector.collect(&diffContext{
			Type:                DiffTypeTableConstraint,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("%s.%s.%s", drop.table.Schema, drop.table.Name, name),
			Source:              drop.table,
			CanRunInTransaction: true,
		}, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", childName, ir.QuoteIdentifier(name)))
	}
}

func (td *tableDiff) collectDropPolicy(policy *ir.RLSPolicy, targetSchema string, collector *diffCollector) {
	tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
	sql := fmt.Sprintf("DROP POLICY IF EXISTS %s ON %s;", ir.QuoteIdentifier(policy.Name), tableName)

	context := &diffContext{
		Type:                DiffTypeTablePolicy,
		Operation:           DiffOperationDrop,
		Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, policy.Name),
		Source:              policy,
		CanRunInTransaction: true,
	}
	collector.collect(context, sql)
}

// exclusionReferencesColumns reports whether an EXCLUDE constraint's
// definition names any of the given columns inside an expression element,
// which pg_constraint.conkey does not record. (#591)
func exclusionReferencesColumns(constraint *ir.Constraint, columns map[string]bool) bool {
	return constraint != nil && constraint.Type == ir.ConstraintTypeExclusion &&
		exprReferencesAnyColumn(constraint.ExclusionDefinition, columns)
}

// policyReferencesColumns reports whether a policy's USING or WITH CHECK
// expression names any of the given columns. (#591)
func policyReferencesColumns(policy *ir.RLSPolicy, columns map[string]bool) bool {
	return policy != nil && (exprReferencesAnyColumn(policy.Using, columns) || exprReferencesAnyColumn(policy.WithCheck, columns))
}

// triggerReferencesColumns reports whether a trigger depends on any of the
// given columns through its UPDATE OF list or WHEN condition. (#591)
func triggerReferencesColumns(trigger *ir.Trigger, columns map[string]bool) bool {
	if trigger == nil || len(columns) == 0 {
		return false
	}
	for _, name := range trigger.UpdateColumns {
		if columns[name] {
			return true
		}
	}
	return exprReferencesAnyColumn(trigger.Condition, columns)
}

// indexReferencesColumns reports whether an index depends on any of the given
// columns, i.e. whether ALTER TABLE ... DROP COLUMN of one of them removes it:
// as a key or INCLUDE column, inside an expression, or in the partial-index
// predicate. (#591)
func indexReferencesColumns(index *ir.Index, columns map[string]bool) bool {
	if index == nil || len(columns) == 0 {
		return false
	}
	for _, col := range index.Columns {
		// pg_get_indexdef renders a key column as its (possibly quoted) name
		// and an expression column as the expression text.
		if columns[col.Name] || exprReferencesAnyColumn(col.Name, columns) {
			return true
		}
	}
	for _, name := range index.IncludeColumns {
		if columns[name] || exprReferencesAnyColumn(name, columns) {
			return true
		}
	}
	return index.IsPartial && exprReferencesAnyColumn(index.Where, columns)
}

// generateAlterTableStatements generates SQL statements for table modifications
// Note: DroppedTriggers are skipped here because they are already processed in the DROP phase
// (see generateDropTriggersFromModifiedTables in trigger.go)
// droppedTableSet contains "schema.table" keys for tables being dropped with CASCADE;
// FK constraints referencing these tables are skipped since CASCADE already removes them.
// droppedColumnSet contains column names being dropped from this table; constraints that
// depend on those columns are skipped because DROP COLUMN already removes them. (#384)
// preDroppedFKSet contains "schema.table.constraint" keys for FKs already dropped in the
// pre-drop step because they were bound to a replaced unique/PK constraint; their drop
// and modify entries are skipped since the pre-drop/post-add steps handle them. (#439)
// deferredFKSet contains "schema.table.constraint" keys of added FKs emitted by the
// post-add step (they target a key that is rebuilt in this migration); their normal
// and inline emission is skipped. (#591)
func (td *tableDiff) generateAlterTableStatements(targetSchema string, collector *diffCollector, droppedTableSet map[string]bool, droppedColumnSet map[string]bool, preDroppedFKSet map[string]bool, deferredFKSet map[string]bool) {
	// Persistence change (UNLOGGED to LOGGED or vice versa) should emit first
	// because PostgreSQL rewrites the heap so doing it before column/constraint
	// changes reduces data movement on subsequent steps
	if td.PersistenceChanged {
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		clause := "SET LOGGED"
		if td.Table.Unlogged {
			clause = "SET UNLOGGED"
		}
		sql := fmt.Sprintf("ALTER TABLE %s %s;", tableName, clause)

		context := &diffContext{
			Type:                DiffTypeTablePersistence,
			Operation:           DiffOperationAlter,
			Path:                fmt.Sprintf("%s.%s", td.Table.Schema, td.Table.Name),
			Source:              td.Table,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
	}

	// Policies that reference a column being re-created must go before the
	// DROP COLUMN they would otherwise block; the remaining policy drops keep
	// their usual place after the RLS changes below. (#591)
	for _, policy := range td.DroppedPolicies {
		if policyReferencesColumns(policy, td.RecreatedColumns) {
			td.collectDropPolicy(policy, targetSchema, collector)
		}
	}

	// Drop constraints first (before dropping columns) - already sorted by the Diff operation
	for _, constraint := range td.DroppedConstraints {
		// Skip constraints already removed by a dropped column. (#384)
		if constraintDroppedWithColumns(constraint, droppedColumnSet) {
			continue
		}

		// Skip FKs already dropped in the pre-drop step. (#439)
		if preDroppedFKSet[constraintPathKey(constraint)] {
			continue
		}

		// Skip FK constraints whose referenced table is being dropped with CASCADE,
		// since the CASCADE will already remove the constraint. (#382)
		if constraint.Type == ir.ConstraintTypeForeignKey && constraint.ReferencedTable != "" {
			refSchema := constraint.ReferencedSchema
			if refSchema == "" {
				refSchema = td.Table.Schema
			}
			refKey := refSchema + "." + constraint.ReferencedTable
			if droppedTableSet[refKey] {
				continue
			}
		}

		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		sql := fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", tableName, ir.QuoteIdentifier(constraint.Name))

		context := &diffContext{
			Type:                DiffTypeTableConstraint,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
			Source:              constraint,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
	}

	// Drop columns - already sorted by the Diff operation
	for _, column := range td.DroppedColumns {
		if td.PartitionDroppedColumns[column.Name] {
			continue
		}
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		// ONLY when an inheritance child keeps the column (see planInheritanceEffects)
		if td.DropColumnOnly[column.Name] {
			tableName = "ONLY " + tableName
		}
		sql := fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", tableName, ir.QuoteIdentifier(column.Name))

		context := &diffContext{
			Type:                DiffTypeTableColumn,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, column.Name),
			Source:              column,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
	}

	// Track constraints that are added inline with columns to avoid duplicate generation
	inlineConstraints := make(map[string]bool)

	// Add new columns - already sorted by the Diff operation
	for _, column := range td.AddedColumns {
		if td.PartitionAddedColumns[column.Name] {
			continue
		}

		// Check if column is part of any primary key constraint for NOT NULL handling
		isPartOfAnyPK := false
		for _, constraint := range td.AddedConstraints {
			if constraint.Type == ir.ConstraintTypePrimaryKey {
				for _, col := range constraint.Columns {
					if col.Name == column.Name {
						isPartOfAnyPK = true
						break
					}
				}
				if isPartOfAnyPK {
					break
				}
			}
		}

		// Build column type and strip schema prefix if it matches target schema
		columnType := formatColumnDataType(column)
		columnType = stripSchemaPrefix(columnType, targetSchema)
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)

		// Build and append all column clauses
		clauses := buildColumnClauses(column, isPartOfAnyPK, td.Table.Schema, targetSchema, false)

		// Check for single-column constraints that can be added inline
		var inlineConstraint string
		for _, constraint := range td.AddedConstraints {
			// Deferred FKs are emitted by the post-add step. (#591)
			if deferredFKSet[constraintPathKey(constraint)] {
				continue
			}
			// INCLUDE needs table-level syntax after all new columns exist.
			if len(constraint.IncludeColumns) > 0 {
				continue
			}
			// A self-referencing FK can only be inlined once its key exists; a
			// key with INCLUDE columns is created at table level below, so emit
			// the FK there too, after it.
			if td.referencesIncludeKeyAddedHere(constraint) {
				continue
			}
			// Only add inline for single-column constraints
			if len(constraint.Columns) == 1 && constraint.Columns[0].Name == column.Name {
				switch constraint.Type {
				case ir.ConstraintTypePrimaryKey:
					inlineConstraint = fmt.Sprintf(" CONSTRAINT %s PRIMARY KEY%s", ir.QuoteIdentifier(constraint.Name), deferrableClause(constraint))
				case ir.ConstraintTypeUnique:
					modifier := ""
					if constraint.NullsNotDistinct {
						modifier = " NULLS NOT DISTINCT"
					}
					inlineConstraint = fmt.Sprintf(" CONSTRAINT %s UNIQUE%s%s", ir.QuoteIdentifier(constraint.Name), modifier, deferrableClause(constraint))
				case ir.ConstraintTypeForeignKey:
					// For FK, use the generateForeignKeyClause with inline=true
					fkClause := generateForeignKeyClause(constraint, targetSchema, true)
					inlineConstraint = fmt.Sprintf(" CONSTRAINT %s%s", ir.QuoteIdentifier(constraint.Name), fkClause)
				case ir.ConstraintTypeCheck:
					// For CHECK, format the clause inline
					checkExpr := constraint.CheckClause
					// Strip "CHECK" prefix if present
					if len(checkExpr) >= 5 && strings.EqualFold(checkExpr[:5], "check") {
						checkExpr = strings.TrimSpace(checkExpr[5:])
					}
					checkExpr = strings.TrimSpace(checkExpr)
					// Ensure parentheses
					if !strings.HasPrefix(checkExpr, "(") {
						checkExpr = "(" + checkExpr + ")"
					}
					inlineConstraint = fmt.Sprintf(" CONSTRAINT %s CHECK %s", ir.QuoteIdentifier(constraint.Name), checkExpr)
				}

				if inlineConstraint != "" {
					inlineConstraints[constraint.Name] = true
					break
				}
			}
		}

		// Build base ALTER TABLE ADD COLUMN statement
		// Use newline format if there's an inline constraint for better readability
		var stmt string
		if inlineConstraint != "" {
			stmt = fmt.Sprintf("ALTER TABLE %s\nADD COLUMN %s %s%s%s",
				tableName, ir.QuoteIdentifier(column.Name), columnType, clauses, inlineConstraint)
		} else {
			stmt = fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s%s",
				tableName, ir.QuoteIdentifier(column.Name), columnType, clauses)
		}

		context := &diffContext{
			Type:                DiffTypeTableColumn,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, column.Name),
			Source:              column,
			CanRunInTransaction: true,
		}
		collector.collect(context, stmt+";")
	}

	// Add comments for new columns
	for _, column := range td.AddedColumns {
		if column.Comment != "" {
			tableName := qualifyColumnCommentTable(td.Table.Schema, td.Table.Name, targetSchema, false)
			sql := fmt.Sprintf("COMMENT ON COLUMN %s.%s IS %s;", tableName, ir.QuoteIdentifier(column.Name), quoteString(column.Comment))

			context := &diffContext{
				Type:                DiffTypeTableColumnComment,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, column.Name),
				Source:              column,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)
		}
	}

	// Modify existing columns - already sorted by the Diff operation
	for _, ColumnDiff := range td.ModifiedColumns {
		// Generate column modification statements and collect as a single step
		columnStatements := ColumnDiff.generateColumnSQL(td.Table.Schema, td.Table.Name, targetSchema)
		// Emit separate diffs for each column operation
		for _, stmt := range columnStatements {
			context := &diffContext{
				Type:                DiffTypeTableColumn,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, ColumnDiff.New.Name),
				Source:              ColumnDiff,
				CanRunInTransaction: true,
			}

			collector.collect(context, stmt)
		}
	}

	// Re-apply what inheritance descendants set on the columns added or
	// changed above (see planInheritanceEffects)
	for _, override := range td.ChildOverrides {
		for _, stmt := range override.diff.generateColumnSQL(override.table.Schema, override.table.Name, targetSchema) {
			collector.collect(&diffContext{
				Type:                DiffTypeTableColumn,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s.%s", override.table.Schema, override.table.Name, override.diff.New.Name),
				Source:              override.diff,
				CanRunInTransaction: true,
			}, stmt)
		}
	}

	// Add new constraints - already sorted by the Diff operation
	for _, constraint := range td.AddedConstraints {
		// Skip constraints that were already added inline with columns
		if inlineConstraints[constraint.Name] {
			continue
		}
		// Deferred FKs are emitted by the post-add step. (#591)
		if deferredFKSet[constraintPathKey(constraint)] {
			continue
		}

		switch constraint.Type {
		case ir.ConstraintTypeUnique:
			// Sort columns by position
			columns := sortConstraintColumnsByPosition(constraint.Columns)
			var columnNames []string
			for _, col := range columns {
				columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(columnNames) > 0 {
				columnNames[len(columnNames)-1] = columnNames[len(columnNames)-1] + " WITHOUT OVERLAPS"
			}
			tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
			modifier := ""
			if constraint.NullsNotDistinct {
				modifier = " NULLS NOT DISTINCT"
			}
			sql := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s UNIQUE%s (%s)%s%s;",
				tableName, ir.QuoteIdentifier(constraint.Name), modifier, strings.Join(columnNames, ", "), constraintIncludeClause(constraint), deferrableClause(constraint))

			context := &diffContext{
				Type:                DiffTypeTableConstraint,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
				Source:              constraint,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)

		case ir.ConstraintTypeCheck:
			// Ensure CHECK clause has outer parentheses around the full expression
			tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
			clause := ensureCheckClauseParens(constraint.CheckClause)
			suffix := ""
			if constraint.NoInherit {
				suffix += " NO INHERIT"
			}
			canonicalSQL := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s %s%s;",
				tableName, ir.QuoteIdentifier(constraint.Name), clause, suffix)

			context := &diffContext{
				Type:                DiffTypeTableConstraint,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
				Source:              constraint,
				CanRunInTransaction: true,
			}
			collector.collect(context, canonicalSQL)

		case ir.ConstraintTypeForeignKey:
			// Sort columns by position
			columns := sortConstraintColumnsByPosition(constraint.Columns)
			var columnNames []string
			for _, col := range columns {
				columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(columnNames) > 0 {
				columnNames[len(columnNames)-1] = "PERIOD " + columnNames[len(columnNames)-1]
			}

			tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
			canonicalSQL := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s FOREIGN KEY (%s) %s;",
				tableName, ir.QuoteIdentifier(constraint.Name),
				strings.Join(columnNames, ", "),
				generateForeignKeyClause(constraint, targetSchema, false))

			context := &diffContext{
				Type:                DiffTypeTableConstraint,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
				Source:              constraint,
				CanRunInTransaction: true,
			}
			collector.collect(context, canonicalSQL)

		case ir.ConstraintTypePrimaryKey:
			// Sort columns by position
			columns := sortConstraintColumnsByPosition(constraint.Columns)
			var columnNames []string
			for _, col := range columns {
				columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(columnNames) > 0 {
				columnNames[len(columnNames)-1] = columnNames[len(columnNames)-1] + " WITHOUT OVERLAPS"
			}
			tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
			sql := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s PRIMARY KEY (%s)%s%s;",
				tableName, ir.QuoteIdentifier(constraint.Name), strings.Join(columnNames, ", "), constraintIncludeClause(constraint), deferrableClause(constraint))

			context := &diffContext{
				Type:                DiffTypeTableConstraint,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
				Source:              constraint,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)

		case ir.ConstraintTypeExclusion:
			tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
			sql := fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s %s;",
				tableName, ir.QuoteIdentifier(constraint.Name), constraint.ExclusionDefinition)

			context := &diffContext{
				Type:                DiffTypeTableConstraint,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
				Source:              constraint,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)
		}
	}

	// Comments on the constraints added above (the post-add step comments
	// the deferred foreign keys it creates)
	for _, constraint := range td.AddedConstraints {
		if constraint.Comment != "" && !deferredFKSet[constraintPathKey(constraint)] {
			generateConstraintComment(constraint, targetSchema, DiffOperationCreate, collector)
		}
	}

	// Handle modified constraints - drop and recreate them as separate operations
	for _, ConstraintDiff := range td.ModifiedConstraints {
		// Skip FKs already dropped in the pre-drop step; the post-add step
		// recreates them from the desired-state definition. (#439)
		if preDroppedFKSet[constraintPathKey(ConstraintDiff.Old)] {
			continue
		}

		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		constraint := ConstraintDiff.New

		// Step 1: Drop the old constraint unless a dropped column already removes it. (#384)
		if !constraintDroppedWithColumns(ConstraintDiff.Old, droppedColumnSet) {
			dropSQL := fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", tableName, ir.QuoteIdentifier(ConstraintDiff.Old.Name))
			dropContext := &diffContext{
				Type:                DiffTypeTableConstraint,
				Operation:           DiffOperationDrop,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, ConstraintDiff.Old.Name),
				Source:              ConstraintDiff.Old,
				CanRunInTransaction: true,
			}
			collector.collect(dropContext, dropSQL)
			td.generateChildConstraintDropsSQL(ConstraintDiff.Old.Name, targetSchema, collector)
		}

		// Step 2: Add new constraint
		var addSQL string
		switch constraint.Type {
		case ir.ConstraintTypeUnique:
			// Sort columns by position
			columns := sortConstraintColumnsByPosition(constraint.Columns)
			var columnNames []string
			for _, col := range columns {
				columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(columnNames) > 0 {
				columnNames[len(columnNames)-1] = columnNames[len(columnNames)-1] + " WITHOUT OVERLAPS"
			}
			modifier := ""
			if constraint.NullsNotDistinct {
				modifier = " NULLS NOT DISTINCT"
			}
			addSQL = fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s UNIQUE%s (%s)%s%s;",
				tableName, ir.QuoteIdentifier(constraint.Name), modifier, strings.Join(columnNames, ", "), constraintIncludeClause(constraint), deferrableClause(constraint))

		case ir.ConstraintTypeCheck:
			// Add CHECK constraint with ensured outer parentheses
			suffix := ""
			if constraint.NoInherit {
				suffix += " NO INHERIT"
			}
			addSQL = fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s %s%s;",
				tableName, ir.QuoteIdentifier(constraint.Name), ensureCheckClauseParens(constraint.CheckClause), suffix)

		case ir.ConstraintTypeForeignKey:
			// Sort columns by position
			columns := sortConstraintColumnsByPosition(constraint.Columns)
			var columnNames []string
			for _, col := range columns {
				columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(columnNames) > 0 {
				columnNames[len(columnNames)-1] = "PERIOD " + columnNames[len(columnNames)-1]
			}

			addSQL = fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s FOREIGN KEY (%s) %s;",
				tableName, ir.QuoteIdentifier(constraint.Name),
				strings.Join(columnNames, ", "),
				generateForeignKeyClause(constraint, targetSchema, false))

		case ir.ConstraintTypePrimaryKey:
			// Sort columns by position
			columns := sortConstraintColumnsByPosition(constraint.Columns)
			var columnNames []string
			for _, col := range columns {
				columnNames = append(columnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(columnNames) > 0 {
				columnNames[len(columnNames)-1] = columnNames[len(columnNames)-1] + " WITHOUT OVERLAPS"
			}
			addSQL = fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s PRIMARY KEY (%s)%s%s;",
				tableName, ir.QuoteIdentifier(constraint.Name), strings.Join(columnNames, ", "), constraintIncludeClause(constraint), deferrableClause(constraint))

		case ir.ConstraintTypeExclusion:
			addSQL = fmt.Sprintf("ALTER TABLE %s\nADD CONSTRAINT %s %s;",
				tableName, ir.QuoteIdentifier(constraint.Name), constraint.ExclusionDefinition)
		}

		addContext := &diffContext{
			Type:                DiffTypeTableConstraint,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, constraint.Name),
			Source:              constraint,
			CanRunInTransaction: true,
		}

		collector.collect(addContext, addSQL)
		if constraint.Comment != "" {
			generateConstraintComment(constraint, targetSchema, DiffOperationCreate, collector)
		}
	}

	// Comment-only changes keep the constraint (#674). A foreign key dropped
	// in the pre-drop step is recreated by the post-add step, which writes
	// the desired comment with it.
	for _, change := range td.ConstraintCommentChanges {
		if preDroppedFKSet[constraintPathKey(change.Old)] {
			continue
		}
		generateConstraintComment(change.New, targetSchema, DiffOperationAlter, collector)
	}

	// Handle RLS changes
	for _, rlsChange := range td.RLSChanges {
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)

		// Handle ENABLE/DISABLE changes
		if rlsChange.Enabled != nil {
			var sql string
			var operation DiffOperation
			if *rlsChange.Enabled {
				sql = fmt.Sprintf("ALTER TABLE %s ENABLE ROW LEVEL SECURITY;", tableName)
				operation = DiffOperationCreate
			} else {
				sql = fmt.Sprintf("ALTER TABLE %s DISABLE ROW LEVEL SECURITY;", tableName)
				operation = DiffOperationDrop
			}

			context := &diffContext{
				Type:                DiffTypeTableRLS,
				Operation:           operation,
				Path:                fmt.Sprintf("%s.%s", td.Table.Schema, td.Table.Name),
				Source:              rlsChange,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)
		}

		// Handle FORCE/NO FORCE changes
		if rlsChange.Forced != nil {
			var sql string
			var operation DiffOperation
			if *rlsChange.Forced {
				sql = fmt.Sprintf("ALTER TABLE %s FORCE ROW LEVEL SECURITY;", tableName)
				operation = DiffOperationAlter
			} else {
				sql = fmt.Sprintf("ALTER TABLE %s NO FORCE ROW LEVEL SECURITY;", tableName)
				operation = DiffOperationAlter
			}

			context := &diffContext{
				Type:                DiffTypeTableRLS,
				Operation:           operation,
				Path:                fmt.Sprintf("%s.%s", td.Table.Schema, td.Table.Name),
				Source:              rlsChange,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)
		}
	}

	// Drop policies - already sorted by the Diff operation
	for _, policy := range td.DroppedPolicies {
		// Already dropped ahead of the column it depends on. (#591)
		if policyReferencesColumns(policy, td.RecreatedColumns) {
			continue
		}
		td.collectDropPolicy(policy, targetSchema, collector)
	}

	// Drop triggers - skipped here because they are already dropped in the DROP phase
	// (see generateDropTriggersFromModifiedTables in trigger.go)

	// Add triggers - already sorted by the Diff operation
	for _, trigger := range td.AddedTriggers {
		sql := generateTriggerSQLWithMode(trigger, targetSchema, collector.qualifySchema)

		context := &diffContext{
			Type:                DiffTypeTableTrigger,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, trigger.Name),
			Source:              trigger,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)

		if trigger.Comment != "" {
			generateTriggerComment(trigger, td.Table.Schema, td.Table.Name, targetSchema, DiffTypeTableTrigger, collector)
		}

		if trigger.EnabledState != ir.TriggerEnabledOrigin {
			generateTriggerEnabledState(trigger, td.Table.Schema, td.Table.Name, targetSchema, DiffTypeTableTrigger, collector)
		}
	}

	// Add policies - already sorted by the Diff operation
	for _, policy := range td.AddedPolicies {
		sql := generatePolicySQL(policy, targetSchema)

		context := &diffContext{
			Type:                DiffTypeTablePolicy,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, policy.Name),
			Source:              policy,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
	}

	// Modify triggers - already sorted by the Diff operation
	for _, triggerDiff := range td.ModifiedTriggers {
		structurallyEqual := triggersEqual(triggerDiff.Old, triggerDiff.New)
		commentChanged := triggerDiff.Old.Comment != triggerDiff.New.Comment
		enabledChanged := triggerDiff.Old.EnabledState != triggerDiff.New.EnabledState

		if !structurallyEqual {
			// Constraint triggers don't support CREATE OR REPLACE, so we need to DROP and CREATE
			if triggerDiff.New.IsConstraint {
				tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)

				// Step 1: DROP the old trigger
				dropSQL := fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;", ir.QuoteIdentifier(triggerDiff.Old.Name), tableName)
				dropContext := &diffContext{
					Type:                DiffTypeTableTrigger,
					Operation:           DiffOperationDrop,
					Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, triggerDiff.Old.Name),
					Source:              triggerDiff.Old,
					CanRunInTransaction: true,
				}
				collector.collect(dropContext, dropSQL)

				// Step 2: CREATE the new constraint trigger
				createSQL := generateTriggerSQLWithMode(triggerDiff.New, targetSchema, collector.qualifySchema)
				createContext := &diffContext{
					Type:                DiffTypeTableTrigger,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, triggerDiff.New.Name),
					Source:              triggerDiff.New,
					CanRunInTransaction: true,
				}
				collector.collect(createContext, createSQL)
			} else {
				// Use CREATE OR REPLACE for regular triggers
				sql := generateTriggerSQLWithMode(triggerDiff.New, targetSchema, collector.qualifySchema)

				context := &diffContext{
					Type:                DiffTypeTableTrigger,
					Operation:           DiffOperationAlter,
					Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, triggerDiff.New.Name),
					Source:              triggerDiff,
					CanRunInTransaction: true,
				}
				collector.collect(context, sql)
			}
		}

		// Emit COMMENT ON TRIGGER when the comment changed, or after structural recreation
		// so the desired comment is preserved.
		if commentChanged || (!structurallyEqual && triggerDiff.New.Comment != "") {
			generateTriggerComment(triggerDiff.New, td.Table.Schema, td.Table.Name, targetSchema, DiffTypeTableTrigger, collector)
		}

		// Emit ENABLE/DISABLE TRIGGER when the state changed, or after structural recreation
		// so non-default states (DISABLE, ENABLE REPLICA, ENABLE ALWAYS) are preserved.
		if enabledChanged || (!structurallyEqual && triggerDiff.New.EnabledState != ir.TriggerEnabledOrigin) {
			generateTriggerEnabledState(triggerDiff.New, td.Table.Schema, td.Table.Name, targetSchema, DiffTypeTableTrigger, collector)
		}
	}

	// Modify policies - already sorted by the Diff operation
	for _, policyDiff := range td.ModifiedPolicies {
		// Check if this policy needs to be recreated (DROP + CREATE)
		if needsRecreate(policyDiff.Old, policyDiff.New) {
			tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
			// Drop and recreate policy for modification
			sql := fmt.Sprintf("DROP POLICY IF EXISTS %s ON %s;", ir.QuoteIdentifier(policyDiff.Old.Name), tableName)

			context := &diffContext{
				Type:                DiffTypeTablePolicy,
				Operation:           DiffOperationDrop,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, policyDiff.Old.Name),
				Source:              policyDiff,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)

			sql = generatePolicySQL(policyDiff.New, targetSchema)
			context = &diffContext{
				Type:                DiffTypeTablePolicy,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, policyDiff.New.Name),
				Source:              policyDiff,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)

			if policyDiff.New.Comment != "" {
				sql = fmt.Sprintf("COMMENT ON POLICY %s ON %s IS %s;",
					ir.QuoteIdentifier(policyDiff.New.Name), tableName, quoteString(policyDiff.New.Comment))
				context = &diffContext{
					Type:                DiffTypeTablePolicy,
					Operation:           DiffOperationAlter,
					Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, policyDiff.New.Name),
					Source:              policyDiff,
					CanRunInTransaction: true,
				}
				collector.collect(context, sql)
			}
		} else {
			// Use ALTER POLICY for simple changes
			sql := generateAlterPolicySQL(policyDiff.Old, policyDiff.New, targetSchema)

			context := &diffContext{
				Type:                DiffTypeTablePolicy,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, policyDiff.New.Name),
				Source:              policyDiff,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)
		}
	}

	for _, change := range td.StorageChanges {
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		collector.collect(&diffContext{
			Type:                DiffTypeTable,
			Operation:           DiffOperationAlter,
			Path:                fmt.Sprintf("%s.%s", td.Table.Schema, td.Table.Name),
			Source:              td.Table,
			CanRunInTransaction: true,
		}, fmt.Sprintf("ALTER TABLE %s %s;", tableName, change))
	}

	// Handle table comment changes
	if td.CommentChanged {
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		var sql string
		if td.NewComment == "" {
			sql = fmt.Sprintf("COMMENT ON TABLE %s IS NULL;", tableName)
		} else {
			sql = fmt.Sprintf("COMMENT ON TABLE %s IS %s;", tableName, quoteString(td.NewComment))
		}

		context := &diffContext{
			Type:                DiffTypeTableComment,
			Operation:           DiffOperationAlter,
			Path:                fmt.Sprintf("%s.%s", td.Table.Schema, td.Table.Name),
			Source:              td,
			CanRunInTransaction: true,
		}
		collector.collect(context, sql)
	}

	// Handle column comment changes
	for _, colDiff := range td.ModifiedColumns {
		if colDiff.Old.Comment != colDiff.New.Comment {
			tableName := qualifyColumnCommentTable(td.Table.Schema, td.Table.Name, targetSchema, false)
			var sql string
			if colDiff.New.Comment == "" {
				sql = fmt.Sprintf("COMMENT ON COLUMN %s.%s IS NULL;", tableName, ir.QuoteIdentifier(colDiff.New.Name))
			} else {
				sql = fmt.Sprintf("COMMENT ON COLUMN %s.%s IS %s;", tableName, ir.QuoteIdentifier(colDiff.New.Name), quoteString(colDiff.New.Comment))
			}

			context := &diffContext{
				Type:                DiffTypeTableColumnComment,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s.%s", td.Table.Schema, td.Table.Name, colDiff.New.Name),
				Source:              colDiff,
				CanRunInTransaction: true,
			}
			collector.collect(context, sql)
		}
	}

	// Handle index modifications using shared function
	generateIndexModifications(
		td.DroppedIndexes,
		td.AddedIndexes,
		td.ModifiedIndexes,
		td.RecreatedColumns,
		targetSchema,
		DiffTypeTableIndex,
		DiffTypeTableIndexComment,
		collector,
	)
}

// ensureCheckClauseParens guarantees that a CHECK clause string contains
// exactly one pair of outer parentheses around the full boolean expression.
// It expects input in the form: "CHECK <expr>" or "CHECK(<expr>)" or "CHECK (<expr>)".
func ensureCheckClauseParens(s string) string {
	t := strings.TrimSpace(s)
	// Normalize leading "CHECK" token
	if len(t) >= 5 && strings.EqualFold(t[:5], "check") {
		t = t[5:]
	}
	expr := strings.TrimSpace(t)

	// Check if expression is already properly wrapped in parentheses
	// by counting parenthesis depth to ensure the outer pair wraps the full expression
	if len(expr) >= 2 && expr[0] == '(' {
		depth := 0
		for i := 0; i < len(expr); i++ {
			switch expr[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					if i == len(expr)-1 {
						// The outermost paren pair wraps the full expression
						return "CHECK " + expr
					}
					// Leading '(' closes before the end -> not fully wrapped
					break
				}
			}
		}
	}

	return "CHECK (" + expr + ")"
}

// writeColumnDefinitionToBuilder builds column definitions with SERIAL detection and proper formatting
// This is moved from ir/table.go to consolidate SQL generation in the diff module
// A PRIMARY KEY postponed until the partitions exist (see
// partitionIndexCreationPlan) does not mark its columns NOT NULL inline, so
// the column definitions carry NOT NULL themselves, as pg_dump writes them.
func writeColumnDefinitionToBuilder(builder *strings.Builder, table *ir.Table, column *ir.Column, targetSchema string, qualifySchema bool, partitionIndexes *partitionIndexCreationPlan) {
	builder.WriteString(ir.QuoteIdentifier(column.Name))
	builder.WriteString(" ")

	// Data type - handle array types and precision/scale for appropriate types
	dataType := formatColumnDataTypeForCreate(column)

	// Strip schema prefix if it matches the target schema (unless forced qualification
	// is on, in which case the schema-qualified type name is preserved).
	dataType = stripSchemaPrefixMode(dataType, targetSchema, qualifySchema)

	builder.WriteString(dataType)

	// Check if column is part of any primary key constraint for NOT NULL handling
	isPartOfAnyPK := false
	for _, constraint := range table.Constraints {
		if constraint.Type == ir.ConstraintTypePrimaryKey && !partitionIndexes.defersConstraint(table, constraint) {
			for _, col := range constraint.Columns {
				if col.Name == column.Name {
					isPartOfAnyPK = true
					break
				}
			}
			if isPartOfAnyPK {
				break
			}
		}
	}

	// Build and append all column clauses
	clauses := buildColumnClauses(column, isPartOfAnyPK, table.Schema, targetSchema, qualifySchema)
	builder.WriteString(clauses)
}

// buildColumnClauses builds the SQL clauses for a column definition (works for both CREATE TABLE and ALTER TABLE)
// Returns the clauses as a string to be appended to the column name and type
// Order follows PostgreSQL documentation: https://www.postgresql.org/docs/current/sql-altertable.html
func buildColumnClauses(column *ir.Column, isPartOfAnyPK bool, tableSchema string, targetSchema string, qualifySchema bool) string {
	var parts []string

	// 0. COLLATE directly follows the data type (issue #593)
	if column.Collation != "" {
		parts = append(parts, "COLLATE "+stripSchemaPrefixMode(column.Collation, targetSchema, qualifySchema))
	}

	// 1. Identity columns (must come early, before DEFAULT)
	if column.Identity != nil {
		if clause := FormatIdentityClause(column); clause != "" {
			parts = append(parts, clause)
		}
	}

	// 2. DEFAULT (skip for SERIAL, identity, or generated columns)
	if column.DefaultValue != nil && column.Identity == nil && !column.IsGenerated && !isSerialColumn(column) {
		// DefaultValue is already normalized by ir.normalizeColumn
		// (schema qualifiers and sequence references are handled there)
		parts = append(parts, fmt.Sprintf("DEFAULT %s", *column.DefaultValue))
	}

	// 3. Generated column syntax (must come before constraints)
	if column.IsGenerated && column.GeneratedExpr != nil {
		kind := "STORED"
		if column.GeneratedKind == "v" {
			kind = "VIRTUAL"
		}
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", *column.GeneratedExpr, kind))
	}

	// 4. NOT NULL (skip for PK including multi-column PKs, identity, and SERIAL)
	if !column.IsNullable && column.Identity == nil && !isSerialColumn(column) && !isPartOfAnyPK {
		parts = append(parts, "NOT NULL")
	}

	// Note: No inline constraints (PRIMARY KEY, UNIQUE, FOREIGN KEY) are added here
	// ALL constraints are now handled as table-level constraints for consistency
	// This ensures all constraint names are preserved and provides cleaner formatting

	if len(parts) == 0 {
		return ""
	}

	result := " " + strings.Join(parts, " ")
	return result
}

// identityTypeBounds returns PostgreSQL's signed integer min and max bounds
// for an identity column's data type (smallint, integer, or bigint).
func identityTypeBounds(dataType string) (minVal, maxVal int64) {
	switch strings.ToLower(strings.TrimSpace(dataType)) {
	case "smallint", "int2":
		return math.MinInt16, math.MaxInt16
	case "integer", "int", "int4":
		return math.MinInt32, math.MaxInt32
	default:
		return math.MinInt64, math.MaxInt64
	}
}

// FormatIdentityClause renders the GENERATED ... AS IDENTITY clause
// along with any non-default sequence options in parentheses.
func FormatIdentityClause(column *ir.Column) string {
	if column == nil || column.Identity == nil {
		return ""
	}
	id := column.Identity
	if id.Generation != "ALWAYS" && id.Generation != "BY DEFAULT" {
		return ""
	}
	base := fmt.Sprintf("GENERATED %s AS IDENTITY", id.Generation)

	opts := formatIdentitySequenceOptions(id, column.DataType)
	if len(opts) == 0 {
		return base
	}
	return fmt.Sprintf("%s (%s)", base, strings.Join(opts, " "))
}

// IdentitySequenceSpec holds the resolved sequence bounds and start value for
// an identity column after applying PostgreSQL defaults for its type and direction.
type IdentitySequenceSpec struct {
	Increment      int64
	Ascending      bool
	TypeMin        int64
	TypeMax        int64
	DefaultMin     int64
	DefaultMax     int64
	EffectiveMin   int64
	EffectiveMax   int64
	DefaultStart   int64
	EffectiveStart int64
}

// ResolveIdentitySequenceSpec computes the effective sequence bounds and start
// value for an identity column.
func ResolveIdentitySequenceSpec(column *ir.Column) IdentitySequenceSpec {
	var dataType string
	var id *ir.Identity
	if column != nil {
		dataType = column.DataType
		id = column.Identity
	}
	typeMin, typeMax := identityTypeBounds(dataType)

	increment := int64(1)
	if id != nil && id.Increment != nil {
		increment = *id.Increment
	}
	ascending := increment > 0

	defaultMin := int64(1)
	defaultMax := typeMax
	if !ascending {
		defaultMin = typeMin
		defaultMax = -1
	}

	effectiveMin := defaultMin
	if id != nil && id.Minimum != nil {
		effectiveMin = *id.Minimum
	}
	effectiveMax := defaultMax
	if id != nil && id.Maximum != nil {
		effectiveMax = *id.Maximum
	}

	defaultStart := effectiveMin
	if !ascending {
		defaultStart = effectiveMax
	}
	effectiveStart := defaultStart
	if id != nil && id.Start != nil {
		effectiveStart = *id.Start
	}

	return IdentitySequenceSpec{
		Increment:      increment,
		Ascending:      ascending,
		TypeMin:        typeMin,
		TypeMax:        typeMax,
		DefaultMin:     defaultMin,
		DefaultMax:     defaultMax,
		EffectiveMin:   effectiveMin,
		EffectiveMax:   effectiveMax,
		DefaultStart:   defaultStart,
		EffectiveStart: effectiveStart,
	}
}

func formatIdentitySequenceOptions(id *ir.Identity, dataType string) []string {
	spec := ResolveIdentitySequenceSpec(&ir.Column{DataType: dataType, Identity: id})

	var opts []string
	if id.Start != nil && *id.Start != spec.DefaultStart {
		opts = append(opts, fmt.Sprintf("START WITH %d", *id.Start))
	}
	if spec.Increment != 1 {
		opts = append(opts, fmt.Sprintf("INCREMENT BY %d", spec.Increment))
	}
	if spec.EffectiveMin != spec.DefaultMin {
		opts = append(opts, fmt.Sprintf("MINVALUE %d", spec.EffectiveMin))
	}
	if spec.EffectiveMax != spec.DefaultMax {
		opts = append(opts, fmt.Sprintf("MAXVALUE %d", spec.EffectiveMax))
	}
	if id.Cache != nil && *id.Cache != 1 {
		opts = append(opts, fmt.Sprintf("CACHE %d", *id.Cache))
	}
	if id.Cycle {
		opts = append(opts, "CYCLE")
	}

	return opts
}

// isSerialColumn reports whether a column was created with the SERIAL
// shorthand. The IR flags this only when the default's sequence is owned by
// the column and named <table>_<column>_seq; a column that references a
// shared or custom-named sequence keeps its explicit DEFAULT (issue #573).
func isSerialColumn(column *ir.Column) bool {
	return column.IsSerial
}

// formatColumnDataType formats a column's data type with appropriate modifiers for ALTER TABLE statements
func formatColumnDataType(column *ir.Column) string {
	dataType := column.DataType

	// Handle SERIAL types
	if isSerialColumn(column) {
		switch column.DataType {
		case "smallint", "int2":
			return "smallserial"
		case "bigint", "int8":
			return "bigserial"
		default:
			return "serial"
		}
	}

	// Keep terse forms like timestamptz as preferred

	// Add precision/scale/length modifiers
	if column.MaxLength != nil && (dataType == "varchar" || dataType == "character varying") {
		return fmt.Sprintf("varchar(%d)", *column.MaxLength)
	} else if column.MaxLength != nil && dataType == "character" {
		return fmt.Sprintf("character(%d)", *column.MaxLength)
	} else if column.Precision != nil && column.Scale != nil && (dataType == "numeric" || dataType == "decimal") {
		return fmt.Sprintf("%s(%d,%d)", dataType, *column.Precision, *column.Scale)
	} else if column.Precision != nil && (dataType == "numeric" || dataType == "decimal") {
		return fmt.Sprintf("%s(%d)", dataType, *column.Precision)
	}

	return dataType
}

// formatColumnDataTypeForCreate formats a column's data type with appropriate modifiers for CREATE TABLE statements
func formatColumnDataTypeForCreate(column *ir.Column) string {
	dataType := column.DataType

	// Handle SERIAL types (uppercase for CREATE TABLE)
	if isSerialColumn(column) {
		switch column.DataType {
		case "smallint", "int2":
			return "SMALLSERIAL"
		case "bigint", "int8":
			return "BIGSERIAL"
		default:
			return "SERIAL"
		}
	}

	// Keep timestamptz as-is for CREATE TABLE (don't convert to verbose form)

	// Add precision/scale/length modifiers
	if column.MaxLength != nil && (dataType == "varchar" || dataType == "character varying") {
		return fmt.Sprintf("varchar(%d)", *column.MaxLength)
	} else if column.MaxLength != nil && dataType == "character" {
		return fmt.Sprintf("character(%d)", *column.MaxLength)
	} else if column.Precision != nil && column.Scale != nil && (dataType == "numeric" || dataType == "decimal") {
		return fmt.Sprintf("%s(%d,%d)", dataType, *column.Precision, *column.Scale)
	} else if column.Precision != nil && (dataType == "numeric" || dataType == "decimal") {
		return fmt.Sprintf("%s(%d)", dataType, *column.Precision)
	}

	return dataType
}

// indexesStructurallyEqual compares two indexes for structural equality
// excluding comments and other metadata that don't require index recreation
func indexesStructurallyEqual(oldIndex, newIndex *ir.Index) bool {
	// Compare basic properties that would require recreation
	if oldIndex.Type != newIndex.Type ||
		oldIndex.Method != newIndex.Method ||
		oldIndex.IsPartial != newIndex.IsPartial ||
		oldIndex.IsExpression != newIndex.IsExpression ||
		oldIndex.NullsNotDistinct != newIndex.NullsNotDistinct ||
		oldIndex.Where != newIndex.Where {
		return false
	}

	// Compare column count
	if len(oldIndex.Columns) != len(newIndex.Columns) {
		return false
	}

	// Compare each column's properties
	for i, oldCol := range oldIndex.Columns {
		newCol := newIndex.Columns[i]
		if oldCol.Name != newCol.Name ||
			oldCol.Position != newCol.Position ||
			oldCol.Direction != newCol.Direction ||
			oldCol.NullOrder != newCol.NullOrder ||
			oldCol.Operator != newCol.Operator ||
			stripSchemaPrefix(oldCol.Collation, oldIndex.Schema) != stripSchemaPrefix(newCol.Collation, newIndex.Schema) {
			return false
		}
	}

	// Compare INCLUDE columns
	if len(oldIndex.IncludeColumns) != len(newIndex.IncludeColumns) {
		return false
	}
	for i, oldCol := range oldIndex.IncludeColumns {
		if oldCol != newIndex.IncludeColumns[i] {
			return false
		}
	}

	// Compare storage parameters (reloptions) — order-insensitive
	oldParams := make([]string, len(oldIndex.StorageParameters))
	newParams := make([]string, len(newIndex.StorageParameters))
	copy(oldParams, oldIndex.StorageParameters)
	copy(newParams, newIndex.StorageParameters)
	sort.Strings(oldParams)
	sort.Strings(newParams)
	if len(oldParams) != len(newParams) {
		return false
	}
	for i := range oldParams {
		if oldParams[i] != newParams[i] {
			return false
		}
	}

	return true
}

// generateForeignKeyClause generates the REFERENCES clause with all foreign key options
// Works for both inline single-column and multi-column constraint foreign keys
func generateForeignKeyClause(constraint *ir.Constraint, targetSchema string, inline bool) string {
	return generateForeignKeyClauseMode(constraint, targetSchema, inline, false)
}

// generateForeignKeyClauseMode is like generateForeignKeyClause, but when qualifySchema
// is true the referenced table is always schema-qualified, even within the target schema.
func generateForeignKeyClauseMode(constraint *ir.Constraint, targetSchema string, inline bool, qualifySchema bool) string {
	referencedTableName := getTableNameWithSchemaMode(constraint.ReferencedSchema, constraint.ReferencedTable, targetSchema, qualifySchema)

	var clause string
	if inline {
		clause = fmt.Sprintf(" REFERENCES %s", referencedTableName)
	} else {
		clause = fmt.Sprintf("REFERENCES %s", referencedTableName)
	}

	// Add referenced columns - always with space for consistency
	if len(constraint.ReferencedColumns) > 0 {
		if len(constraint.ReferencedColumns) == 1 {
			// Single column
			clause += fmt.Sprintf(" (%s)", ir.QuoteIdentifier(constraint.ReferencedColumns[0].Name))
		} else {
			// Multiple columns - sort by position
			refColumns := sortConstraintColumnsByPosition(constraint.ReferencedColumns)
			var refColumnNames []string
			for _, col := range refColumns {
				refColumnNames = append(refColumnNames, ir.QuoteIdentifier(col.Name))
			}
			if constraint.IsTemporal && len(refColumnNames) > 0 {
				refColumnNames[len(refColumnNames)-1] = "PERIOD " + refColumnNames[len(refColumnNames)-1]
			}
			clause += fmt.Sprintf(" (%s)", strings.Join(refColumnNames, ", "))
		}
	}

	if constraint.MatchFull {
		clause += " MATCH FULL"
	}

	// Add referential actions
	if constraint.UpdateRule != "" && constraint.UpdateRule != "NO ACTION" {
		clause += fmt.Sprintf(" ON UPDATE %s", constraint.UpdateRule)
	}
	clause += onDeleteClause(constraint)

	// Add deferrable clause
	if constraint.Deferrable {
		if constraint.InitiallyDeferred {
			clause += " DEFERRABLE INITIALLY DEFERRED"
		} else {
			clause += " DEFERRABLE"
		}
	}

	return clause
}
