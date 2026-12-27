package diff

import (
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// Partition attachment changes (issue #639).
//
// PostgreSQL cannot alter a partition's bound in place, and a partition cannot
// change parent without leaving the old one, so a changed parent or bound is
// applied as DETACH + ATTACH. The two halves are deliberately far apart:
//
//   - Every DETACH runs in the drop phase, before tables are dropped and before
//     any table is created. A child whose old parent is dropped must leave it
//     before DROP ... CASCADE takes it along, and sibling partitions whose
//     bounds shift against each other, or new partitions created in the space
//     a re-bounded sibling gives up, would overlap while the old bound is
//     still in place.
//   - Every ATTACH runs at the end of the table modifications, once the child
//     has the columns and constraints the parent requires of it, and before
//     the deferred foreign keys, since a foreign key that references the
//     child through a key it only gains from its parent waits for the attach
//     (see planFKRecreationForReplacedConstraints).
//
// Constraints follow the child across the two halves. DETACH turns the copies
// of the parent's PRIMARY KEY, UNIQUE and FOREIGN KEY constraints into local
// constraints of the child (its CHECK copies already appear in the IR), so
// withConstraintsRetainedByDetach adds them to the old state before the diff:
// a standalone table that declares the same constraint keeps it, one that does
// not drops it. ATTACH in turn adopts an existing copy that matches the new
// parent's constraint, so keepConstraintsAdoptedByAttach leaves those in place
// rather than rebuilding the index or re-validating the foreign key.
//
// Not handled: DETACH fails when rows of the partition are referenced through
// a foreign key that points at the parent (PostgreSQL checks the referencing
// rows at detach time). Dropping and re-validating such foreign keys around
// the re-attach is left to the operator.
//
// Both halves normally run in the same transaction. A step between them that
// must run on its own (CREATE INDEX CONCURRENTLY, VALIDATE CONSTRAINT, a
// directive) commits the DETACH before the ATTACH, as it does for the foreign
// keys dropped and recreated around a replaced key (fkPreDrops/fkPostAdds);
// the partition's rows are then missing from the parent until the ATTACH
// runs, and a failure in between leaves them so until the next apply.

// partitionParentSchema returns the schema of the table's partition parent, or
// "" when the table is not a partition.
func partitionParentSchema(table *ir.Table) string {
	if table.PartitionOf == "" {
		return ""
	}
	if table.PartitionOfSchema != "" {
		return table.PartitionOfSchema
	}
	return table.Schema
}

// partitionParentKey returns the schema.table key of the table's partition
// parent, or "" when the table is not a partition.
func partitionParentKey(table *ir.Table) string {
	if table.PartitionOf == "" {
		return ""
	}
	return partitionParentSchema(table) + "." + table.PartitionOf
}

// partitionChanged reports whether the table's partition parent or bound
// differs between the two states.
func partitionChanged(oldTable, newTable *ir.Table) bool {
	return oldTable.PartitionOf != newTable.PartitionOf ||
		partitionParentSchema(oldTable) != partitionParentSchema(newTable) ||
		oldTable.PartitionBound != newTable.PartitionBound
}

// partitionColumnSource returns the ancestor that supplies newly added columns
// to a partition. Follow only links that remain attached during ALTER TABLE.
// If a partition is detached to change its parent or bound, it adds its own
// columns before ATTACH, which also supplies them to any children it keeps.
func partitionColumnSource(oldTable, newTable *ir.Table, oldTables, newTables map[string]*ir.Table) *ir.Table {
	var source *ir.Table
	for oldTable.PartitionOf != "" && !partitionChanged(oldTable, newTable) {
		parentKey := partitionParentKey(newTable)
		oldTable, newTable = oldTables[parentKey], newTables[parentKey]
		if oldTable == nil || newTable == nil || oldTable.IsExternal || newTable.IsExternal {
			return nil
		}
		source = newTable
	}
	return source
}

// columnAfterPartitionParent returns what a partition's column looks like once
// the ALTER TABLE statements of the ancestor supplying it (see
// partitionColumnSource) have reached the partition: they carry the type, and
// overwrite the DEFAULT, NOT NULL and generation expression they change.
func columnAfterPartitionParent(column, oldSource, newSource *ir.Column, targetSchema string) *ir.Column {
	arrived := *column
	typeChanged := columnTypeChanged(oldSource, newSource, targetSchema)
	// A type change can drop the old DEFAULT and set it again
	if columnDefault(oldSource) != columnDefault(newSource) || (typeChanged && columnDefault(oldSource) != "") {
		arrived.DefaultValue = newSource.DefaultValue
	}
	if oldSource.IsNullable != newSource.IsNullable {
		// A NOT NULL the partition declares itself survives the parent's DROP
		// NOT NULL (PostgreSQL 18+)
		if !newSource.IsNullable || !column.IsLocalNotNull {
			arrived.IsNullable = newSource.IsNullable
		}
	}
	if oldSource.IsGenerated != newSource.IsGenerated || generatedExpr(oldSource) != generatedExpr(newSource) {
		arrived.IsGenerated = newSource.IsGenerated
		arrived.GeneratedExpr = newSource.GeneratedExpr
	}
	return &arrived
}

// dropChecksSuppliedByPartitionParent removes the CHECK constraint changes that
// reach a partition from the ancestors it stays attached to. PostgreSQL rejects
// adding such a constraint a second time and dropping an inherited one.
func (td *tableDiff) dropChecksSuppliedByPartitionParent(oldTable, newTable *ir.Table, oldTables, newTables map[string]*ir.Table) {
	inheritable := func(table *ir.Table, name string) *ir.Constraint {
		if c := table.Constraints[name]; c != nil && c.Type == ir.ConstraintTypeCheck && !c.NoInherit {
			return c
		}
		return nil
	}
	// The change an attached ancestor makes to its CHECK of that name
	supplied := func(name string) (before, after *ir.Constraint) {
		oldTable, newTable := oldTable, newTable
		for oldTable.PartitionOf != "" && !partitionChanged(oldTable, newTable) {
			parentKey := partitionParentKey(newTable)
			oldTable, newTable = oldTables[parentKey], newTables[parentKey]
			if oldTable == nil || newTable == nil || oldTable.IsExternal || newTable.IsExternal {
				return nil, nil
			}
			before, after = inheritable(oldTable, name), inheritable(newTable, name)
			if before != nil || after != nil {
				return before, after
			}
		}
		return nil, nil
	}
	arrived := func(old, new *ir.Constraint) {
		td.AfterPartitionParent = true
		if new.Comment != "" {
			td.ConstraintCommentChanges = append(td.ConstraintCommentChanges, &ConstraintDiff{Old: old, New: new})
		}
	}
	td.AddedConstraints = slices.DeleteFunc(td.AddedConstraints, func(c *ir.Constraint) bool {
		before, after := supplied(c.Name)
		if before != nil || after == nil || after.CheckClause != c.CheckClause {
			return false
		}
		arrived(c, c)
		return true
	})
	td.DroppedConstraints = slices.DeleteFunc(td.DroppedConstraints, func(c *ir.Constraint) bool {
		before, _ := supplied(c.Name)
		return before != nil
	})
	td.ModifiedConstraints = slices.DeleteFunc(td.ModifiedConstraints, func(cd *ConstraintDiff) bool {
		before, after := supplied(cd.New.Name)
		if before == nil || after == nil || after.CheckClause != cd.New.CheckClause {
			return false
		}
		arrived(cd.Old, cd.New)
		return true
	})
}

// diffPartition records a changed partition parent or bound on the diff.
func diffPartition(diff *tableDiff, oldTable, newTable *ir.Table) {
	if !partitionChanged(oldTable, newTable) {
		return
	}
	diff.PartitionChanged = true
	diff.OldPartitionOf = oldTable.PartitionOf
	diff.OldPartitionOfSchema = partitionParentSchema(oldTable)
}

// resolveInheritedConstraint returns the definition behind the constraint
// named name on table, following inherited copies up the partition hierarchy.
// A partition's IR holds its own constraints but not the copies it inherits,
// so when table is itself a partition the name may be that of a copy, which
// its InheritedConstraints map ties to the constraint one level up; tables
// keys every table in the schema by schema.name.
func resolveInheritedConstraint(tables map[string]*ir.Table, table *ir.Table, name string) *ir.Constraint {
	for table != nil {
		if constraint := table.Constraints[name]; constraint != nil {
			return constraint
		}
		if table.PartitionOf == "" {
			return nil
		}
		parentName := ""
		for candidate, copyName := range table.InheritedConstraints {
			if copyName == name {
				parentName = candidate
				break
			}
		}
		if parentName == "" {
			return nil
		}
		table, name = tables[partitionParentKey(table)], parentName
	}
	return nil
}

// effectiveConstraints lists the constraints a partition parent passes on to
// its partitions: its own, plus the copies it inherits when it is itself a
// partition, resolved to their definitions.
func effectiveConstraints(tables map[string]*ir.Table, table *ir.Table) []*ir.Constraint {
	constraints := make([]*ir.Constraint, 0, len(table.Constraints)+len(table.InheritedConstraints))
	for _, constraint := range table.Constraints {
		constraints = append(constraints, constraint)
	}
	for parentName := range table.InheritedConstraints {
		if source := resolveInheritedConstraint(tables, tables[partitionParentKey(table)], parentName); source != nil {
			constraints = append(constraints, source)
		}
	}
	return constraints
}

// withConstraintsRetainedByDetach returns a copy of the partition oldTable
// whose constraints include the copies of its parent's primary key, unique and
// foreign key constraints, under the names PostgreSQL gave them on the child.
// The inspector leaves those copies out of a partition's IR, but once the table
// is detached they are ordinary local constraints: a desired standalone table
// that declares the same constraint under the same name must not add it again
// (PostgreSQL refuses a second primary key), and one that does not declare it
// must drop it. Copies whose catalog name is unknown are left out. tables keys
// every table of the old state by schema.name.
func withConstraintsRetainedByDetach(oldTable *ir.Table, tables map[string]*ir.Table) *ir.Table {
	parent := tables[partitionParentKey(oldTable)]
	if parent == nil || len(oldTable.InheritedConstraints) == 0 {
		return oldTable
	}
	table := *oldTable
	table.Constraints = make(map[string]*ir.Constraint, len(oldTable.Constraints)+len(oldTable.InheritedConstraints))
	for name, constraint := range oldTable.Constraints {
		table.Constraints[name] = constraint
	}
	for parentName, childName := range oldTable.InheritedConstraints {
		source := resolveInheritedConstraint(tables, parent, parentName)
		if source == nil || table.Constraints[childName] != nil {
			continue
		}
		switch source.Type {
		case ir.ConstraintTypePrimaryKey, ir.ConstraintTypeUnique, ir.ConstraintTypeForeignKey:
		default:
			continue
		}
		retained := *source
		retained.Schema = oldTable.Schema
		retained.Table = oldTable.Name
		retained.Name = childName
		retained.Comment = oldTable.InheritedConstraintComments[childName]
		table.Constraints[childName] = &retained
	}
	return &table
}

// keepConstraintsAdoptedByAttach drops from DroppedConstraints the primary
// key, unique and foreign key constraints that ATTACH PARTITION will adopt
// from the table being attached.
//
// A detached partition keeps the copies of its parent's constraints as local
// constraints, which the desired-state partition does not list (the inspector
// skips inherited copies). Dropping them only to have ATTACH rebuild the same
// index and re-validate the same foreign key would be wasted work on a large
// table, and ATTACH reuses an existing constraint that matches the parent's.
//
// tables keys every table of the desired state by schema.name; the parent's
// constraints are resolved through it when the parent is itself a partition.
func (td *tableDiff) keepConstraintsAdoptedByAttach(tables map[string]*ir.Table) {
	parent := tables[partitionParentKey(td.Table)]
	if parent == nil || len(td.DroppedConstraints) == 0 {
		return
	}
	supplied := effectiveConstraints(tables, parent)
	kept := td.DroppedConstraints[:0]
	for _, constraint := range td.DroppedConstraints {
		if !parentSuppliesConstraint(supplied, constraint) {
			kept = append(kept, constraint)
		}
	}
	td.DroppedConstraints = kept
}

// parentSuppliesConstraint reports whether attaching to a parent with the
// given constraints recreates an equivalent of constraint, so an existing copy
// on the child is reused.
func parentSuppliesConstraint(supplied []*ir.Constraint, constraint *ir.Constraint) bool {
	switch constraint.Type {
	case ir.ConstraintTypePrimaryKey, ir.ConstraintTypeUnique, ir.ConstraintTypeForeignKey:
	default:
		return false
	}
	for _, candidate := range supplied {
		if candidate.Type != constraint.Type || !sameConstraintColumns(candidate.Columns, constraint.Columns) {
			continue
		}
		// ATTACH adopts a copy by its columns and index shape alone and keeps
		// the copy's own deferrability and referential actions, so anything
		// that would leave the child differing from the parent must instead
		// be dropped and rebuilt by the attach.
		if candidate.Deferrable != constraint.Deferrable ||
			candidate.InitiallyDeferred != constraint.InitiallyDeferred ||
			candidate.IsTemporal != constraint.IsTemporal {
			continue
		}
		if constraint.Type == ir.ConstraintTypeForeignKey {
			if candidate.ReferencedSchema != constraint.ReferencedSchema ||
				candidate.ReferencedTable != constraint.ReferencedTable ||
				!sameConstraintColumns(candidate.ReferencedColumns, constraint.ReferencedColumns) ||
				candidate.DeleteRule != constraint.DeleteRule ||
				!slices.Equal(slices.Sorted(slices.Values(candidate.DeleteSetColumns)), slices.Sorted(slices.Values(constraint.DeleteSetColumns))) ||
				candidate.UpdateRule != constraint.UpdateRule ||
				candidate.MatchFull != constraint.MatchFull {
				continue
			}
		} else if candidate.NullsNotDistinct != constraint.NullsNotDistinct ||
			!slices.Equal(candidate.IncludeColumns, constraint.IncludeColumns) {
			continue
		}
		return true
	}
	return false
}

func sameConstraintColumns(a, b []*ir.ConstraintColumn) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return false
		}
	}
	return true
}

// generateDetachPartitionsSQL emits DETACH PARTITION for every modified table
// that leaves its old parent (for a new parent, a new bound, or to stand
// alone). It belongs in the drop phase; see the note at the top of this file.
func generateDetachPartitionsSQL(diffs []*tableDiff, targetSchema string, collector *diffCollector) {
	for _, td := range diffs {
		if !td.PartitionChanged || td.OldPartitionOf == "" {
			continue
		}
		parentName := getTableNameWithSchema(td.OldPartitionOfSchema, td.OldPartitionOf, targetSchema)
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		sql := fmt.Sprintf("ALTER TABLE %s DETACH PARTITION %s;", parentName, tableName)
		collector.collect(td.partitionContext(DiffOperationDetach), sql)
	}
}

// generateAttachPartitionsSQL emits ATTACH PARTITION for every modified table
// that joins a parent (new or with a new bound). It belongs at the end of the
// table modifications; see the note at the top of this file.
func generateAttachPartitionsSQL(diffs []*tableDiff, targetSchema string, collector *diffCollector) {
	for _, td := range diffs {
		if !td.PartitionChanged || td.Table.PartitionOf == "" || td.Table.PartitionBound == "" {
			continue
		}
		parentName := getTableNameWithSchema(partitionParentSchema(td.Table), td.Table.PartitionOf, targetSchema)
		tableName := getTableNameWithSchema(td.Table.Schema, td.Table.Name, targetSchema)
		sql := fmt.Sprintf("ALTER TABLE %s ATTACH PARTITION %s %s;", parentName, tableName, td.Table.PartitionBound)
		collector.collect(td.partitionContext(DiffOperationAttach), sql)
	}
}

func (td *tableDiff) partitionContext(operation DiffOperation) *diffContext {
	return &diffContext{
		Type:                DiffTypeTablePartition,
		Operation:           operation,
		Path:                fmt.Sprintf("%s.%s", td.Table.Schema, td.Table.Name),
		Source:              td.Table,
		CanRunInTransaction: true,
	}
}

// generatePartitionConstraintCommentsSQL emits the comments on partitions'
// copies of inherited PRIMARY KEY, UNIQUE and FOREIGN KEY constraints. The
// copies are not managed constraints, so their comments are reconciled here,
// once every copy exists: after the tables, the attachments and the deferred
// foreign keys. A copy whose family statements already carried its comment
// (see partitionIndexCreationPlan) is skipped. A copy recreated with its
// parent's constraint, including a foreign key dropped and re-added around a
// replaced key (fkPreDrops, issue #439), lost its comment, so its old comment
// counts as empty. tables keys every table of each state by schema.name
// (issue #674).
func generatePartitionConstraintCommentsSQL(oldTables, newTables map[string]*ir.Table, modifiedTables []*tableDiff, fkPreDrops []*ir.Constraint, plan *partitionIndexCreationPlan, targetSchema string, collector *diffCollector) {
	recreated := make(map[string]bool)
	for _, constraint := range fkPreDrops {
		recreated[constraintPathKey(constraint)] = true
	}
	for _, td := range modifiedTables {
		for _, constraint := range td.DroppedConstraints {
			recreated[constraintPathKey(constraint)] = true
		}
		for _, change := range td.ModifiedConstraints {
			recreated[constraintPathKey(change.Old)] = true
		}
	}
	for _, key := range sortedKeys(newTables) {
		table := newTables[key]
		if table.PartitionOf == "" || len(table.InheritedConstraints) == 0 {
			continue
		}
		oldTable := oldTables[key]
		parent := newTables[partitionParentKey(table)]
		for _, parentName := range sortedKeys(table.InheritedConstraints) {
			childName := table.InheritedConstraints[parentName]
			if plan.commentEmitted(table, childName) {
				continue
			}
			// A copy of an unmanaged (for example ignored) parent constraint
			// is not created by the migration, so its comment is not managed.
			// A parent outside the managed scope is not inspected at all; its
			// copies exist on the child, so their comments are.
			if parent != nil && resolveInheritedConstraint(newTables, parent, parentName) == nil {
				continue
			}
			newComment := table.InheritedConstraintComments[childName]
			oldComment := ""
			// The copy is recreated when the constraint above it in either
			// state's hierarchy is: a parent key replaced under a new name
			// recreates the copy under its unchanged generated name.
			if oldTable != nil && !inheritedConstraintRecreated(newTables, table, parentName, recreated) &&
				!oldCopyRecreated(oldTables, oldTable, childName, recreated) {
				if hadInheritedConstraint(oldTable, childName) {
					// The copy existed under the same name, whatever its parent
					// constraint was called: a partition moved to a parent with
					// compatible keys keeps it through DETACH and ATTACH
					oldComment = oldTable.InheritedConstraintComments[childName]
				} else if local := oldTable.Constraints[childName]; local != nil {
					// A local constraint ATTACH PARTITION adopted as the copy
					oldComment = local.Comment
				}
			}
			if newComment == oldComment {
				continue
			}
			operation := DiffOperationAlter
			if oldTable == nil {
				operation = DiffOperationCreate
			}
			generateConstraintComment(&ir.Constraint{
				Schema:  table.Schema,
				Table:   table.Name,
				Name:    childName,
				Comment: newComment,
			}, targetSchema, operation, collector)
		}
	}
}

// hadInheritedConstraint reports whether name is one of the partition's
// inherited constraint copies.
func hadInheritedConstraint(table *ir.Table, name string) bool {
	for _, copyName := range table.InheritedConstraints {
		if copyName == name {
			return true
		}
	}
	return false
}

// oldCopyRecreated reports whether the constraint the old partition's copy
// named name descended from is dropped or recreated by this migration.
func oldCopyRecreated(oldTables map[string]*ir.Table, oldTable *ir.Table, name string, recreated map[string]bool) bool {
	for parentName, copyName := range oldTable.InheritedConstraints {
		if copyName == name {
			return inheritedConstraintRecreated(oldTables, oldTable, parentName, recreated)
		}
	}
	return false
}

// inheritedConstraintRecreated reports whether the constraint a partition's
// copy descends from, at any level up the hierarchy, is dropped or recreated
// by this migration, which recreates the copies below it. parentName is the
// name of the constraint one level above table.
func inheritedConstraintRecreated(tables map[string]*ir.Table, table *ir.Table, parentName string, recreated map[string]bool) bool {
	for parent := tables[partitionParentKey(table)]; parent != nil; parent = tables[partitionParentKey(table)] {
		if recreated[parent.Schema+"."+parent.Name+"."+parentName] {
			return true
		}
		if parent.PartitionOf == "" {
			return false
		}
		next := ""
		for candidate, copyName := range parent.InheritedConstraints {
			if copyName == parentName {
				next = candidate
				break
			}
		}
		if next == "" {
			return false
		}
		table, parentName = parent, next
	}
	return false
}
