package diff

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// DiffType represents the type of database object being changed
type DiffType int

const (
	DiffTypeTable DiffType = iota
	DiffTypeTableColumn
	DiffTypeTableIndex
	DiffTypeTableTrigger
	DiffTypeTablePolicy
	DiffTypeTableRLS
	DiffTypeTableConstraint
	DiffTypeTableComment
	DiffTypeTableColumnComment
	DiffTypeTableIndexComment
	DiffTypeTableConstraintComment
	DiffTypeTablePersistence
	DiffTypeTablePartition
	DiffTypeTableInherit
	DiffTypeTableData
	DiffTypeView
	DiffTypeViewTrigger
	DiffTypeViewComment
	DiffTypeMaterializedView
	DiffTypeMaterializedViewComment
	DiffTypeMaterializedViewIndex
	DiffTypeMaterializedViewIndexComment
	DiffTypeFunction
	DiffTypeProcedure
	DiffTypeAggregate
	DiffTypeSequence
	DiffTypeType
	DiffTypeDomain
	DiffTypeComment
	DiffTypeDefaultPrivilege
	DiffTypePrivilege
	DiffTypeRevokedDefaultPrivilege
	DiffTypeColumnPrivilege
	DiffTypeViewColumnComment
	DiffTypeMaterializedViewColumnComment
	// Ownership changes, planned only when [schema] owner is set (see owner.go).
	DiffTypeSchemaOwner
	DiffTypeTableOwner
	DiffTypeViewOwner
	DiffTypeMaterializedViewOwner
	DiffTypeFunctionOwner
	DiffTypeProcedureOwner
	DiffTypeAggregateOwner
	DiffTypeSequenceOwner
	DiffTypeTypeOwner
	DiffTypeDomainOwner
	// Cluster-level state, from the [cluster] table (see role.go)
	DiffTypeRole
	DiffTypeRoleMembership
	// Database-level state, from the [database] table (see database.go)
	DiffTypeDatabaseOwner
)

// String returns the string representation of DiffType
func (d DiffType) String() string {
	switch d {
	case DiffTypeTable:
		return "table"
	case DiffTypeTableColumn:
		return "table.column"
	case DiffTypeTableIndex:
		return "table.index"
	case DiffTypeTableTrigger:
		return "table.trigger"
	case DiffTypeTablePolicy:
		return "table.policy"
	case DiffTypeTableRLS:
		return "table.rls"
	case DiffTypeTableConstraint:
		return "table.constraint"
	case DiffTypeTableComment:
		return "table.comment"
	case DiffTypeTableColumnComment:
		return "table.column.comment"
	case DiffTypeTableIndexComment:
		return "table.index.comment"
	case DiffTypeTableConstraintComment:
		return "table.constraint.comment"
	case DiffTypeTablePersistence:
		return "table.persistence"
	case DiffTypeTablePartition:
		return "table.partition"
	case DiffTypeTableInherit:
		return "table.inherit"
	case DiffTypeTableData:
		return "table.data"
	case DiffTypeView:
		return "view"
	case DiffTypeViewTrigger:
		return "view.trigger"
	case DiffTypeViewComment:
		return "view.comment"
	case DiffTypeMaterializedView:
		return "materialized_view"
	case DiffTypeMaterializedViewComment:
		return "materialized_view.comment"
	case DiffTypeViewColumnComment:
		return "view.column.comment"
	case DiffTypeMaterializedViewColumnComment:
		return "materialized_view.column.comment"
	case DiffTypeMaterializedViewIndex:
		return "materialized_view.index"
	case DiffTypeMaterializedViewIndexComment:
		return "materialized_view.index.comment"
	case DiffTypeFunction:
		return "function"
	case DiffTypeProcedure:
		return "procedure"
	case DiffTypeAggregate:
		return "aggregate"
	case DiffTypeSequence:
		return "sequence"
	case DiffTypeType:
		return "type"
	case DiffTypeDomain:
		return "domain"
	case DiffTypeComment:
		return "comment"
	case DiffTypeDefaultPrivilege:
		return "default_privilege"
	case DiffTypePrivilege:
		return "privilege"
	case DiffTypeRevokedDefaultPrivilege:
		return "revoked_default_privilege"
	case DiffTypeColumnPrivilege:
		return "column_privilege"
	case DiffTypeSchemaOwner:
		return "schema.owner"
	case DiffTypeTableOwner:
		return "table.owner"
	case DiffTypeViewOwner:
		return "view.owner"
	case DiffTypeMaterializedViewOwner:
		return "materialized_view.owner"
	case DiffTypeFunctionOwner:
		return "function.owner"
	case DiffTypeProcedureOwner:
		return "procedure.owner"
	case DiffTypeAggregateOwner:
		return "aggregate.owner"
	case DiffTypeSequenceOwner:
		return "sequence.owner"
	case DiffTypeTypeOwner:
		return "type.owner"
	case DiffTypeDomainOwner:
		return "domain.owner"
	case DiffTypeRole:
		return "role"
	case DiffTypeRoleMembership:
		return "role.membership"
	case DiffTypeDatabaseOwner:
		return "database.owner"
	default:
		return "unknown"
	}
}

// MarshalJSON marshals DiffType to JSON as a string
func (d DiffType) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

// UnmarshalJSON unmarshals DiffType from JSON string
func (d *DiffType) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}

	switch s {
	case "table":
		*d = DiffTypeTable
	case "table.column":
		*d = DiffTypeTableColumn
	case "table.index":
		*d = DiffTypeTableIndex
	case "table.trigger":
		*d = DiffTypeTableTrigger
	case "table.policy":
		*d = DiffTypeTablePolicy
	case "table.rls":
		*d = DiffTypeTableRLS
	case "table.constraint":
		*d = DiffTypeTableConstraint
	case "table.comment":
		*d = DiffTypeTableComment
	case "table.column.comment":
		*d = DiffTypeTableColumnComment
	case "table.index.comment":
		*d = DiffTypeTableIndexComment
	case "table.constraint.comment":
		*d = DiffTypeTableConstraintComment
	case "table.persistence":
		*d = DiffTypeTablePersistence
	case "table.partition":
		*d = DiffTypeTablePartition
	case "table.inherit":
		*d = DiffTypeTableInherit
	case "table.data":
		*d = DiffTypeTableData
	case "view":
		*d = DiffTypeView
	case "view.trigger":
		*d = DiffTypeViewTrigger
	case "view.comment":
		*d = DiffTypeViewComment
	case "materialized_view":
		*d = DiffTypeMaterializedView
	case "materialized_view.comment":
		*d = DiffTypeMaterializedViewComment
	case "view.column.comment":
		*d = DiffTypeViewColumnComment
	case "materialized_view.column.comment":
		*d = DiffTypeMaterializedViewColumnComment
	case "materialized_view.index":
		*d = DiffTypeMaterializedViewIndex
	case "materialized_view.index.comment":
		*d = DiffTypeMaterializedViewIndexComment
	case "function":
		*d = DiffTypeFunction
	case "procedure":
		*d = DiffTypeProcedure
	case "aggregate":
		*d = DiffTypeAggregate
	case "sequence":
		*d = DiffTypeSequence
	case "type":
		*d = DiffTypeType
	case "domain":
		*d = DiffTypeDomain
	case "comment":
		*d = DiffTypeComment
	case "default_privilege":
		*d = DiffTypeDefaultPrivilege
	case "privilege":
		*d = DiffTypePrivilege
	case "revoked_default_privilege":
		*d = DiffTypeRevokedDefaultPrivilege
	case "column_privilege":
		*d = DiffTypeColumnPrivilege
	case "schema.owner":
		*d = DiffTypeSchemaOwner
	case "table.owner":
		*d = DiffTypeTableOwner
	case "view.owner":
		*d = DiffTypeViewOwner
	case "materialized_view.owner":
		*d = DiffTypeMaterializedViewOwner
	case "function.owner":
		*d = DiffTypeFunctionOwner
	case "procedure.owner":
		*d = DiffTypeProcedureOwner
	case "aggregate.owner":
		*d = DiffTypeAggregateOwner
	case "sequence.owner":
		*d = DiffTypeSequenceOwner
	case "type.owner":
		*d = DiffTypeTypeOwner
	case "domain.owner":
		*d = DiffTypeDomainOwner
	case "role":
		*d = DiffTypeRole
	case "role.membership":
		*d = DiffTypeRoleMembership
	case "database.owner":
		*d = DiffTypeDatabaseOwner
	default:
		return fmt.Errorf("unknown diff type: %s", s)
	}
	return nil
}

// DiffOperation represents the operation being performed
type DiffOperation int

const (
	DiffOperationCreate DiffOperation = iota
	DiffOperationAlter
	DiffOperationDrop
	// DiffOperationRecreate indicates a DROP that is part of a DROP+CREATE cycle
	// for dependency handling. The object will be recreated, so this should be
	// counted as a modification in summaries, not a destruction.
	DiffOperationRecreate
	// DiffOperationAttach indicates an explicit partition index attachment, or
	// a table attached as a partition (DiffTypeTablePartition).
	DiffOperationAttach
	// DiffOperationDetach indicates a table detached from its partition parent.
	DiffOperationDetach
	// DiffOperationInherit indicates a table added to an inheritance parent
	// (DiffTypeTableInherit).
	DiffOperationInherit
	// DiffOperationNoInherit indicates a table removed from an inheritance
	// parent.
	DiffOperationNoInherit
)

// String returns the string representation of DiffOperation
func (d DiffOperation) String() string {
	switch d {
	case DiffOperationCreate:
		return "create"
	case DiffOperationAlter:
		return "alter"
	case DiffOperationDrop:
		return "drop"
	case DiffOperationRecreate:
		return "recreate"
	case DiffOperationAttach:
		return "attach"
	case DiffOperationDetach:
		return "detach"
	case DiffOperationInherit:
		return "inherit"
	case DiffOperationNoInherit:
		return "no_inherit"
	default:
		return "unknown"
	}
}

// MarshalJSON marshals DiffOperation to JSON as a string
func (d DiffOperation) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

// UnmarshalJSON unmarshals DiffOperation from JSON string
func (d *DiffOperation) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}

	switch s {
	case "create":
		*d = DiffOperationCreate
	case "alter":
		*d = DiffOperationAlter
	case "drop":
		*d = DiffOperationDrop
	case "recreate":
		*d = DiffOperationRecreate
	case "attach":
		*d = DiffOperationAttach
	case "detach":
		*d = DiffOperationDetach
	case "inherit":
		*d = DiffOperationInherit
	case "no_inherit":
		*d = DiffOperationNoInherit
	default:
		return fmt.Errorf("unknown diff operation: %s", s)
	}
	return nil
}

// DiffSource represents all possible source types for a diff
type DiffSource interface {
	GetObjectName() string // Returns the object name (preserves names with dots like "public.idx_users")
}

// SQLStatement represents a single SQL statement with its transaction capability
type SQLStatement struct {
	SQL                 string `json:"sql,omitempty"`
	CanRunInTransaction bool   `json:"can_run_in_transaction"`
	// RequiresCommitAfter forces a transaction boundary right after this
	// statement: later statements must not share its transaction. Used for
	// ALTER TYPE ... ADD VALUE, whose new label is unusable until committed
	// (SQLSTATE 55P04, issue #600).
	RequiresCommitAfter bool `json:"-"`
}

// Diff represents one or more related SQL statements with their source change
type Diff struct {
	Statements []SQLStatement `json:"statements"`
	Type       DiffType       `json:"type"`
	Operation  DiffOperation  `json:"operation"` // create, alter, drop, replace
	Path       string         `json:"path"`
	Source     DiffSource     `json:"-"` // interface; not JSON-serializable (see #305)
	// Continuation marks a step that carries on a change another step of
	// the plan lists, so the summary does not list it again: the owner of
	// an object the plan creates or alters.
	Continuation bool `json:"continuation,omitempty"`
}

type ddlDiff struct {
	targetMajorVersion int // target PostgreSQL major version, 0 if unknown (gates version-specific DDL)
	addedSchemas       []*ir.Schema
	droppedSchemas     []*ir.Schema
	modifiedSchemas    []*schemaDiff
	addedTables        []*ir.Table
	droppedTables      []*ir.Table
	modifiedTables     []*tableDiff
	allNewTables       map[string]*ir.Table
	oldTables          map[string]*ir.Table
	dataDiffs          []Diff // row changes of the tables listed under [data]
	partitionIndexes   *partitionIndexCreationPlan
	// inheritanceChildEffects are the DROP COLUMN and DROP CONSTRAINT
	// statements inheritance descendants need after their parents' drops
	// (see inherit.go).
	inheritanceChildEffects   inheritanceChildEffects
	addedViews                []*ir.View
	droppedViews              []*ir.View
	modifiedViews             []*viewDiff
	allNewViews               map[string]*ir.View // All views from new state (for dependent view handling)
	allOldViews               map[string]*ir.View // All views as they are in the database (for dependent view handling)
	addedFunctions            []*ir.Function
	droppedFunctions          []*ir.Function
	modifiedFunctions         []*functionDiff
	addedProcedures           []*ir.Procedure
	droppedProcedures         []*ir.Procedure
	modifiedProcedures        []*procedureDiff
	addedAggregates           []*ir.Aggregate
	droppedAggregates         []*ir.Aggregate
	modifiedAggregates        []*aggregateDiff
	addedTypes                []*ir.Type
	droppedTypes              []*ir.Type
	modifiedTypes             []*typeDiff
	addedSequences            []*ir.Sequence
	addedSerialSeqComments    []*ir.Sequence // SERIAL-owned sequences skipped from addedSequences but with comments to emit
	deferredSequenceOwners    []*ir.Sequence // added sequences whose OWNED BY column is created in this migration; ownership is set after tables
	changedSequenceOwners     []*ir.Sequence // existing sequences whose OWNED BY differs; re-pointed (or released) after tables
	releasedSequenceOwners    []*ir.Sequence // existing sequences released (OWNED BY NONE) before drops, because their old owner column is dropped
	droppedSequences          []*ir.Sequence
	modifiedSequences         []*sequenceDiff
	addedDefaultPrivileges    []*ir.DefaultPrivilege
	droppedDefaultPrivileges  []*ir.DefaultPrivilege
	modifiedDefaultPrivileges []*defaultPrivilegeDiff
	// Explicit object privileges
	addedPrivileges                 []*ir.Privilege
	droppedPrivileges               []*ir.Privilege
	modifiedPrivileges              []*privilegeDiff
	revokedDefaultGrantsOnNewTables []*ir.Privilege // Privileges to revoke on newly created tables (issue #253)
	addedRevokedDefaultPrivs        []*ir.RevokedDefaultPrivilege
	droppedRevokedDefaultPrivs      []*ir.RevokedDefaultPrivilege
	// Column-level privileges
	addedColumnPrivileges    []*ir.ColumnPrivilege
	droppedColumnPrivileges  []*ir.ColumnPrivilege
	modifiedColumnPrivileges []*columnPrivilegeDiff
	// New views that need added columns or must wait for managed rows.
	// Created in the modify phase, AFTER generateModifyTablesSQL, so the columns
	// exist when the view body is parsed (issue #414). New functions whose view
	// dependency is on those views, or whose SQL-language body reads such a
	// column itself (issue #624), wait there with them, with the aggregates
	// built on those functions and the SQL functions calling them.
	deferredAddedViews              []*ir.View
	functionsAwaitingDeferredViews  []*ir.Function
	aggregatesAwaitingDeferredViews []*ir.Aggregate
	// Added functions whose return/parameter type references a view being recreated
	// (DROP + CREATE) by this migration. For a function whose signature changed, its
	// old definition is dropped in the drop phase; creating the new one in the create
	// phase (before the view's DROP) would re-pin the old view and block its RESTRICT
	// drop. They are created in the modify phase, AFTER generateModifyViewsSQL
	// recreates the view (issue #480).
	functionsAwaitingRecreatedViews  []*ir.Function
	aggregatesAwaitingRecreatedViews []*ir.Aggregate
	viewsAwaitingRecreatedViews      []*ir.View
	// Live functions whose return/parameter type is a view being recreated. They
	// pin the view's row type and would block its RESTRICT drop (SQLSTATE 2BP01),
	// so they are dropped before any view drop; their desired-state definitions
	// are created again through functionsAwaitingRecreatedViews (issue #687).
	functionsPinningRecreatedViews []*ir.Function
	// Live aggregates built on one of those functions, or whose argument, state
	// or return type is a view being recreated. They block the function's or
	// the view's drop the same way, so they are dropped just before those
	// functions, whether the migration keeps or drops them; kept ones are
	// created again through aggregatesAwaitingRecreatedViews (issue #687).
	aggregatesPinningRecreatedViews []*ir.Aggregate
	// Live views that call one of those functions or aggregates, with the views
	// built on them, in the old state. They bind to the routine and would block
	// its drop, so they are dropped first of all, whether the migration keeps
	// or drops them; kept ones are created again from the desired state through
	// viewsAwaitingRecreatedViews, after the routines (issue #687).
	viewsCallingPinnedRoutines []*ir.View
	// schema.name keys of the kept views among viewsCallingPinnedRoutines. The
	// modify-views phase must leave them to the awaiting batch, even when they
	// also read a view being recreated.
	viewsAwaitingPinnedRoutines map[string]bool
	// The three lists above in drop order: every object before the objects it
	// depends on (a calling view before its function, a function typed on a
	// calling view before that view). See orderPinnedDrops.
	pinnedDrops []pinnedDrop
	// New REVOKE ... FROM PUBLIC on functions that are only created in the
	// modify phase; they follow that creation. The rest are emitted in the
	// create phase, right after the routines and types they cover.
	revokedDefaultPrivsAwaitingRoutines []*ir.RevokedDefaultPrivilege
	// Case-insensitive lookup (see buildSchemaNameLookup) of every view this
	// migration drops and creates again: those marked RequiresRecreate, the
	// unchanged views rebuilt as their dependents, and the kept callers of a
	// pinned routine.
	recreatedViewLookup map[string]struct{}
	// Foreign keys that depend on a unique/PK constraint being dropped or
	// recreated by this migration: existing ones are dropped before the table
	// modifications (fkPreDrops) and desired-state ones are (re)created
	// afterwards (fkPostAdds). FKs on newly added tables that would bind to the
	// old constraint are kept out of CREATE TABLE (suppressedInlineFKs) and
	// created via fkPostAdds instead (issue #439).
	fkPreDrops          []*ir.Constraint
	fkPostAdds          []*deferredConstraint
	suppressedInlineFKs map[string]bool
}

// schemaDiff represents changes to a schema
type schemaDiff struct {
	Old *ir.Schema
	New *ir.Schema
}

// functionDiff represents changes to a function
type functionDiff struct {
	Old *ir.Function
	New *ir.Function
}

// procedureDiff represents changes to a procedure
type procedureDiff struct {
	Old *ir.Procedure
	New *ir.Procedure
}

// aggregateDiff represents changes to an aggregate
type aggregateDiff struct {
	Old *ir.Aggregate
	New *ir.Aggregate
}

// typeDiff represents changes to a type
type typeDiff struct {
	Old *ir.Type
	New *ir.Type
}

// sequenceDiff represents changes to a sequence
type sequenceDiff struct {
	Old *ir.Sequence
	New *ir.Sequence
}

// defaultPrivilegeDiff represents changes to default privileges
type defaultPrivilegeDiff struct {
	Old *ir.DefaultPrivilege
	New *ir.DefaultPrivilege
}

// privilegeDiff represents changes to explicit object privileges
type privilegeDiff struct {
	Old *ir.Privilege
	New *ir.Privilege
}

// columnPrivilegeDiff represents changes to a column-level privilege
type columnPrivilegeDiff struct {
	Old *ir.ColumnPrivilege
	New *ir.ColumnPrivilege
}

// triggerDiff represents changes to a trigger
type triggerDiff struct {
	Old *ir.Trigger
	New *ir.Trigger
}

// viewDiff represents changes to a view
type viewDiff struct {
	Old              *ir.View
	New              *ir.View
	CommentChanged   bool
	OldComment       string
	NewComment       string
	OptionsChanged   bool           // View options (reloptions) changed
	AddedIndexes     []*ir.Index    // For materialized views
	DroppedIndexes   []*ir.Index    // For materialized views
	ModifiedIndexes  []*IndexDiff   // For materialized views
	AddedTriggers    []*ir.Trigger  // For INSTEAD OF triggers on views
	DroppedTriggers  []*ir.Trigger  // For INSTEAD OF triggers on views
	ModifiedTriggers []*triggerDiff // For INSTEAD OF triggers on views
	RequiresRecreate bool           // For materialized views with structural changes that require DROP + CREATE
}

// tableDiff represents changes to a table
type tableDiff struct {
	Table               *ir.Table
	AddedColumns        []*ir.Column
	DroppedColumns      []*ir.Column
	ModifiedColumns     []*ColumnDiff
	AddedConstraints    []*ir.Constraint
	DroppedConstraints  []*ir.Constraint
	ModifiedConstraints []*ConstraintDiff
	// PartitionAddedColumns identifies additions propagated from a parent.
	// Keep them in AddedColumns so dependent objects wait for them to exist.
	PartitionAddedColumns map[string]bool
	// PartitionDroppedColumns identifies drops propagated from a parent. They
	// stay in DroppedColumns because dependent objects go away with them too.
	PartitionDroppedColumns map[string]bool
	// AfterPartitionParent is set when the parent's changes reach this
	// partition, so what it sets itself has to come after them.
	AfterPartitionParent bool
	// ConstraintCommentChanges lists constraints whose only change is their
	// comment; they keep their definition and get COMMENT ON CONSTRAINT (#674).
	ConstraintCommentChanges []*ConstraintDiff
	AddedIndexes             []*ir.Index
	DroppedIndexes           []*ir.Index
	ModifiedIndexes          []*IndexDiff
	AddedTriggers            []*ir.Trigger
	DroppedTriggers          []*ir.Trigger
	ModifiedTriggers         []*triggerDiff
	// RecreatedColumns names columns applied as DROP COLUMN + ADD COLUMN
	// because their generation clause cannot be altered in place (issue #591).
	// They appear in both DroppedColumns and AddedColumns; dependent objects
	// outside the table (views, column grants, FKs bound to a unique index)
	// are re-created from this set.
	RecreatedColumns map[string]bool
	// TypeChangedColumns names columns altered with ALTER COLUMN ... TYPE.
	// PostgreSQL refuses that while a view reads the column (SQLSTATE 0A000),
	// so those views are dropped first and created again (issue #707).
	TypeChangedColumns map[string]bool
	AddedPolicies      []*ir.RLSPolicy
	DroppedPolicies    []*ir.RLSPolicy
	ModifiedPolicies   []*policyDiff
	RLSChanges         []*rlsChange
	CommentChanged     bool
	OldComment         string
	NewComment         string
	PersistenceChanged bool
	StorageChanges     []string
	// PartitionChanged is set when the partition parent or bound differs. The
	// old parent (empty when the table stood alone) names the DETACH; the new
	// parent and bound come from Table. See partition.go. (#639)
	PartitionChanged     bool
	OldPartitionOf       string
	OldPartitionOfSchema string
	// InheritsChanged is set when the inheritance parent list differs. The
	// old parents name the NO INHERIT statements, the new ones (from Table)
	// the INHERIT statements. See inherit.go.
	InheritsChanged bool
	OldInherits     []ir.TableRef
	// MissingParentChecks are the CHECK constraints a new inheritance parent
	// requires of the child and the child lacks; they are added right before
	// the INHERIT. See inherit.go.
	MissingParentChecks []*ir.Constraint
	// DropColumnOnly names the dropped columns an inheritance descendant
	// keeps, dropped with ALTER TABLE ONLY; ChildConstraintDrops are the
	// CHECK copies children drop right after this table's DROP CONSTRAINT;
	// ChildOverrides re-apply what descendants set on columns this table
	// adds or changes. See planInheritanceEffects.
	DropColumnOnly       map[string]bool
	ChildConstraintDrops []childConstraintDrop
	ChildOverrides       []childOverride
}

// ColumnDiff represents changes to a column
type ColumnDiff struct {
	Old *ir.Column
	New *ir.Column
	// Inherited marks columns supplied by a retained ancestor. The child can
	// change the DEFAULT, NOT NULL, or generation expression.
	Inherited bool
	// AddedByPartitionParent marks overrides on a column added by a partition's
	// ancestor during the same migration.
	AddedByPartitionParent bool
}

// ConstraintDiff represents changes to a constraint
type ConstraintDiff struct {
	Old *ir.Constraint
	New *ir.Constraint
}

// IndexDiff represents changes to an index
type IndexDiff struct {
	Old *ir.Index
	New *ir.Index
	// ReusedCandidate names a valid index left behind by an earlier online
	// rewrite of New that already matches the desired definition. The diff
	// renames it into place instead of rebuilding it, and the plan keeps those
	// statements as they are rather than rewriting them into a fresh
	// CREATE INDEX CONCURRENTLY. (#672)
	ReusedCandidate string
}

// policyDiff represents changes to a policy
type policyDiff struct {
	Old *ir.RLSPolicy
	New *ir.RLSPolicy
}

// rlsChange represents enabling/disabling Row Level Security on a table
type rlsChange struct {
	Table   *ir.Table
	Enabled *bool // nil = no change, true = enable, false = disable
	Forced  *bool // nil = no change, true = force, false = no force
}

// GenerateMigration generates the migration diff using standard "smart qualification"
// (the target-schema prefix is omitted on entity names).
//
// It panics if managed rows cannot be compared or ordered. Callers that
// plan rows use GenerateMigrationForTarget to handle these errors.
func GenerateMigration(oldIR, newIR *ir.IR, targetSchema string) []Diff {
	return mustGenerate(generateMigration(oldIR, newIR, targetSchema, false, 0, false))
}

// mustGenerate is for the entry points that have no error result.
func mustGenerate(diffs []Diff, err error) []Diff {
	if err != nil {
		panic(err)
	}
	return diffs
}

// GenerateMigrationForTarget is GenerateMigration for a target database whose
// PostgreSQL major version is known (0 if unknown, treated as a current
// server). It uses portable DDL when available and reports unsupported
// changes such as partition generation-expression overrides before PG17.
func GenerateMigrationForTarget(oldIR, newIR *ir.IR, targetSchema string, targetMajorVersion int) ([]Diff, error) {
	diffs, err := generateMigration(oldIR, newIR, targetSchema, false, targetMajorVersion, false)
	if err != nil {
		return nil, err
	}
	if targetMajorVersion > 0 && targetMajorVersion < 17 {
		for _, d := range diffs {
			column, ok := d.Source.(*ColumnDiff)
			if ok && column.AddedByPartitionParent && generatedExpr(column.Old) != generatedExpr(column.New) {
				return nil, fmt.Errorf("cannot set the generation expression of newly added partition column %s on PostgreSQL %d: SET EXPRESSION AS requires PostgreSQL 17 or later", d.Path, targetMajorVersion)
			}
		}
	}
	return diffs, nil
}

// GenerateMigrationWithOptions is like GenerateMigration, but when qualifySchema is
// true the empty-to-target create DDL used by `dump --qualify-schema` forces schema
// qualification for structural object identifiers where the IR carries schema
// identity (table/view/index/sequence/type/function/procedure/policy names and
// ON/REFERENCES/OWNED BY/COMMENT targets). This option is intended for dump's
// empty-to-target CREATE/ADD output; other diff paths are not part of the contract
// and may still use standard smart qualification. Same-schema type references
// stay bare because the IR stores them without schema identity (#493). Default
// behavior (false) is unchanged for plan/apply. As with GenerateMigration,
// invalid managed rows cause a panic. Use GenerateMigrationForTarget for errors.
func GenerateMigrationWithOptions(oldIR, newIR *ir.IR, targetSchema string, qualifySchema bool) []Diff {
	return mustGenerate(generateMigration(oldIR, newIR, targetSchema, qualifySchema, 0, false))
}

// GenerateDump creates an empty-to-target export while preserving partitioned
// index identities and applying default privileges after all existing objects.
func GenerateDump(schema *ir.IR, targetSchema string, qualifySchema bool) ([]Diff, error) {
	if err := validatePartitionIndexDependencies(schema, targetSchema); err != nil {
		return nil, err
	}
	diffs, err := generateMigration(ir.NewIR(), schema, targetSchema, qualifySchema, 0, true)
	if err != nil {
		return nil, err
	}
	var defaults []Diff
	objects := make([]Diff, 0, len(diffs))
	for _, step := range diffs {
		if step.Type == DiffTypeDefaultPrivilege {
			defaults = append(defaults, step)
		} else {
			objects = append(objects, step)
		}
	}
	// Object grants are explicit in a dump. Restoring defaults earlier would
	// grant access that individual objects may have revoked (issue #728).
	return append(objects, defaults...), nil
}

func generateMigration(oldIR, newIR *ir.IR, targetSchema string, qualifySchema bool, targetMajorVersion int, dump bool) ([]Diff, error) {
	diff := &ddlDiff{
		targetMajorVersion:         targetMajorVersion,
		addedSchemas:               []*ir.Schema{},
		droppedSchemas:             []*ir.Schema{},
		modifiedSchemas:            []*schemaDiff{},
		addedTables:                []*ir.Table{},
		droppedTables:              []*ir.Table{},
		modifiedTables:             []*tableDiff{},
		addedViews:                 []*ir.View{},
		droppedViews:               []*ir.View{},
		modifiedViews:              []*viewDiff{},
		addedFunctions:             []*ir.Function{},
		droppedFunctions:           []*ir.Function{},
		modifiedFunctions:          []*functionDiff{},
		addedProcedures:            []*ir.Procedure{},
		droppedProcedures:          []*ir.Procedure{},
		modifiedProcedures:         []*procedureDiff{},
		addedAggregates:            []*ir.Aggregate{},
		droppedAggregates:          []*ir.Aggregate{},
		modifiedAggregates:         []*aggregateDiff{},
		addedTypes:                 []*ir.Type{},
		droppedTypes:               []*ir.Type{},
		modifiedTypes:              []*typeDiff{},
		addedSequences:             []*ir.Sequence{},
		addedSerialSeqComments:     []*ir.Sequence{},
		deferredSequenceOwners:     []*ir.Sequence{},
		changedSequenceOwners:      []*ir.Sequence{},
		releasedSequenceOwners:     []*ir.Sequence{},
		droppedSequences:           []*ir.Sequence{},
		modifiedSequences:          []*sequenceDiff{},
		addedDefaultPrivileges:     []*ir.DefaultPrivilege{},
		droppedDefaultPrivileges:   []*ir.DefaultPrivilege{},
		modifiedDefaultPrivileges:  []*defaultPrivilegeDiff{},
		addedPrivileges:            []*ir.Privilege{},
		droppedPrivileges:          []*ir.Privilege{},
		modifiedPrivileges:         []*privilegeDiff{},
		addedRevokedDefaultPrivs:   []*ir.RevokedDefaultPrivilege{},
		droppedRevokedDefaultPrivs: []*ir.RevokedDefaultPrivilege{},
		addedColumnPrivileges:      []*ir.ColumnPrivilege{},
		droppedColumnPrivileges:    []*ir.ColumnPrivilege{},
		modifiedColumnPrivileges:   []*columnPrivilegeDiff{},
	}

	// Compare schemas first in deterministic order
	schemaNames := sortedKeys(newIR.Schemas)
	for _, name := range schemaNames {
		newDBSchema := newIR.Schemas[name]
		// Skip the public schema as it exists by default
		if name == "public" {
			continue
		}

		if oldDBSchema, exists := oldIR.Schemas[name]; exists {
			// Check if schema has changed (owner)
			if oldDBSchema.Owner != newDBSchema.Owner {
				diff.modifiedSchemas = append(diff.modifiedSchemas, &schemaDiff{
					Old: oldDBSchema,
					New: newDBSchema,
				})
			}
		} else {
			// Schema was added
			diff.addedSchemas = append(diff.addedSchemas, newDBSchema)
		}
	}

	// Find dropped schemas in deterministic order
	oldSchemaNames := sortedKeys(oldIR.Schemas)
	for _, name := range oldSchemaNames {
		oldDBSchema := oldIR.Schemas[name]
		// Skip the public schema as it exists by default
		if name == "public" {
			continue
		}

		if _, exists := newIR.Schemas[name]; !exists {
			diff.droppedSchemas = append(diff.droppedSchemas, oldDBSchema)
		}
	}

	// Build maps for efficient lookup
	oldTables := make(map[string]*ir.Table)
	newTables := make(map[string]*ir.Table)

	// Extract tables from all schemas in oldIR
	for _, dbSchema := range oldIR.Schemas {
		for _, table := range dbSchema.Tables {
			key := table.Schema + "." + table.Name
			oldTables[key] = table
		}
	}

	// Extract tables from all schemas in newIR
	for _, dbSchema := range newIR.Schemas {
		for _, table := range dbSchema.Tables {
			key := table.Schema + "." + table.Name
			newTables[key] = table
		}
	}

	// Find added tables
	for key, table := range newTables {
		if _, exists := oldTables[key]; !exists {
			if table.IsExternal {
				// External table is referenced but doesn't exist in current state
				// Treat it as a "modification" to process triggers, but create an empty old table
				emptyOldTable := &ir.Table{
					Schema:      table.Schema,
					Name:        table.Name,
					IsExternal:  true,
					Triggers:    make(map[string]*ir.Trigger),
					Columns:     []*ir.Column{},
					Constraints: make(map[string]*ir.Constraint),
					Indexes:     make(map[string]*ir.Index),
					Policies:    make(map[string]*ir.RLSPolicy),
				}
				if tableDiff := diffExternalTable(emptyOldTable, table); tableDiff != nil {
					diff.modifiedTables = append(diff.modifiedTables, tableDiff)
				}
			} else {
				diff.addedTables = append(diff.addedTables, table)
			}
		}
	}

	// Find dropped tables
	for key, table := range oldTables {
		if _, exists := newTables[key]; !exists {
			// Skip external tables - they are not managed by pgschema
			if !table.IsExternal {
				diff.droppedTables = append(diff.droppedTables, table)
			}
		}
	}

	// Find modified tables
	partitionAddedColumns := make(map[string]map[string]bool)
	for key, newTable := range newTables {
		if oldTable, exists := oldTables[key]; exists {
			// Skip table structure changes for external tables, but still process triggers
			if newTable.IsExternal || oldTable.IsExternal {
				// For external tables, only diff triggers (not table structure)
				if tableDiff := diffExternalTable(oldTable, newTable); tableDiff != nil {
					diff.modifiedTables = append(diff.modifiedTables, tableDiff)
				}
			} else {
				// A partition that leaves its parent keeps the constraint copies
				// it inherited, so diff against the old state that DETACH
				// leaves behind (see partition.go)
				if oldTable.PartitionOf != "" && partitionChanged(oldTable, newTable) {
					oldTable = withConstraintsRetainedByDetach(oldTable, oldTables)
				}
				// Likewise, a child leaving an inheritance parent keeps the
				// CHECK constraints it shared with it (see inherit.go)
				if len(oldTable.Inherits) > 0 && !inheritsEqual(oldTable.Inherits, newTable.Inherits) {
					oldTable = withConstraintsRetainedByNoInherit(oldTable, newTable, oldTables)
				}
				if tableDiff := diffTablesWithTables(oldTable, newTable, targetSchema, diff.targetMajorVersion, oldTables, newTables); tableDiff != nil {
					if tableDiff.PartitionChanged && newTable.PartitionOf != "" {
						tableDiff.keepConstraintsAdoptedByAttach(newTables)
					}
					if tableDiff.InheritsChanged {
						tableDiff.reconcileConstraintsForInherit(oldTable, newTables)
					}
					if len(tableDiff.PartitionAddedColumns) > 0 {
						partitionAddedColumns[key] = tableDiff.PartitionAddedColumns
					}
					diff.modifiedTables = append(diff.modifiedTables, tableDiff)
				}
			}
		}
	}

	diff.allNewTables = newTables
	diff.oldTables = oldTables

	// What a parent's column changes do to its inheritance children (see inherit.go)
	diff.inheritanceChildEffects = planInheritanceEffects(diff.modifiedTables, oldTables, newTables, diff.droppedTables, targetSchema)

	// Columns re-created by this migration, keyed by schema.table (issue #591)
	recreatedColumnsByTable := collectRecreatedColumns(diff.modifiedTables)

	// Compare functions across all schemas
	oldFunctions := make(map[string]*ir.Function)
	newFunctions := make(map[string]*ir.Function)

	// Extract functions from all schemas in oldIR in deterministic order
	for _, dbSchema := range oldIR.Schemas {
		funcNames := sortedKeys(dbSchema.Functions)
		for _, funcName := range funcNames {
			function := dbSchema.Functions[funcName]
			// funcName already contains signature as name(arguments) from inspector
			key := function.Schema + "." + funcName
			oldFunctions[key] = function
		}
	}

	// Extract functions from all schemas in newIR in deterministic order
	for _, dbSchema := range newIR.Schemas {
		funcNames := sortedKeys(dbSchema.Functions)
		for _, funcName := range funcNames {
			function := dbSchema.Functions[funcName]
			// funcName already contains signature as name(arguments) from inspector
			key := function.Schema + "." + funcName
			newFunctions[key] = function
		}
	}

	// Find added functions in deterministic order
	functionKeys := sortedKeys(newFunctions)
	for _, key := range functionKeys {
		function := newFunctions[key]
		if _, exists := oldFunctions[key]; !exists {
			diff.addedFunctions = append(diff.addedFunctions, function)
		}
	}

	// Find dropped functions in deterministic order
	oldFunctionKeys := sortedKeys(oldFunctions)
	for _, key := range oldFunctionKeys {
		function := oldFunctions[key]
		if _, exists := newFunctions[key]; !exists {
			diff.droppedFunctions = append(diff.droppedFunctions, function)
		}
	}

	// Find modified functions in deterministic order
	for _, key := range functionKeys {
		newFunction := newFunctions[key]
		if oldFunction, exists := oldFunctions[key]; exists {
			if !functionsEqual(oldFunction, newFunction) {
				diff.modifiedFunctions = append(diff.modifiedFunctions, &functionDiff{
					Old: oldFunction,
					New: newFunction,
				})
			}
		}
	}

	// Compare procedures across all schemas
	oldProcedures := make(map[string]*ir.Procedure)
	newProcedures := make(map[string]*ir.Procedure)

	// Extract procedures from all schemas in oldIR in deterministic order
	for _, dbSchema := range oldIR.Schemas {
		procNames := sortedKeys(dbSchema.Procedures)
		for _, procName := range procNames {
			procedure := dbSchema.Procedures[procName]
			// procName already contains signature as name(arguments) from inspector
			key := procedure.Schema + "." + procName
			oldProcedures[key] = procedure
		}
	}

	// Extract procedures from all schemas in newIR in deterministic order
	for _, dbSchema := range newIR.Schemas {
		procNames := sortedKeys(dbSchema.Procedures)
		for _, procName := range procNames {
			procedure := dbSchema.Procedures[procName]
			// procName already contains signature as name(arguments) from inspector
			key := procedure.Schema + "." + procName
			newProcedures[key] = procedure
		}
	}

	// Find added procedures in deterministic order
	procedureKeys := sortedKeys(newProcedures)
	for _, key := range procedureKeys {
		procedure := newProcedures[key]
		if _, exists := oldProcedures[key]; !exists {
			diff.addedProcedures = append(diff.addedProcedures, procedure)
		}
	}

	// Find dropped procedures in deterministic order
	oldProcedureKeys := sortedKeys(oldProcedures)
	for _, key := range oldProcedureKeys {
		procedure := oldProcedures[key]
		if _, exists := newProcedures[key]; !exists {
			diff.droppedProcedures = append(diff.droppedProcedures, procedure)
		}
	}

	// Find modified procedures in deterministic order
	for _, key := range procedureKeys {
		newProcedure := newProcedures[key]
		if oldProcedure, exists := oldProcedures[key]; exists {
			if !proceduresEqual(oldProcedure, newProcedure) {
				diff.modifiedProcedures = append(diff.modifiedProcedures, &procedureDiff{
					Old: oldProcedure,
					New: newProcedure,
				})
			}
		}
	}

	// Compare aggregates across all schemas
	oldAggregates := make(map[string]*ir.Aggregate)
	newAggregates := make(map[string]*ir.Aggregate)

	// Extract aggregates from all schemas in oldIR in deterministic order
	for _, dbSchema := range oldIR.Schemas {
		aggNames := sortedKeys(dbSchema.Aggregates)
		for _, aggName := range aggNames {
			aggregate := dbSchema.Aggregates[aggName]
			// aggName already contains signature as name(arguments) from inspector
			key := aggregate.Schema + "." + aggName
			oldAggregates[key] = aggregate
		}
	}

	// Extract aggregates from all schemas in newIR in deterministic order
	for _, dbSchema := range newIR.Schemas {
		aggNames := sortedKeys(dbSchema.Aggregates)
		for _, aggName := range aggNames {
			aggregate := dbSchema.Aggregates[aggName]
			// aggName already contains signature as name(arguments) from inspector
			key := aggregate.Schema + "." + aggName
			newAggregates[key] = aggregate
		}
	}

	// Find added aggregates in deterministic order
	aggregateKeys := sortedKeys(newAggregates)
	for _, key := range aggregateKeys {
		aggregate := newAggregates[key]
		if _, exists := oldAggregates[key]; !exists {
			diff.addedAggregates = append(diff.addedAggregates, aggregate)
		}
	}

	// Find dropped aggregates in deterministic order
	oldAggregateKeys := sortedKeys(oldAggregates)
	for _, key := range oldAggregateKeys {
		aggregate := oldAggregates[key]
		if _, exists := newAggregates[key]; !exists {
			diff.droppedAggregates = append(diff.droppedAggregates, aggregate)
		}
	}

	// Find modified aggregates in deterministic order
	for _, key := range aggregateKeys {
		newAggregate := newAggregates[key]
		if oldAggregate, exists := oldAggregates[key]; exists {
			if !aggregatesEqual(oldAggregate, newAggregate) {
				diff.modifiedAggregates = append(diff.modifiedAggregates, &aggregateDiff{
					Old: oldAggregate,
					New: newAggregate,
				})
			}
		}
	}

	// Compare types across all schemas
	oldTypes := make(map[string]*ir.Type)
	newTypes := make(map[string]*ir.Type)

	// Extract types from all schemas in oldIR in deterministic order
	for _, dbSchema := range oldIR.Schemas {
		typeNames := sortedKeys(dbSchema.Types)
		for _, typeName := range typeNames {
			typeObj := dbSchema.Types[typeName]
			key := typeObj.Schema + "." + typeName
			oldTypes[key] = typeObj
		}
	}

	// Extract types from all schemas in newIR in deterministic order
	for _, dbSchema := range newIR.Schemas {
		typeNames := sortedKeys(dbSchema.Types)
		for _, typeName := range typeNames {
			typeObj := dbSchema.Types[typeName]
			key := typeObj.Schema + "." + typeName
			newTypes[key] = typeObj
		}
	}

	// Find added types in deterministic order
	typeKeys := sortedKeys(newTypes)
	for _, key := range typeKeys {
		typeObj := newTypes[key]
		if _, exists := oldTypes[key]; !exists {
			diff.addedTypes = append(diff.addedTypes, typeObj)
		}
	}

	// Find dropped types in deterministic order
	oldTypeKeys := sortedKeys(oldTypes)
	for _, key := range oldTypeKeys {
		typeObj := oldTypes[key]
		if _, exists := newTypes[key]; !exists {
			diff.droppedTypes = append(diff.droppedTypes, typeObj)
		}
	}

	// Find modified types in deterministic order
	for _, key := range typeKeys {
		newType := newTypes[key]
		if oldType, exists := oldTypes[key]; exists {
			if !typesEqual(oldType, newType) {
				diff.modifiedTypes = append(diff.modifiedTypes, &typeDiff{
					Old: oldType,
					New: newType,
				})
			}
		}
	}

	// Compare views across all schemas
	oldViews := make(map[string]*ir.View)
	newViews := make(map[string]*ir.View)

	// Extract views from all schemas in oldIR in deterministic order
	for _, dbSchema := range oldIR.Schemas {
		viewNames := sortedKeys(dbSchema.Views)
		for _, viewName := range viewNames {
			view := dbSchema.Views[viewName]
			key := view.Schema + "." + viewName
			oldViews[key] = view
		}
	}

	// Extract views from all schemas in newIR in deterministic order
	for _, dbSchema := range newIR.Schemas {
		viewNames := sortedKeys(dbSchema.Views)
		for _, viewName := range viewNames {
			view := dbSchema.Views[viewName]
			key := view.Schema + "." + viewName
			newViews[key] = view
		}
	}

	// Find added views in deterministic order
	viewKeys := sortedKeys(newViews)
	for _, key := range viewKeys {
		view := newViews[key]
		if _, exists := oldViews[key]; !exists {
			diff.addedViews = append(diff.addedViews, view)
		}
	}

	// Find dropped views in deterministic order
	oldViewKeys := sortedKeys(oldViews)
	for _, key := range oldViewKeys {
		view := oldViews[key]
		if _, exists := newViews[key]; !exists {
			diff.droppedViews = append(diff.droppedViews, view)
		}
	}

	// Find modified views in deterministic order
	recreatedFunctionLookup := buildRoutineLookup(recreatedFunctions(diff.modifiedFunctions), nil)
	for _, key := range viewKeys {
		newView := newViews[key]
		if oldView, exists := oldViews[key]; exists {
			structurallyDifferent := !viewsEqual(oldView, newView)
			// A view that reads a column being re-created (DROP COLUMN + ADD
			// COLUMN) would block the DROP with SQLSTATE 2BP01, so it goes
			// through the pre-drop/recreate cycle even when unchanged (#591).
			// The live (old) definition is what holds the dependency.
			// Likewise for a view that calls a function being dropped and
			// created again, e.g. for a return type change (#601).
			dependsOnRecreated := viewDependsOnRecreatedColumn(oldView, diff.modifiedTables) ||
				referencesNewFunction(oldView.Definition, oldView.Schema, recreatedFunctionLookup)
			// Check if the view definition itself changed (excluding options).
			// This is used to decide if materialized views need DROP+CREATE:
			// option-only changes should use ALTER VIEW SET/RESET, not recreation.
			definitionChanged := oldView.Definition != newView.Definition || oldView.Materialized != newView.Materialized
			commentChanged := oldView.Comment != newView.Comment
			optionsChanged := !viewOptionsEqual(oldView.Options, newView.Options)

			// Check if indexes changed for materialized views
			indexesChanged := false
			if newView.Materialized {
				oldIndexCount := 0
				newIndexCount := 0
				if oldView.Indexes != nil {
					oldIndexCount = len(oldView.Indexes)
				}
				if newView.Indexes != nil {
					newIndexCount = len(newView.Indexes)
				}
				indexesChanged = oldIndexCount != newIndexCount

				// If counts are same, check if any indexes are different (added/removed/modified)
				if !indexesChanged && oldIndexCount > 0 {
					// Check for added or removed indexes
					for indexName := range newView.Indexes {
						if _, exists := oldView.Indexes[indexName]; !exists {
							indexesChanged = true
							break
						}
					}

					// Check for modified indexes (structure or comments)
					if !indexesChanged {
						for indexName, newIndex := range newView.Indexes {
							if oldIndex, exists := oldView.Indexes[indexName]; exists {
								structurallyEqual := indexesStructurallyEqual(oldIndex, newIndex)
								commentChanged := oldIndex.Comment != newIndex.Comment
								if !structurallyEqual || commentChanged {
									indexesChanged = true
									break
								}
							}
						}
					}
				}
			}

			// Diff triggers on views (e.g., INSTEAD OF triggers)
			addedTriggers, droppedTriggers, modifiedTriggers := diffViewTriggers(oldView, newView)
			triggersChanged := len(addedTriggers) > 0 || len(droppedTriggers) > 0 || len(modifiedTriggers) > 0

			columnCommentsChanged := !maps.Equal(oldView.ColumnComments, newView.ColumnComments)

			if structurallyDifferent || commentChanged || columnCommentsChanged || indexesChanged || triggersChanged || dependsOnRecreated {
				// For materialized views with definition changes, mark for recreation.
				// For regular views with column changes incompatible with CREATE OR REPLACE VIEW,
				// also mark for recreation (issue #308).
				// Use definitionChanged (not structurallyDifferent) so that option-only changes
				// on materialized views use ALTER SET/RESET instead of DROP+CREATE.
				needsRecreate := dependsOnRecreated ||
					(definitionChanged && (newView.Materialized || viewColumnsRequireRecreate(oldView, newView)))

				if needsRecreate {
					diff.modifiedViews = append(diff.modifiedViews, &viewDiff{
						Old:              oldView,
						New:              newView,
						RequiresRecreate: true,
					})
				} else {
					// For regular views or comment-only changes, use the modify approach
					viewDiff := &viewDiff{
						Old:              oldView,
						New:              newView,
						AddedTriggers:    addedTriggers,
						DroppedTriggers:  droppedTriggers,
						ModifiedTriggers: modifiedTriggers,
						OptionsChanged:   optionsChanged,
					}

					// Check for comment changes
					if commentChanged {
						viewDiff.CommentChanged = true
						viewDiff.OldComment = oldView.Comment
						viewDiff.NewComment = newView.Comment
					}

					// For materialized views, also diff indexes
					if newView.Materialized {
						oldIndexes := oldView.Indexes
						newIndexes := newView.Indexes
						if oldIndexes == nil {
							oldIndexes = make(map[string]*ir.Index)
						}
						if newIndexes == nil {
							newIndexes = make(map[string]*ir.Index)
						}

						// Find added indexes
						for indexName, index := range newIndexes {
							if _, exists := oldIndexes[indexName]; !exists {
								viewDiff.AddedIndexes = append(viewDiff.AddedIndexes, index)
							}
						}

						// Find dropped indexes
						for indexName, index := range oldIndexes {
							if _, exists := newIndexes[indexName]; !exists {
								viewDiff.DroppedIndexes = append(viewDiff.DroppedIndexes, index)
							}
						}

						// Find modified indexes
						for indexName, newIndex := range newIndexes {
							if oldIndex, exists := oldIndexes[indexName]; exists {
								structurallyEqual := indexesStructurallyEqual(oldIndex, newIndex)
								commentChanged := oldIndex.Comment != newIndex.Comment

								// If either structure changed or comment changed, treat as modification
								if !structurallyEqual || commentChanged {
									viewDiff.ModifiedIndexes = append(viewDiff.ModifiedIndexes, &IndexDiff{
										Old: oldIndex,
										New: newIndex,
									})
								}
							}
						}
					}

					diff.modifiedViews = append(diff.modifiedViews, viewDiff)
				}
			}
		}
	}

	// Store all new views for dependent view handling (issue #268)
	diff.allNewViews = newViews
	diff.allOldViews = oldViews

	// Views this migration drops and creates again (root recreations and
	// their transitive dependents), keyed by schema.name. DROP VIEW discards
	// the view's ACL, so their grants are re-issued below (#591).
	recreatedViewKeys := collectRecreatedViewKeys(diff.allNewViews, diff.allOldViews, diff.modifiedViews, diff.addedViews)

	// Functions already in the database whose signature is typed on a view
	// being recreated pin its row type and would block the view's RESTRICT
	// drop. Drop them ahead of the view and create them again from the desired
	// state after it, whether or not they changed themselves. An unchanged
	// view rebuilt as a dependent of a recreated view counts too (issue #687).
	//
	// Those functions have dependents of their own that block their forced
	// drop in turn: aggregates built on them (or typed on the view itself) and
	// views that call either. Such dependents are dropped ahead of the
	// functions and, when the migration keeps them, created again after. A
	// kept calling view is itself recreated, so a function typed on it pins
	// it too; the closure is taken to a fixpoint (issue #687).
	diff.recreatedViewLookup = buildViewKeyLookup(recreatedViewKeys, diff.allNewViews)
	// Privilege object names (schema.name(identity args)) of those functions,
	// old and desired: a parameter rename changes the identity but not the key.
	pinnedFunctionPrivileges := make(map[string]bool)
	if len(diff.recreatedViewLookup) > 0 {
		pinning := make(map[*ir.Function]bool)
		pinnedAggregates := make(map[*ir.Aggregate]bool)
		diff.viewsAwaitingPinnedRoutines = make(map[string]bool)
		callingViews := make(map[string]bool)
		for changed := true; changed; {
			changed = false
			// A function the migration drops counts as well: the drop phase
			// runs after these views are dropped, so it is dropped here. So
			// does a function typed on a dropped calling view, and one whose
			// SQL-standard body reads a pinned view or calls a pinned
			// function or aggregate: pg_depend records those, so it blocks
			// the drop in turn.
			pinnedViewLookup := buildPinnedViewLookup(recreatedViewKeys, diff.allNewViews, callingViews, oldViews)
			pinnedRoutineKeys := functionKeySet(diff.functionsPinningRecreatedViews)
			for _, agg := range diff.aggregatesPinningRecreatedViews {
				pinnedRoutineKeys[aggregateDependencyKey(agg)] = true
			}
			pinnedCallLookup := buildRoutineLookup(diff.functionsPinningRecreatedViews, diff.aggregatesPinningRecreatedViews)
			for _, key := range sortedKeys(oldFunctions) {
				oldFunction := oldFunctions[key]
				newFunction, kept := newFunctions[key]
				// A function dropped and created again for a signature change
				// whose desired definition needs a pinned view or routine is
				// created with them, so it joins this batch instead of being
				// recreated on its own before they are back.
				recreatedCaller := kept && functionRequiresRecreate(oldFunction, newFunction) &&
					(functionPinsRelation(newFunction, pinnedViewLookup) || SQLFunctionCallsFunction(newFunction, pinnedCallLookup))
				if pinning[oldFunction] ||
					(!functionPinsRelation(oldFunction, pinnedViewLookup) && !functionDependsOnAny(oldFunction, pinnedRoutineKeys) && !recreatedCaller) {
					continue
				}
				changed = true
				pinning[oldFunction] = true
				pinnedRoutineKeys[functionKey(oldFunction)] = true
				pinnedFunctionPrivileges[oldFunction.Schema+"."+functionPrivilegeObjectName(oldFunction)] = true
				diff.functionsPinningRecreatedViews = append(diff.functionsPinningRecreatedViews, oldFunction)
				if kept {
					pinnedFunctionPrivileges[newFunction.Schema+"."+functionPrivilegeObjectName(newFunction)] = true
					diff.functionsAwaitingRecreatedViews = append(diff.functionsAwaitingRecreatedViews, newFunction)
				}
			}

			pinnedFunctionLookup := buildFunctionLookup(diff.functionsPinningRecreatedViews)
			for _, key := range sortedKeys(oldAggregates) {
				oldAggregate := oldAggregates[key]
				if pinnedAggregates[oldAggregate] ||
					(!aggregateUsesFunction(oldAggregate, pinnedFunctionLookup) && !aggregateReferencesNewView(oldAggregate, pinnedViewLookup)) {
					continue
				}
				changed = true
				pinnedAggregates[oldAggregate] = true
				diff.aggregatesPinningRecreatedViews = append(diff.aggregatesPinningRecreatedViews, oldAggregate)
				if newAggregate, kept := newAggregates[key]; kept {
					diff.aggregatesAwaitingRecreatedViews = append(diff.aggregatesAwaitingRecreatedViews, newAggregate)
				}
			}

			// A view binds to the routines it calls in the database, so the
			// old definition decides; a modified view whose desired definition
			// starts calling one, or reading a view held back here, must wait
			// for that creation as well.
			pinnedRoutineLookup := buildRoutineLookup(diff.functionsPinningRecreatedViews, diff.aggregatesPinningRecreatedViews)
			for _, key := range oldViewKeys {
				if callingViews[key] {
					continue
				}
				oldView := oldViews[key]
				calls := referencesNewFunction(oldView.Definition, oldView.Schema, pinnedRoutineLookup)
				if newView, kept := newViews[key]; kept && !calls {
					calls = referencesNewFunction(newView.Definition, newView.Schema, pinnedRoutineLookup)
					for callingKey := range callingViews {
						if calls {
							break
						}
						calling := oldViews[callingKey]
						calls = viewDependsOnView(newView, calling.Name) || viewDependsOnView(newView, calling.Schema+"."+calling.Name)
					}
				}
				if !calls {
					continue
				}
				changed = true
				// The views built on it in the old state go with it.
				for _, view := range findTransitiveDependents([]*ir.View{oldView}, oldViews, nil) {
					viewKey := view.Schema + "." + view.Name
					if callingViews[viewKey] {
						continue
					}
					callingViews[viewKey] = true
					diff.viewsCallingPinnedRoutines = append(diff.viewsCallingPinnedRoutines, view)
					if _, kept := newViews[viewKey]; kept {
						diff.viewsAwaitingPinnedRoutines[viewKey] = true
						diff.viewsAwaitingRecreatedViews = append(diff.viewsAwaitingRecreatedViews, newViews[viewKey])
						recreatedViewKeys[viewKey] = true
					}
				}
			}
			if changed {
				diff.recreatedViewLookup = buildViewKeyLookup(recreatedViewKeys, diff.allNewViews)
			}
		}

		if len(pinning) > 0 {
			var kept []*functionDiff
			for _, fd := range diff.modifiedFunctions {
				if !pinning[fd.Old] {
					kept = append(kept, fd)
				}
			}
			diff.modifiedFunctions = kept
			var dropped []*ir.Function
			for _, fn := range diff.droppedFunctions {
				if !pinning[fn] {
					dropped = append(dropped, fn)
				}
			}
			diff.droppedFunctions = dropped
		}
		if len(pinnedAggregates) > 0 {
			var kept []*aggregateDiff
			for _, ad := range diff.modifiedAggregates {
				if !pinnedAggregates[ad.Old] {
					kept = append(kept, ad)
				}
			}
			diff.modifiedAggregates = kept
			var dropped []*ir.Aggregate
			for _, agg := range diff.droppedAggregates {
				if !pinnedAggregates[agg] {
					dropped = append(dropped, agg)
				}
			}
			diff.droppedAggregates = dropped
		}
		if len(callingViews) > 0 {
			var kept []*viewDiff
			for _, vd := range diff.modifiedViews {
				if !callingViews[vd.New.Schema+"."+vd.New.Name] {
					kept = append(kept, vd)
				}
			}
			diff.modifiedViews = kept
		}
		diff.pinnedDrops = orderPinnedDrops(diff.viewsCallingPinnedRoutines, diff.functionsPinningRecreatedViews, diff.aggregatesPinningRecreatedViews)
	}

	// Compare sequences across all schemas
	oldSequences := make(map[string]*ir.Sequence)
	newSequences := make(map[string]*ir.Sequence)

	// Extract sequences from all schemas in oldIR in deterministic order
	for _, dbSchema := range oldIR.Schemas {
		seqNames := sortedKeys(dbSchema.Sequences)
		for _, seqName := range seqNames {
			seq := dbSchema.Sequences[seqName]
			key := seq.Schema + "." + seqName
			oldSequences[key] = seq
		}
	}

	// Extract sequences from all schemas in newIR in deterministic order
	for _, dbSchema := range newIR.Schemas {
		seqNames := sortedKeys(dbSchema.Sequences)
		for _, seqName := range seqNames {
			seq := dbSchema.Sequences[seqName]
			key := seq.Schema + "." + seqName
			newSequences[key] = seq
		}
	}

	ownerManaged := managedOwner(newIR, targetSchema) != ""

	// Find added sequences in deterministic order
	seqKeys := sortedKeys(newSequences)
	for _, key := range seqKeys {
		seq := newSequences[key]
		if _, exists := oldSequences[key]; !exists {
			// A partition column supplied by an ancestor only gets a local
			// DEFAULT, so its sequence must be created explicitly. An existing
			// owner column also needs an explicit sequence for ALTER COLUMN.
			suppliedByParent := partitionAddedColumns[seq.Schema+"."+seq.OwnedByTable][seq.OwnedByColumn]
			if !suppliedByParent && isSerialSequence(newTables, seq) && !columnExistsInTables(oldTables, seq.Schema, seq.OwnedByTable, seq.OwnedByColumn) {
				// The new SERIAL column creates the sequence. Emit its comment
				// separately after the column exists.
				if seq.Comment != "" {
					diff.addedSerialSeqComments = append(diff.addedSerialSeqComments, seq)
				}
				continue
			}
			if seq.OwnedByTable != "" && seq.OwnedByColumn != "" && !columnExistsInTables(newTables, seq.Schema, seq.OwnedByTable, seq.OwnedByColumn) {
				// Owner column is not part of the desired state (ignored table or
				// a table in another schema): the sequence cannot be created with
				// its OWNED BY, so leave it to whoever manages that table.
				continue
			}
			diff.addedSequences = append(diff.addedSequences, seq)
			// An explicitly created sequence can only be OWNED BY a column that
			// already exists; if the column is created by this migration, apply
			// the ownership after all tables and columns are in place.
			//
			// With a managed owner the ownership always waits: a sequence can
			// only be attached to a table that has the same owner, and both
			// get theirs in a step after their CREATE (see owner.go).
			if seq.OwnedByTable != "" && seq.OwnedByColumn != "" &&
				(ownerManaged || !columnExistsInTables(oldTables, seq.Schema, seq.OwnedByTable, seq.OwnedByColumn)) {
				diff.deferredSequenceOwners = append(diff.deferredSequenceOwners, seq)
			}
		}
	}

	// Find dropped sequences in deterministic order
	oldSeqKeys := sortedKeys(oldSequences)
	for _, key := range oldSeqKeys {
		seq := oldSequences[key]
		if _, exists := newSequences[key]; !exists {
			// Skip sequences dropped implicitly with their SERIAL column
			if isSerialSequence(oldTables, seq) && !columnExistsInTables(newTables, seq.Schema, seq.OwnedByTable, seq.OwnedByColumn) {
				continue
			}
			diff.droppedSequences = append(diff.droppedSequences, seq)
		}
	}

	// Find modified sequences in deterministic order
	for _, key := range seqKeys {
		newSeq := newSequences[key]
		if oldSeq, exists := oldSequences[key]; exists {
			// Ownership is not part of ALTER SEQUENCE parameter changes; emit it
			// separately once the owning column exists. This also covers a column
			// switching between SERIAL and an explicit same-named sequence, where
			// the only difference is whether the sequence is owned (issue #573).
			if oldSeq.OwnedByTable != newSeq.OwnedByTable || oldSeq.OwnedByColumn != newSeq.OwnedByColumn {
				// If the old owner column is dropped by this migration, release the
				// sequence first: dropping an owning column or table cascades to
				// the sequence, which must survive.
				released := false
				if oldSeq.OwnedByTable != "" && oldSeq.OwnedByColumn != "" && !columnExistsInTables(newTables, oldSeq.Schema, oldSeq.OwnedByTable, oldSeq.OwnedByColumn) {
					unowned := *oldSeq
					unowned.OwnedByTable = ""
					unowned.OwnedByColumn = ""
					diff.releasedSequenceOwners = append(diff.releasedSequenceOwners, &unowned)
					released = true
				}
				switch {
				case newSeq.OwnedByTable != "" && newSeq.OwnedByColumn != "":
					// Only re-point at a column that is part of the desired state
					// (an ignored table or another schema's column cannot be used).
					if columnExistsInTables(newTables, newSeq.Schema, newSeq.OwnedByTable, newSeq.OwnedByColumn) {
						diff.changedSequenceOwners = append(diff.changedSequenceOwners, newSeq)
					}
				case !released:
					diff.changedSequenceOwners = append(diff.changedSequenceOwners, newSeq)
				}
			}
			// Skip SERIAL-backed sequences for structural changes, but allow
			// comment-only changes through so COMMENT ON SEQUENCE can be deployed.
			if isSerialSequence(oldTables, oldSeq) || isSerialSequence(newTables, newSeq) {
				if oldSeq.Comment != newSeq.Comment {
					diff.modifiedSequences = append(diff.modifiedSequences, &sequenceDiff{
						Old: oldSeq,
						New: newSeq,
					})
				}
				continue
			}
			if !sequencesEqual(oldSeq, newSeq) || oldSeq.Comment != newSeq.Comment {
				diff.modifiedSequences = append(diff.modifiedSequences, &sequenceDiff{
					Old: oldSeq,
					New: newSeq,
				})
			}
		}
	}

	// Compare default privileges across all schemas
	oldDefaultPrivs := make(map[string]*ir.DefaultPrivilege)
	newDefaultPrivs := make(map[string]*ir.DefaultPrivilege)

	// Extract default privileges from all schemas in oldIR
	for _, dbSchema := range oldIR.Schemas {
		for _, dp := range dbSchema.DefaultPrivileges {
			key := dp.OwnerRole + ":" + string(dp.ObjectType) + ":" + dp.Grantee
			oldDefaultPrivs[key] = dp
		}
	}

	// Extract default privileges from all schemas in newIR
	for _, dbSchema := range newIR.Schemas {
		for _, dp := range dbSchema.DefaultPrivileges {
			key := dp.OwnerRole + ":" + string(dp.ObjectType) + ":" + dp.Grantee
			newDefaultPrivs[key] = dp
		}
	}

	// Find added default privileges
	for key, dp := range newDefaultPrivs {
		if _, exists := oldDefaultPrivs[key]; !exists {
			diff.addedDefaultPrivileges = append(diff.addedDefaultPrivileges, dp)
		}
	}

	// Find dropped default privileges
	for key, dp := range oldDefaultPrivs {
		if _, exists := newDefaultPrivs[key]; !exists {
			diff.droppedDefaultPrivileges = append(diff.droppedDefaultPrivileges, dp)
		}
	}

	// Find modified default privileges
	for key, newDP := range newDefaultPrivs {
		if oldDP, exists := oldDefaultPrivs[key]; exists {
			if !defaultPrivilegesEqual(oldDP, newDP) {
				diff.modifiedDefaultPrivileges = append(diff.modifiedDefaultPrivileges, &defaultPrivilegeDiff{
					Old: oldDP,
					New: newDP,
				})
			}
		}
	}

	// Sort default privileges for deterministic output (by owner_role, then object_type, then grantee)
	sort.Slice(diff.addedDefaultPrivileges, func(i, j int) bool {
		if diff.addedDefaultPrivileges[i].OwnerRole != diff.addedDefaultPrivileges[j].OwnerRole {
			return diff.addedDefaultPrivileges[i].OwnerRole < diff.addedDefaultPrivileges[j].OwnerRole
		}
		if diff.addedDefaultPrivileges[i].ObjectType != diff.addedDefaultPrivileges[j].ObjectType {
			return diff.addedDefaultPrivileges[i].ObjectType < diff.addedDefaultPrivileges[j].ObjectType
		}
		return diff.addedDefaultPrivileges[i].Grantee < diff.addedDefaultPrivileges[j].Grantee
	})
	sort.Slice(diff.droppedDefaultPrivileges, func(i, j int) bool {
		if diff.droppedDefaultPrivileges[i].OwnerRole != diff.droppedDefaultPrivileges[j].OwnerRole {
			return diff.droppedDefaultPrivileges[i].OwnerRole < diff.droppedDefaultPrivileges[j].OwnerRole
		}
		if diff.droppedDefaultPrivileges[i].ObjectType != diff.droppedDefaultPrivileges[j].ObjectType {
			return diff.droppedDefaultPrivileges[i].ObjectType < diff.droppedDefaultPrivileges[j].ObjectType
		}
		return diff.droppedDefaultPrivileges[i].Grantee < diff.droppedDefaultPrivileges[j].Grantee
	})
	sort.Slice(diff.modifiedDefaultPrivileges, func(i, j int) bool {
		if diff.modifiedDefaultPrivileges[i].New.OwnerRole != diff.modifiedDefaultPrivileges[j].New.OwnerRole {
			return diff.modifiedDefaultPrivileges[i].New.OwnerRole < diff.modifiedDefaultPrivileges[j].New.OwnerRole
		}
		if diff.modifiedDefaultPrivileges[i].New.ObjectType != diff.modifiedDefaultPrivileges[j].New.ObjectType {
			return diff.modifiedDefaultPrivileges[i].New.ObjectType < diff.modifiedDefaultPrivileges[j].New.ObjectType
		}
		return diff.modifiedDefaultPrivileges[i].New.Grantee < diff.modifiedDefaultPrivileges[j].New.Grantee
	})

	// Compare explicit object privileges across all schemas
	// Use GetFullKey() to avoid overwrites when same (object, grantee) has different grant options
	// Aggregate ACLs are exported by dump. Managing them in migrations also
	// requires scheduling them around aggregate drops and recreations.
	includePrivilege := func(objectType ir.PrivilegeObjectType) bool {
		return dump || objectType != ir.PrivilegeObjectTypeAggregate
	}
	// Types this migration drops and creates again (a domain whose collation
	// changed, a range whose definition changed), keyed by schema.name like
	// the privilege object keys below: DROP discards the type's ACL, so the
	// desired grants and public revokes are re-issued after the recreation
	// instead of being treated as unchanged (issue #731).
	replacedTypeKeys := make(map[string]bool)
	for _, td := range replacedTypes(diff.modifiedTypes) {
		replacedTypeKeys[td.New.Schema+"."+td.New.Name] = true
	}
	// Likewise for a function dropped and created again because its return
	// type, OUT parameters or parameter names changed: DROP FUNCTION
	// discards the function's ACL, so an unchanged grant or public revoke
	// must be re-issued after the recreation (#753).
	recreatedFunctionPrivileges := make(map[string]bool)
	for _, fd := range diff.modifiedFunctions {
		if functionRequiresRecreate(fd.Old, fd.New) {
			recreatedFunctionPrivileges[fd.Old.Schema+"."+functionPrivilegeObjectName(fd.Old)] = true
		}
	}
	// A parameter change can also force DROP PROCEDURE. Replay its ACL so a
	// SECURITY DEFINER procedure does not regain default PUBLIC access.
	recreatedProcedurePrivileges := make(map[string]bool)
	for _, pd := range diff.modifiedProcedures {
		if pd.requiresRecreate() {
			recreatedProcedurePrivileges[pd.Old.Schema+"."+procedurePrivilegeObjectName(pd.Old)] = true
		}
	}
	oldPrivs := make(map[string]*ir.Privilege)
	newPrivs := make(map[string]*ir.Privilege)

	for _, dbSchema := range oldIR.Schemas {
		for _, p := range dbSchema.Privileges {
			if !includePrivilege(p.ObjectType) {
				continue
			}
			// A grant on a view that is dropped and created again by this
			// migration does not survive; leaving it out of the old state
			// makes the desired grant come back as an addition, emitted after
			// the views are recreated (#591).
			if (p.ObjectType == ir.PrivilegeObjectTypeTable || p.ObjectType == ir.PrivilegeObjectTypeView) &&
				recreatedViewKeys[dbSchema.Name+"."+p.ObjectName] {
				continue
			}
			// Likewise for a function dropped and created again around a view
			// recreation; its grants are re-issued after it (#687).
			if p.ObjectType == ir.PrivilegeObjectTypeFunction &&
				(pinnedFunctionPrivileges[dbSchema.Name+"."+p.ObjectName] || recreatedFunctionPrivileges[dbSchema.Name+"."+p.ObjectName]) {
				continue
			}
			if p.ObjectType == ir.PrivilegeObjectTypeProcedure && recreatedProcedurePrivileges[dbSchema.Name+"."+p.ObjectName] {
				continue
			}
			// Likewise for a type dropped and created again because its
			// definition changed (a domain's collation, a range's subtype):
			// DROP discards the type's ACL, so an unchanged grant must be
			// re-issued after the recreation (#731).
			if p.ObjectType == ir.PrivilegeObjectTypeType && replacedTypeKeys[dbSchema.Name+"."+p.ObjectName] {
				continue
			}
			key := p.GetFullKey()
			oldPrivs[key] = p
		}
	}

	for _, dbSchema := range newIR.Schemas {
		for _, p := range dbSchema.Privileges {
			if !includePrivilege(p.ObjectType) {
				continue
			}
			key := p.GetFullKey()
			newPrivs[key] = p
		}
	}

	// Build index by GetObjectKey() to find matching privileges for modification detection
	oldPrivsByObjectKey := make(map[string][]*ir.Privilege)
	newPrivsByObjectKey := make(map[string][]*ir.Privilege)
	for _, p := range oldPrivs {
		key := p.GetObjectKey()
		oldPrivsByObjectKey[key] = append(oldPrivsByObjectKey[key], p)
	}
	for _, p := range newPrivs {
		key := p.GetObjectKey()
		newPrivsByObjectKey[key] = append(newPrivsByObjectKey[key], p)
	}

	// Track which privileges have been matched for modification
	matchedOld := make(map[string]bool)
	matchedNew := make(map[string]bool)

	// Find modified privileges - match by GetObjectKey() to detect grant option changes
	for objectKey, newList := range newPrivsByObjectKey {
		oldList := oldPrivsByObjectKey[objectKey]
		if len(oldList) == 0 {
			continue
		}

		// Simple case: one privilege each, check for modification
		if len(oldList) == 1 && len(newList) == 1 {
			oldP, newP := oldList[0], newList[0]
			if !privilegesEqual(oldP, newP) {
				diff.modifiedPrivileges = append(diff.modifiedPrivileges, &privilegeDiff{
					Old: oldP,
					New: newP,
				})
			}
			matchedOld[oldP.GetFullKey()] = true
			matchedNew[newP.GetFullKey()] = true
			continue
		}

		// Complex case: multiple privileges with same object key but different grant options
		// Match by full key first, then handle remaining as add/drop
		for _, newP := range newList {
			fullKey := newP.GetFullKey()
			if oldP, exists := oldPrivs[fullKey]; exists {
				if !privilegesEqual(oldP, newP) {
					diff.modifiedPrivileges = append(diff.modifiedPrivileges, &privilegeDiff{
						Old: oldP,
						New: newP,
					})
				}
				matchedOld[fullKey] = true
				matchedNew[fullKey] = true
			}
		}
	}

	// Collect default privileges from the desired state (new IR)
	// These are used to filter out privileges that are covered by default privileges
	var newDefaultPrivileges []*ir.DefaultPrivilege
	for _, dbSchema := range newIR.Schemas {
		newDefaultPrivileges = append(newDefaultPrivileges, dbSchema.DefaultPrivileges...)
	}

	// Build "active" default privileges - defaults that will be active when new tables are created.
	// This includes:
	// 1. Old defaults (already on target database) - these apply immediately when table is created,
	//    EXCEPT those scheduled to be dropped (drops run before creates)
	// 2. Added defaults (will be created BEFORE tables in our migration order)
	// NOT included: Modified defaults - the modification runs AFTER table creation, so the OLD
	// version is what's active when the table is created. The old defaults are already included.
	// See https://github.com/pgplex/pgschema/pull/257#pullrequestreview-3706696119

	// Build a set of dropped default privilege keys for exclusion
	droppedDefaultPrivKeys := make(map[string]bool)
	for _, dp := range diff.droppedDefaultPrivileges {
		key := dp.OwnerRole + ":" + string(dp.ObjectType) + ":" + dp.Grantee
		droppedDefaultPrivKeys[key] = true
	}

	var activeDefaultPrivileges []*ir.DefaultPrivilege
	for _, dbSchema := range oldIR.Schemas {
		for _, dp := range dbSchema.DefaultPrivileges {
			key := dp.OwnerRole + ":" + string(dp.ObjectType) + ":" + dp.Grantee
			if !droppedDefaultPrivKeys[key] {
				activeDefaultPrivileges = append(activeDefaultPrivileges, dp)
			}
		}
	}
	activeDefaultPrivileges = append(activeDefaultPrivileges, diff.addedDefaultPrivileges...)

	// Find added privileges (in new but not matched). Every one of them is emitted, including
	// those on new tables that an active default privilege would also grant: a default fires
	// only for objects created by its FOR ROLE owner, and the role that will run this plan is
	// not known here (apply may run as a different role than plan, and a dump has no apply role
	// at all). Relying on the default to grant them silently lost the privilege whenever the
	// roles differed, while the explicit GRANT is a no-op when the default did fire (issue #696).
	for fullKey, p := range newPrivs {
		if !matchedNew[fullKey] {
			diff.addedPrivileges = append(diff.addedPrivileges, p)
		}
	}

	// Find dropped privileges (in old but not matched)
	// Skip privileges that are covered by default privileges in the desired state
	for fullKey, p := range oldPrivs {
		if !matchedOld[fullKey] {
			// Check if this privilege is covered by a default privilege
			if !isPrivilegeCoveredByDefaultPrivileges(p, newDefaultPrivileges) {
				diff.droppedPrivileges = append(diff.droppedPrivileges, p)
			}
		}
	}

	// Handle privileges that would be auto-granted by default privileges on new objects
	// but should be explicitly revoked because the user didn't include them in the new state.
	// These must be processed AFTER the tables are created, not in the drop phase.
	// Use activeDefaultPrivileges because that's what will be granted when the table is created.
	// Computed for every active default regardless of its FOR ROLE owner: the REVOKE is a no-op
	// when the default did not fire for the applying role, and withholds the access when it did,
	// so a plan or dump stays correct under whichever role runs it (issues #253, #696).
	diff.revokedDefaultGrantsOnNewTables = computeRevokedDefaultGrants(diff.addedTables, newPrivs, activeDefaultPrivileges)

	// Sort privileges for deterministic output
	sort.Slice(diff.addedPrivileges, func(i, j int) bool {
		return diff.addedPrivileges[i].GetObjectKey() < diff.addedPrivileges[j].GetObjectKey()
	})
	sort.Slice(diff.droppedPrivileges, func(i, j int) bool {
		return diff.droppedPrivileges[i].GetObjectKey() < diff.droppedPrivileges[j].GetObjectKey()
	})
	sort.Slice(diff.modifiedPrivileges, func(i, j int) bool {
		return diff.modifiedPrivileges[i].New.GetObjectKey() < diff.modifiedPrivileges[j].New.GetObjectKey()
	})

	// Compare revoked default privileges across all schemas
	oldRevokedPrivs := make(map[string]*ir.RevokedDefaultPrivilege)
	newRevokedPrivs := make(map[string]*ir.RevokedDefaultPrivilege)

	for _, dbSchema := range oldIR.Schemas {
		for _, r := range dbSchema.RevokedDefaultPrivileges {
			if !includePrivilege(r.ObjectType) {
				continue
			}
			// A revoke on a function dropped and created again around a view
			// recreation is lost with the function; leaving it out of the old
			// state makes the desired revoke come back as an addition (#687).
			if r.ObjectType == ir.PrivilegeObjectTypeFunction &&
				(pinnedFunctionPrivileges[dbSchema.Name+"."+r.ObjectName] || recreatedFunctionPrivileges[dbSchema.Name+"."+r.ObjectName]) {
				continue
			}
			if r.ObjectType == ir.PrivilegeObjectTypeProcedure && recreatedProcedurePrivileges[dbSchema.Name+"."+r.ObjectName] {
				continue
			}
			// Likewise for a replaced type: the revoke is lost with the drop,
			// so the desired revoke comes back as an addition, emitted right
			// after the recreation (#731).
			if r.ObjectType == ir.PrivilegeObjectTypeType && replacedTypeKeys[dbSchema.Name+"."+r.ObjectName] {
				continue
			}
			key := r.GetObjectKey()
			oldRevokedPrivs[key] = r
		}
	}

	for _, dbSchema := range newIR.Schemas {
		for _, r := range dbSchema.RevokedDefaultPrivileges {
			if !includePrivilege(r.ObjectType) {
				continue
			}
			key := r.GetObjectKey()
			newRevokedPrivs[key] = r
		}
	}

	// Find added revoked default privileges (new revokes)
	for key, r := range newRevokedPrivs {
		if _, exists := oldRevokedPrivs[key]; !exists {
			diff.addedRevokedDefaultPrivs = append(diff.addedRevokedDefaultPrivs, r)
		}
	}

	// Find dropped revoked default privileges (restored defaults)
	for key, r := range oldRevokedPrivs {
		if _, exists := newRevokedPrivs[key]; !exists {
			diff.droppedRevokedDefaultPrivs = append(diff.droppedRevokedDefaultPrivs, r)
		}
	}

	// Sort revoked default privileges for deterministic output
	sort.Slice(diff.addedRevokedDefaultPrivs, func(i, j int) bool {
		return diff.addedRevokedDefaultPrivs[i].GetObjectKey() < diff.addedRevokedDefaultPrivs[j].GetObjectKey()
	})
	sort.Slice(diff.droppedRevokedDefaultPrivs, func(i, j int) bool {
		return diff.droppedRevokedDefaultPrivs[i].GetObjectKey() < diff.droppedRevokedDefaultPrivs[j].GetObjectKey()
	})

	// Compare column privileges across all schemas
	oldColPrivs := make(map[string]*ir.ColumnPrivilege)
	newColPrivs := make(map[string]*ir.ColumnPrivilege)

	for _, dbSchema := range oldIR.Schemas {
		for _, cp := range dbSchema.ColumnPrivileges {
			key := cp.GetFullKey()
			oldColPrivs[key] = cp
		}
	}

	// Desired grants that touch a column this migration re-creates, or sit on
	// a view it drops and creates again, keyed like newColPrivs. DROP COLUMN
	// discards that column's ACL and DROP VIEW the whole relation's, so such
	// a grant must be issued again afterwards even when the old and desired
	// grants match (#591). The old grant stays in the old state so that
	// removals on surviving columns of a grouped grant are still revoked by
	// the normal comparison.
	newColPrivsOnRecreated := make(map[string]bool)
	for _, dbSchema := range newIR.Schemas {
		for _, cp := range dbSchema.ColumnPrivileges {
			key := cp.GetFullKey()
			newColPrivs[key] = cp
			relationKey := dbSchema.Name + "." + cp.TableName
			if recreatedViewKeys[relationKey] || columnPrivilegeTouchesColumns(cp, recreatedColumnsByTable[relationKey]) {
				newColPrivsOnRecreated[key] = true
			}
		}
	}

	// Build index by GetObjectKey() for modification detection
	oldColPrivsByObjectKey := make(map[string][]*ir.ColumnPrivilege)
	newColPrivsByObjectKey := make(map[string][]*ir.ColumnPrivilege)
	for _, cp := range oldColPrivs {
		key := cp.GetObjectKey()
		oldColPrivsByObjectKey[key] = append(oldColPrivsByObjectKey[key], cp)
	}
	for _, cp := range newColPrivs {
		key := cp.GetObjectKey()
		newColPrivsByObjectKey[key] = append(newColPrivsByObjectKey[key], cp)
	}

	// Track which column privileges have been matched
	matchedOldColPrivs := make(map[string]bool)
	matchedNewColPrivs := make(map[string]bool)

	// Find modified column privileges
	for objectKey, newList := range newColPrivsByObjectKey {
		oldList := oldColPrivsByObjectKey[objectKey]
		if len(oldList) == 0 {
			continue
		}

		// Simple case: one privilege each
		if len(oldList) == 1 && len(newList) == 1 {
			oldCP, newCP := oldList[0], newList[0]
			if !columnPrivilegesEqual(oldCP, newCP) {
				diff.modifiedColumnPrivileges = append(diff.modifiedColumnPrivileges, &columnPrivilegeDiff{
					Old: oldCP,
					New: newCP,
				})
			}
			matchedOldColPrivs[oldCP.GetFullKey()] = true
			matchedNewColPrivs[newCP.GetFullKey()] = true
			continue
		}

		// Complex case: match by full key
		for _, newCP := range newList {
			fullKey := newCP.GetFullKey()
			if oldCP, exists := oldColPrivs[fullKey]; exists {
				if !columnPrivilegesEqual(oldCP, newCP) {
					diff.modifiedColumnPrivileges = append(diff.modifiedColumnPrivileges, &columnPrivilegeDiff{
						Old: oldCP,
						New: newCP,
					})
				}
				matchedOldColPrivs[fullKey] = true
				matchedNewColPrivs[fullKey] = true
			}
		}
	}

	// Find added column privileges. A matched grant on a re-created column is
	// added as well: it is re-issued after the column is back (#591).
	for fullKey, cp := range newColPrivs {
		if !matchedNewColPrivs[fullKey] || newColPrivsOnRecreated[fullKey] {
			diff.addedColumnPrivileges = append(diff.addedColumnPrivileges, cp)
		}
	}

	// Find dropped column privileges
	for fullKey, cp := range oldColPrivs {
		if !matchedOldColPrivs[fullKey] {
			diff.droppedColumnPrivileges = append(diff.droppedColumnPrivileges, cp)
		}
	}

	// Sort column privileges for deterministic output
	sort.Slice(diff.addedColumnPrivileges, func(i, j int) bool {
		return diff.addedColumnPrivileges[i].GetObjectKey() < diff.addedColumnPrivileges[j].GetObjectKey()
	})
	sort.Slice(diff.droppedColumnPrivileges, func(i, j int) bool {
		return diff.droppedColumnPrivileges[i].GetObjectKey() < diff.droppedColumnPrivileges[j].GetObjectKey()
	})
	sort.Slice(diff.modifiedColumnPrivileges, func(i, j int) bool {
		return diff.modifiedColumnPrivileges[i].New.GetObjectKey() < diff.modifiedColumnPrivileges[j].New.GetObjectKey()
	})

	// Sort tables and views topologically for consistent ordering
	// Pre-sort by name to ensure deterministic insertion order for cycle breaking
	sort.Slice(diff.addedTables, func(i, j int) bool {
		return diff.addedTables[i].Schema+"."+diff.addedTables[i].Name < diff.addedTables[j].Schema+"."+diff.addedTables[j].Name
	})
	diff.addedTables = topologicallySortTables(diff.addedTables)

	sort.Slice(diff.droppedTables, func(i, j int) bool {
		return diff.droppedTables[i].Schema+"."+diff.droppedTables[i].Name < diff.droppedTables[j].Schema+"."+diff.droppedTables[j].Name
	})
	diff.droppedTables = reverseSlice(topologicallySortTables(diff.droppedTables))
	diff.addedViews = topologicallySortViews(diff.addedViews)
	diff.droppedViews = reverseSlice(topologicallySortViews(diff.droppedViews))

	// Sort ModifiedTables topologically based on constraint dependencies
	// This ensures that UNIQUE/PK constraints are added before FKs that reference them
	// Pre-sort by name to ensure deterministic insertion order for cycle breaking
	sortModifiedTables(diff.modifiedTables)
	var cutFKs []*deferredConstraint
	diff.modifiedTables, cutFKs = topologicallySortModifiedTables(diff.modifiedTables, newTables)

	// Sort individual table objects (indexes, triggers, policies, constraints) within each table
	sortTableObjects(diff.modifiedTables)

	// Detect foreign keys bound to unique/PK constraints being replaced; they
	// must be dropped before and recreated after the replacement (issue #439)
	diff.fkPreDrops, diff.fkPostAdds, diff.suppressedInlineFKs = planFKRecreationForReplacedConstraints(diff.modifiedTables, diff.addedTables, oldTables, newTables)
	// Foreign keys whose ordering edge was cut to keep an inheritance child
	// after its parent are created in the post-add step as well
	for _, fk := range cutFKs {
		if diff.suppressedInlineFKs == nil {
			diff.suppressedInlineFKs = make(map[string]bool)
		}
		diff.suppressedInlineFKs[constraintPathKey(fk.constraint)] = true
		diff.fkPostAdds = append(diff.fkPostAdds, fk)
	}

	// A brand new SERIAL column/table can be adopting a sequence that already
	// exists in the old state (issue #573): PostgreSQL's SERIAL shorthand
	// issues its own CREATE SEQUENCE, which fails with "relation already
	// exists" when that sequence is already there. Render those columns with
	// their underlying type and explicit DEFAULT nextval(...) instead; the
	// modified-sequence pass above already attaches OWNED BY afterwards.
	downgradeCollidingSerialColumns(diff, oldSequences)

	// Create a diffCollector and generate SQL
	collector := newDiffCollector()
	// Plan rows after table and foreign key changes are known. A dump
	// writes managed rows separately from the schema.
	if !dump {
		dataDiffs, err := diffTableData(oldTables, newTables, dataTypes{old: oldTypes, new: newTypes}, targetSchema)
		if err != nil {
			return nil, err
		}
		collector.afterData = diff.constraintsAfterData(dataDiffs)
		diff.dataDiffs, err = generateDataSQL(dataDiffs, targetSchema, qualifySchema)
		if err != nil {
			return nil, err
		}
	}
	collector.qualifySchema = qualifySchema
	collector.shadowedTypes = make(map[string]bool)
	for _, name := range append(oldIR.Metadata.ShadowedTypes, newIR.Metadata.ShadowedTypes...) {
		collector.shadowedTypes[name] = true
	}
	collector.shadowedFunctions = make(map[string]bool)
	for _, name := range append(oldIR.Metadata.ShadowedFunctions, newIR.Metadata.ShadowedFunctions...) {
		collector.shadowedFunctions[name] = true
	}
	diff.partitionIndexes = planPartitionIndexCreation(diff.addedTables, newTables, dump)
	diff.collectMigrationSQL(targetSchema, collector)
	collector.finishDataConstraints()
	return addOwnershipSteps(collector.diffs, oldIR, newIR, ownerScope{
		targetSchema:      targetSchema,
		qualifySchema:     qualifySchema,
		majorVersion:      targetMajorVersion,
		shadowedFunctions: collector.shadowedFunctions,
		shadowedTypes:     collector.shadowedTypes,
	}), nil
}

// collectMigrationSQL populates the collector with SQL statements for the diff
// The collector must not be nil
func (d *ddlDiff) collectMigrationSQL(targetSchema string, collector *diffCollector) {
	// Enum label additions run first. They must precede the create phase, since
	// a newly created object (e.g. a table column default) may use the new label.
	// And because ADD VALUE forces a commit right after it, nothing destructive
	// may come before it: a later failure could then no longer roll that back.
	// ADD VALUE only depends on the enum itself, which already exists.
	generateModifyEnumsSQL(d.modifiedTypes, targetSchema, collector)

	// Drop the functions typed on a view being recreated before any view is
	// dropped, so the view's RESTRICT drop succeeds; they are created again
	// after the view in the modify phase. Their own dependents go first: the
	// views calling them or an aggregate built on them, and the functions
	// typed on those views in turn, each before what it depends on (issue #687).
	preDroppedViews := make(map[string]bool)
	droppedViewKeys := make(map[string]bool, len(d.droppedViews))
	for _, view := range d.droppedViews {
		droppedViewKeys[view.Schema+"."+view.Name] = true
	}
	for _, drop := range d.pinnedDrops {
		switch {
		case drop.view != nil:
			d.dropViewAhead(drop.view, droppedViewKeys, targetSchema, collector, preDroppedViews)
		case drop.aggregate != nil:
			generateDropAggregatesSQL([]*ir.Aggregate{drop.aggregate}, targetSchema, collector)
		case drop.function != nil:
			generateDropFunctionsSQL([]*ir.Function{drop.function}, targetSchema, collector)
		}
	}

	// Pre-drop materialized views that depend on tables being modified/dropped
	// This must happen BEFORE table operations to avoid dependency errors
	d.generatePreDropMaterializedViewsSQL(targetSchema, collector, preDroppedViews)

	// Release sequences whose owning column is about to be dropped, so the
	// drop does not cascade to a sequence the desired state still needs.
	for _, seq := range d.releasedSequenceOwners {
		generateSequenceOwnedBySQL(seq, targetSchema, DiffOperationAlter, collector)
	}

	// First: Drop operations (in reverse dependency order)
	typeDropsAfterTables := d.generateDropSQL(targetSchema, collector, preDroppedViews)

	// Then: Create operations (in dependency order)
	d.generateCreateSQL(targetSchema, collector)

	// Finally: Modify operations
	d.generateModifySQL(targetSchema, collector, preDroppedViews, typeDropsAfterTables)
}

// generatePreDropMaterializedViewsSQL drops materialized views that depend on
// tables being modified or dropped. This must happen before table operations.
// Every view it drops is added to preDropped (schema.name keys) so later
// phases skip the drop.
func (d *ddlDiff) generatePreDropMaterializedViewsSQL(targetSchema string, collector *diffCollector, preDropped map[string]bool) {
	// Build set of tables being modified or dropped
	affectedTables := make(map[string]*ir.Table)
	for _, table := range d.droppedTables {
		key := table.Schema + "." + table.Name
		affectedTables[key] = table
	}
	for _, tableDiff := range d.modifiedTables {
		key := tableDiff.Table.Schema + "." + tableDiff.Table.Name
		affectedTables[key] = tableDiff.Table
	}

	if len(affectedTables) == 0 {
		return
	}

	// Pre-drop regular views that require recreation and depend on tables with
	// destructive changes (dropped tables or dropped columns). The ALTER TABLE
	// DROP COLUMN / DROP TABLE runs before the modify-views phase, so the live
	// view would block it with SQLSTATE 2BP01 (issue #444).
	d.generatePreDropRecreatedRegularViewsSQL(targetSchema, collector, preDropped)

	// Check modifiedViews with RequiresRecreate for dependencies on affected tables
	for _, viewDiff := range d.modifiedViews {
		if !viewDiff.RequiresRecreate || !viewDiff.New.Materialized {
			continue
		}

		viewKey := viewDiff.Old.Schema + "." + viewDiff.Old.Name
		if preDropped[viewKey] {
			continue
		}

		// Check if this view depends on any affected table
		for _, table := range affectedTables {
			if viewDependsOnTable(viewDiff.Old, table.Schema, table.Name) {
				// Views that read it are dropped first, or its RESTRICT drop
				// fails; the modify-views phase creates the kept ones again (#707).
				views, droppedViews := d.viewsToDropAhead([]*ir.View{viewDiff.Old})
				for _, view := range views {
					if view.Schema+"."+view.Name != viewKey {
						d.dropViewAhead(view, droppedViews, targetSchema, collector, preDropped)
					}
				}

				// Pre-drop this materialized view (it will be recreated later)
				viewName := qualifyEntityName(viewDiff.Old.Schema, viewDiff.Old.Name, targetSchema)
				sql := fmt.Sprintf("DROP MATERIALIZED VIEW %s RESTRICT;", viewName)

				// Use DiffOperationRecreate to indicate this DROP is part of a
				// modification cycle - the view will be recreated after table changes
				context := &diffContext{
					Type:                DiffTypeMaterializedView,
					Operation:           DiffOperationRecreate,
					Path:                Path(viewDiff.Old.Schema, viewDiff.Old.Name),
					Source:              viewDiff.Old,
					CanRunInTransaction: true,
				}
				collector.collect(context, sql)

				preDropped[viewKey] = true
				break
			}
		}
	}

	// Check droppedViews for dependencies on dropped tables (for CASCADE scenario)
	for _, view := range d.droppedViews {
		if !view.Materialized {
			continue
		}

		viewKey := view.Schema + "." + view.Name
		if preDropped[viewKey] {
			continue
		}

		// Check if this view depends on any dropped table
		for _, table := range d.droppedTables {
			if viewDependsOnTable(view, table.Schema, table.Name) {
				// Pre-drop this materialized view before the table CASCADE
				viewName := qualifyEntityName(view.Schema, view.Name, targetSchema)
				sql := fmt.Sprintf("DROP MATERIALIZED VIEW %s RESTRICT;", viewName)

				context := &diffContext{
					Type:                DiffTypeMaterializedView,
					Operation:           DiffOperationDrop,
					Path:                Path(view.Schema, view.Name),
					Source:              view,
					CanRunInTransaction: true,
				}
				collector.collect(context, sql)

				preDropped[viewKey] = true
				break
			}
		}
	}
}

// generatePreDropRecreatedRegularViewsSQL pre-drops regular (non-materialized)
// views that require recreation and whose old definition depends on a table
// being dropped or losing columns. Without this, the ALTER TABLE DROP COLUMN /
// DROP TABLE emitted earlier in the plan fails because the live view still
// depends on the column or table (issue #444). Transitive dependent views are
// dropped first so the RESTRICT drops succeed; they are recreated later by the
// modify-views phase. Pre-dropped views are recorded in preDropped so the
// modify-views phase skips their DROP and only emits the CREATE.
func (d *ddlDiff) generatePreDropRecreatedRegularViewsSQL(targetSchema string, collector *diffCollector, preDropped map[string]bool) {
	// Build the set of tables with destructive changes
	destructiveTables := []*ir.Table{}
	destructiveTables = append(destructiveTables, d.droppedTables...)
	for _, tableDiff := range d.modifiedTables {
		if len(tableDiff.DroppedColumns) > 0 || len(tableDiff.TypeChangedColumns) > 0 {
			destructiveTables = append(destructiveTables, tableDiff.Table)
		}
	}
	if len(destructiveTables) == 0 {
		return
	}

	// Collect old views to pre-drop
	var viewsToPreDrop []*ir.View
	for _, viewDiff := range d.modifiedViews {
		if !viewDiff.RequiresRecreate || viewDiff.New.Materialized {
			continue
		}
		for _, table := range destructiveTables {
			if viewDependsOnTable(viewDiff.Old, table.Schema, table.Name) {
				viewsToPreDrop = append(viewsToPreDrop, viewDiff.Old)
				break
			}
		}
	}
	d.preDropViewsWithDependents(viewsToPreDrop, targetSchema, collector, preDropped)
}

// preDropViewsWithDependents drops the given old views ahead of the
// modify-views phase, together with the views that transitively depend on
// them, and records every drop in preDropped so that phase only emits the
// CREATE.
func (d *ddlDiff) preDropViewsWithDependents(viewsToPreDrop []*ir.View, targetSchema string, collector *diffCollector, preDropped map[string]bool) {
	views, droppedViews := d.viewsToDropAhead(viewsToPreDrop)
	for _, view := range views {
		d.dropViewAhead(view, droppedViews, targetSchema, collector, preDropped)
	}
}

// viewsToDropAhead returns the given old views and the views that
// transitively depend on them, dependents first, and the schema.name keys of
// the views this migration drops for good (see dropViewAhead).
func (d *ddlDiff) viewsToDropAhead(roots []*ir.View) ([]*ir.View, map[string]bool) {
	droppedViews := make(map[string]bool, len(d.droppedViews))
	for _, droppedView := range d.droppedViews {
		droppedViews[droppedView.Schema+"."+droppedView.Name] = true
	}
	if len(roots) == 0 {
		return nil, droppedViews
	}

	// Dependent views must be dropped before the views they reference. They
	// are recreated later by the modify-views phase.
	dependentViewsCtx := findDependentViewsForRecreatedViews(d.allNewViews, d.modifiedViews, d.addedViews)

	toDrop := make(map[string]*ir.View)
	var insertionOrder []string
	addView := func(view *ir.View) {
		key := view.Schema + "." + view.Name
		if _, exists := toDrop[key]; !exists {
			toDrop[key] = view
			insertionOrder = append(insertionOrder, key)
		}
	}
	for _, view := range roots {
		addView(view)
		for _, depView := range dependentViewsCtx.GetDependents(view.Schema + "." + view.Name) {
			addView(depView)
		}
	}

	// The dependent context above follows the desired definitions, so it
	// cannot see a view this migration drops, or a kept view that reads a
	// view being dropped here only in its live definition (#707). Either
	// would make the RESTRICT pre-drop fail, so hoist its DROP here too. The
	// drop phase skips a dropped view via filterPreDroppedViews; a kept view
	// is marked for recreation (see collectRecreatedViewKeys).
	oldViewKeys := sortedKeys(d.allOldViews)
	for changed := true; changed; {
		changed = false
		for _, key := range oldViewKeys {
			if _, exists := toDrop[key]; exists {
				continue
			}
			oldView := d.allOldViews[key]
			for _, target := range toDrop {
				if viewDependsOnView(oldView, target.Name) ||
					viewDependsOnView(oldView, target.Schema+"."+target.Name) {
					addView(oldView)
					changed = true
					break
				}
			}
		}
	}

	// Drop dependents before the views they reference, ordered by their live
	// definitions: those are what the database checks on each drop (#707).
	views := make([]*ir.View, 0, len(toDrop))
	for _, key := range insertionOrder {
		if live := d.allOldViews[key]; live != nil {
			views = append(views, live)
		} else {
			views = append(views, toDrop[key])
		}
	}
	return reverseSlice(topologicallySortViews(views)), droppedViews
}

// dropViewAhead drops an old view ahead of the phase that would otherwise
// drop it, unless preDropped already records it, and records it there. A view
// in droppedViews (schema.name keys of the views the migration drops for good)
// is a plain drop; any other is created again later.
func (d *ddlDiff) dropViewAhead(view *ir.View, droppedViews map[string]bool, targetSchema string, collector *diffCollector, preDropped map[string]bool) {
	viewKey := view.Schema + "." + view.Name
	if preDropped[viewKey] {
		return
	}

	viewName := qualifyEntityName(view.Schema, view.Name, targetSchema)
	diffType := DiffTypeView
	sql := fmt.Sprintf("DROP VIEW IF EXISTS %s RESTRICT;", viewName)
	if view.Materialized {
		diffType = DiffTypeMaterializedView
		sql = fmt.Sprintf("DROP MATERIALIZED VIEW IF EXISTS %s RESTRICT;", viewName)
	}
	operation := DiffOperationRecreate
	if droppedViews[viewKey] {
		operation = DiffOperationDrop
	}

	context := &diffContext{
		Type:                diffType,
		Operation:           operation,
		Path:                Path(view.Schema, view.Name),
		Source:              view,
		CanRunInTransaction: true,
	}
	collector.collect(context, sql)
	preDropped[viewKey] = true
}

// functionKey returns fn's schema.name(args) key, the form Function.Dependencies
// uses to name the functions fn depends on.
func functionKey(fn *ir.Function) string {
	return fn.Schema + "." + fn.Name + "(" + fn.GetArguments() + ")"
}

// aggregateDependencyKey returns agg's schema.name(args) key, the form
// Function.Dependencies uses when a SQL-standard body calls the aggregate.
// The argument types keep the catalog's spelling here, so an aggregate over
// a type the normalizer respells (timestamp with time zone) is not matched.
func aggregateDependencyKey(agg *ir.Aggregate) string {
	return agg.Schema + "." + agg.Name + "(" + agg.Arguments + ")"
}

// functionPinsRelation reports whether fn holds a catalog dependency on a
// relation in the lookup: through its signature, or through a SQL-standard
// body that reads it. A quoted body records no such dependency.
func functionPinsRelation(fn *ir.Function, relations map[string]struct{}) bool {
	if functionSignatureReferencesRelation(fn, relations) {
		return true
	}
	return fn != nil && hasSQLStandardBody(fn.Definition) && bodyReferencesRelation(fn.Definition, relations)
}

// functionKeySet returns the functionKey of each function as a set.
func functionKeySet(functions []*ir.Function) map[string]bool {
	keys := make(map[string]bool, len(functions))
	for _, fn := range functions {
		keys[functionKey(fn)] = true
	}
	return keys
}

// functionDependsOnAny reports whether fn depends, per pg_depend, on a function
// whose functionKey is in keys.
func functionDependsOnAny(fn *ir.Function, keys map[string]bool) bool {
	for _, dep := range fn.Dependencies {
		if keys[dep] {
			return true
		}
	}
	return false
}

// buildPinnedViewLookup returns a case-insensitive lookup (see
// buildSchemaNameLookup) of every view whose drop the migration forces ahead of
// the drop phase: the recreated views, resolved through newViews, and the
// callers of a pinned routine, kept or dropped, resolved through oldViews.
func buildPinnedViewLookup(recreatedKeys map[string]bool, newViews map[string]*ir.View, callingKeys map[string]bool, oldViews map[string]*ir.View) map[string]struct{} {
	var names []struct{ schema, name string }
	for key := range recreatedKeys {
		if view := newViews[key]; view != nil {
			names = append(names, struct{ schema, name string }{view.Schema, view.Name})
		}
	}
	for key := range callingKeys {
		if view := oldViews[key]; view != nil {
			names = append(names, struct{ schema, name string }{view.Schema, view.Name})
		}
	}
	return buildSchemaNameLookup(names)
}

// pinnedDrop is one object dropped ahead of a view recreation: exactly one
// field is set (issue #687).
type pinnedDrop struct {
	view      *ir.View
	function  *ir.Function
	aggregate *ir.Aggregate
}

// orderPinnedDrops orders the views, functions and aggregates dropped ahead of
// a view recreation so that each comes before the objects it depends on: a
// view before the routines it calls and the views it reads, a function before
// the views it pins (see functionPinsRelation) and the routines it depends on
// per pg_depend (a SQL-standard body's callees), an aggregate before its
// support functions and the views in its signature. Among objects ready at
// the same time, views go first, then aggregates, then functions, each by
// name. A dependency cycle, which PostgreSQL would not allow, falls back to
// that order.
func orderPinnedDrops(views []*ir.View, functions []*ir.Function, aggregates []*ir.Aggregate) []pinnedDrop {
	type node struct {
		drop pinnedDrop
		rank string // sort key: kind, then name
		deps []int  // nodes this one depends on
	}
	var nodes []*node
	for _, view := range views {
		nodes = append(nodes, &node{drop: pinnedDrop{view: view}, rank: "0." + view.Schema + "." + view.Name})
	}
	for _, agg := range aggregates {
		nodes = append(nodes, &node{drop: pinnedDrop{aggregate: agg}, rank: "1." + aggregateSortKey(agg)})
	}
	for _, fn := range functions {
		nodes = append(nodes, &node{drop: pinnedDrop{function: fn}, rank: "2." + fn.Schema + "." + fn.Name + "(" + fn.GetArguments() + ")"})
	}

	dependsOn := func(a, b *node) bool {
		switch {
		case a.drop.view != nil && b.drop.view != nil:
			return viewDependsOnView(a.drop.view, b.drop.view.Name) || viewDependsOnView(a.drop.view, b.drop.view.Schema+"."+b.drop.view.Name)
		case a.drop.view != nil && b.drop.function != nil:
			return referencesNewFunction(a.drop.view.Definition, a.drop.view.Schema, buildFunctionLookup([]*ir.Function{b.drop.function}))
		case a.drop.view != nil && b.drop.aggregate != nil:
			return referencesNewFunction(a.drop.view.Definition, a.drop.view.Schema, buildRoutineLookup(nil, []*ir.Aggregate{b.drop.aggregate}))
		case a.drop.function != nil && b.drop.view != nil:
			return functionPinsRelation(a.drop.function, buildViewLookup([]*ir.View{b.drop.view}))
		case a.drop.function != nil && b.drop.function != nil:
			return slices.Contains(a.drop.function.Dependencies, functionKey(b.drop.function))
		case a.drop.function != nil && b.drop.aggregate != nil:
			return slices.Contains(a.drop.function.Dependencies, aggregateDependencyKey(b.drop.aggregate))
		case a.drop.aggregate != nil && b.drop.view != nil:
			return aggregateReferencesNewView(a.drop.aggregate, buildViewLookup([]*ir.View{b.drop.view}))
		case a.drop.aggregate != nil && b.drop.function != nil:
			return aggregateUsesFunction(a.drop.aggregate, buildFunctionLookup([]*ir.Function{b.drop.function}))
		}
		return false
	}
	// dependents[i] counts the nodes still to drop that depend on node i.
	dependents := make([]int, len(nodes))
	for i, a := range nodes {
		for j, b := range nodes {
			if i != j && dependsOn(a, b) {
				a.deps = append(a.deps, j)
				dependents[j]++
			}
		}
	}

	ordered := make([]pinnedDrop, 0, len(nodes))
	done := make([]bool, len(nodes))
	for len(ordered) < len(nodes) {
		next := -1
		for i, n := range nodes {
			if !done[i] && dependents[i] == 0 && (next < 0 || n.rank < nodes[next].rank) {
				next = i
			}
		}
		if next < 0 {
			// Cycle: take the first remaining node by rank.
			for i, n := range nodes {
				if !done[i] && (next < 0 || n.rank < nodes[next].rank) {
					next = i
				}
			}
		}
		done[next] = true
		ordered = append(ordered, nodes[next].drop)
		for _, dep := range nodes[next].deps {
			dependents[dep]--
		}
	}
	return ordered
}

// generateCreateSQL generates CREATE statements in dependency order
func (d *ddlDiff) generateCreateSQL(targetSchema string, collector *diffCollector) {
	// Note: Schema creation is out of scope for schema-level comparisons

	// Build function lookup early - needed for both domain and table dependency checks
	newFunctionLookup := buildFunctionLookup(d.addedFunctions)

	// Build lookup of new table names for domain-references-table check.
	// A table implicitly creates a composite row type with the same name,
	// so CREATE DOMAIN y AS x requires CREATE TABLE x to come first.
	newTableNameLookup := make(map[string]struct{}, len(d.addedTables))
	for _, table := range d.addedTables {
		newTableNameLookup[strings.ToLower(table.Name)] = struct{}{}
		if table.Schema != "" {
			qualified := fmt.Sprintf("%s.%s", strings.ToLower(table.Schema), strings.ToLower(table.Name))
			newTableNameLookup[qualified] = struct{}{}
		}
	}

	// Separate types into three buckets:
	// 1. Types/domains with no deps on new functions or tables — created immediately.
	// 2. Domains with function deps ONLY (no table dep), and range types whose
	//    subtype_diff is a new function — created after functions but before
	//    tables, so tables that use the type as a column type work.
	// 3. Domains and composites with table deps (with or without function deps)
	//    — created after ALL tables, because the domain's base type or a
	//    composite attribute is a table's implicit row type.
	typesWithoutDeps := []*ir.Type{}
	typesWithFunctionDepsOnly := []*ir.Type{}
	domainsWithTableDeps := []*ir.Type{}
	// Two separate lookups so table classification can distinguish which
	// deferred-domain bucket a column type belongs to.
	functionDomainLookup := make(map[string]struct{})
	tableDomainLookup := make(map[string]struct{})

	addToLookup := func(lookup map[string]struct{}, typeObj *ir.Type) {
		add := func(name string) {
			lookup[strings.ToLower(name)] = struct{}{}
			if typeObj.Schema != "" && !strings.Contains(name, ".") {
				qualified := fmt.Sprintf("%s.%s", strings.ToLower(typeObj.Schema), strings.ToLower(name))
				lookup[qualified] = struct{}{}
			}
		}
		add(typeObj.Name)
		// A column of the range's multirange waits for the range as well.
		if typeObj.Kind == ir.TypeKindRange && typeObj.MultirangeTypeName != "" {
			add(unquoteIdent(typeObj.MultirangeTypeName))
		}
	}

	// A modified type with no ALTER (a range) is replaced in the slot its new
	// definition would get as a new type: after the drop phase has removed
	// the old dependents, and after any new function or type it needs.
	replaced := replacedTypes(d.modifiedTypes)
	candidateTypes := append([]*ir.Type{}, d.addedTypes...)
	for _, diff := range replaced {
		candidateTypes = append(candidateTypes, diff.New)
	}
	sort.SliceStable(candidateTypes, func(i, j int) bool {
		return typeGraphKey(candidateTypes[i].Schema, candidateTypes[i].Name) < typeGraphKey(candidateTypes[j].Schema, candidateTypes[j].Name)
	})

	for _, typeObj := range candidateTypes {
		if typeObj.Kind == ir.TypeKindEnum {
			typesWithoutDeps = append(typesWithoutDeps, typeObj)
			continue
		}
		hasTableDep := typeReferencesNewTable(typeObj, newTableNameLookup)
		hasFunctionDep := typeReferencesNewFunction(typeObj, newFunctionLookup)
		if hasTableDep {
			domainsWithTableDeps = append(domainsWithTableDeps, typeObj)
			addToLookup(tableDomainLookup, typeObj)
		} else if hasFunctionDep {
			typesWithFunctionDepsOnly = append(typesWithFunctionDepsOnly, typeObj)
			addToLookup(functionDomainLookup, typeObj)
		} else {
			typesWithoutDeps = append(typesWithoutDeps, typeObj)
		}
	}
	// A type built on a deferred one (a composite with a range attribute, a
	// domain over a range's multirange, a range over a deferred domain) waits
	// with it, and anything built on that waits too.
	if len(domainsWithTableDeps) > 0 || len(typesWithFunctionDepsOnly) > 0 {
		afterTables := make(map[*ir.Type]bool)
		for _, t := range dependentTypes(candidateTypes, domainsWithTableDeps) {
			afterTables[t] = true
		}
		afterFunctions := make(map[*ir.Type]bool)
		for _, t := range dependentTypes(candidateTypes, typesWithFunctionDepsOnly) {
			afterFunctions[t] = true
		}
		var stay []*ir.Type
		for _, t := range typesWithoutDeps {
			switch {
			case afterTables[t]:
				domainsWithTableDeps = append(domainsWithTableDeps, t)
				addToLookup(tableDomainLookup, t)
			case afterFunctions[t]:
				typesWithFunctionDepsOnly = append(typesWithFunctionDepsOnly, t)
				addToLookup(functionDomainLookup, t)
			default:
				stay = append(stay, t)
			}
		}
		typesWithoutDeps = stay
		var keep []*ir.Type
		for _, t := range typesWithFunctionDepsOnly {
			if afterTables[t] {
				domainsWithTableDeps = append(domainsWithTableDeps, t)
				addToLookup(tableDomainLookup, t)
			} else {
				keep = append(keep, t)
			}
		}
		typesWithFunctionDepsOnly = keep
	}
	// Build map of existing tables (tables being modified, so they already exist)
	existingTables := make(map[string]bool, len(d.modifiedTables))
	for _, tableDiff := range d.modifiedTables {
		key := fmt.Sprintf("%s.%s", tableDiff.Table.Schema, tableDiff.Table.Name)
		existingTables[key] = true
	}
	// Build lookup of all new table names (qualified) for policy deferral (#373).
	// Policies that reference other new tables must be deferred until all tables exist.
	newTableLookup := make(map[string]struct{}, len(d.addedTables))
	for _, table := range d.addedTables {
		newTableLookup[fmt.Sprintf("%s.%s", strings.ToLower(table.Schema), strings.ToLower(table.Name))] = struct{}{}
	}
	var shouldDeferPolicy func(*ir.RLSPolicy) bool
	if len(newFunctionLookup) > 0 || len(newTableLookup) > 0 {
		shouldDeferPolicy = func(policy *ir.RLSPolicy) bool {
			if policyReferencesNewFunction(policy, newFunctionLookup) {
				return true
			}
			return policyReferencesOtherNewTable(policy, newTableLookup)
		}
	}

	// Separate tables into three buckets based on their dependencies:
	// 1. No deps → created first (functions may reference these)
	// 2. Depends on new functions or function-dep-only domains → created after
	//    functions and function-dep domains
	// 3. Uses a table-dep domain as a column type → created after table-dep
	//    domains (which themselves come after all other tables)
	tablesWithoutDeps := []*ir.Table{}
	tablesWithDeps := []*ir.Table{}
	tablesAfterTableDomains := []*ir.Table{}

	tableBatch := func(table *ir.Table) int {
		if tableUsesDeferredDomain(table, tableDomainLookup) {
			return 2
		}
		if tableReferencesNewFunction(table, newFunctionLookup) || tableUsesDeferredDomain(table, functionDomainLookup) {
			return 1
		}
		return 0
	}
	batches := make(map[string]int, len(d.addedTables))
	newTableRows := make(map[string]*ir.Table, len(d.addedTables))
	for _, table := range d.addedTables {
		batches[table.Schema+"."+table.Name] = tableBatch(table)
		newTableRows[typeGraphKey(table.Schema, table.Name)] = table
	}
	attributeStage := func(typ *ir.Type, attr *ir.TypeColumn) compositeAttributeStage {
		// The inspector schema-qualifies user-defined types, so an unqualified
		// built-in cannot match the row type of a table with the same name.
		if table := newTableRows[extractTypeName(attr.DataType, "")]; table != nil {
			return [3]compositeAttributeStage{afterFirstTables, afterSecondTables, afterThirdTables}[batches[table.Schema+"."+table.Name]]
		}
		name := extractBaseTypeName(attr.DataType)
		switch {
		case typeMatchesLookup(name, typ.Schema, tableDomainLookup):
			return afterTableTypes
		case typeMatchesLookup(name, typ.Schema, functionDomainLookup):
			return afterFunctionTypes
		default:
			return afterEarlyTypes
		}
	}
	var attributeStages map[*ir.TypeColumn]compositeAttributeStage
	attributesAt := func(stage compositeAttributeStage) func(*ir.Type, *ir.TypeColumn) bool {
		return func(_ *ir.Type, attr *ir.TypeColumn) bool { return attributeStages[attr] == stage }
	}
	for {
		// An inheritance child cannot precede its parent. addedTables lists
		// parents before children, so one pass reaches every level.
		for _, table := range d.addedTables {
			key := table.Schema + "." + table.Name
			for _, parent := range table.Inherits {
				batches[key] = max(batches[key], batches[parent.Schema+"."+parent.Name])
			}
		}
		var storageBatches map[string]int
		attributeStages, storageBatches = planCompositeAttributeStages(d.modifiedTypes, attributeStage)
		// A new table whose default or CHECK calls a function reading one of
		// these attributes must wait for that function and its callees.
		lateAttributes := deferredCompositeAttributes(d.modifiedTypes, func(_ *ir.Type, attr *ir.TypeColumn) bool {
			return attributeStages[attr] == afterSecondTables || attributeStages[attr] == afterTableTypes
		})
		if len(lateAttributes) == 0 && len(storageBatches) == 0 {
			break
		}
		var readers, otherFunctions []*ir.Function
		for _, fn := range d.addedFunctions {
			if functionReadsCompositeAttribute(fn, lateAttributes) {
				readers = append(readers, fn)
			} else {
				otherFunctions = append(otherFunctions, fn)
			}
		}
		_, readers = holdBackCallers(otherFunctions, readers)
		readerLookup := buildFunctionLookup(readers)
		promoted := false
		for _, table := range d.addedTables {
			key := table.Schema + "." + table.Name
			batch := batches[key]
			if batch < 2 && tableReferencesNewFunction(table, readerLookup) {
				batch = 2
			}
			if len(storageBatches) > 0 {
				for _, col := range table.Columns {
					batch = max(batch, storageBatches[extractTypeName(col.DataType, "")])
				}
			}
			if batch > batches[key] {
				batches[key] = batch
				promoted = true
			}
		}
		if !promoted {
			break
		}
	}
	for _, table := range d.addedTables {
		key := table.Schema + "." + table.Name
		switch batches[key] {
		case 2:
			tablesAfterTableDomains = append(tablesAfterTableDomains, table)
		case 1:
			tablesWithDeps = append(tablesWithDeps, table)
		default:
			tablesWithoutDeps = append(tablesWithoutDeps, table)
		}
	}

	// Create types and attributes whose prerequisites already exist (#625, #705).
	generateCreateTypesSQL(typesWithoutDeps, replaced, targetSchema, collector)
	generateModifyCompositesSQL(d.modifiedTypes, targetSchema, collector, attributesAt(afterEarlyTypes))
	generateCreateSequencesSQL(d.addedSequences, d.deferredSequenceOwners, targetSchema, collector)
	// Create default privileges BEFORE tables so auto-grants apply to new tables.
	generateCreateDefaultPrivilegesSQL(d.addedDefaultPrivileges, targetSchema, collector)

	// Create tables WITHOUT function/domain dependencies first (functions may reference these)
	parentAddedColumns := addedParentColumns(d.modifiedTables)
	deferredPolicies1, deferredConstraints1 := generateCreateTablesSQL(tablesWithoutDeps, targetSchema, collector, existingTables, shouldDeferPolicy, d.suppressedInlineFKs, d.allNewTables, d.partitionIndexes, parentAddedColumns)
	generateModifyCompositesSQL(d.modifiedTypes, targetSchema, collector, attributesAt(afterFirstTables))

	// Build view lookup - needed for detecting functions that depend on views
	newViewLookup := buildViewLookup(d.addedViews)

	// Separate functions into those with/without view dependencies
	// Functions that reference views in their return type or parameters must be created after views
	functionsWithoutViewDeps := d.addedFunctions
	var functionsWithViewDeps []*ir.Function
	if len(newViewLookup) > 0 {
		functionsWithoutViewDeps = nil
		for _, fn := range d.addedFunctions {
			if functionReferencesNewView(fn, newViewLookup) {
				functionsWithViewDeps = append(functionsWithViewDeps, fn)
			} else {
				functionsWithoutViewDeps = append(functionsWithoutViewDeps, fn)
			}
		}
		// A SQL function calling a view-dependent function waits for it too.
		functionsWithoutViewDeps, functionsWithViewDeps = holdBackCallers(functionsWithoutViewDeps, functionsWithViewDeps)
	}

	// Functions whose return/parameter type references a view being recreated
	// (DROP + CREATE in the modify phase) must be created AFTER that recreation.
	// For a signature-changed function the old definition was dropped in the drop
	// phase; creating the new one now (before the view's DROP) would re-pin the old
	// view and block its RESTRICT drop (issue #480). Pull them out of both buckets
	// and defer to the modify phase.
	recreatedViewLookup := d.recreatedViewLookup
	if len(recreatedViewLookup) > 0 {
		deferRecreated := func(fns []*ir.Function) []*ir.Function {
			var keep []*ir.Function
			for _, fn := range fns {
				if functionReferencesNewView(fn, recreatedViewLookup) {
					d.functionsAwaitingRecreatedViews = append(d.functionsAwaitingRecreatedViews, fn)
				} else {
					keep = append(keep, fn)
				}
			}
			return keep
		}
		functionsWithoutViewDeps = deferRecreated(functionsWithoutViewDeps)
		functionsWithViewDeps = deferRecreated(functionsWithViewDeps)
		// A SQL-language function calling a deferred function is validated
		// against it at creation, so it waits with it (#687).
		functionsWithoutViewDeps, d.functionsAwaitingRecreatedViews = holdBackCallers(functionsWithoutViewDeps, d.functionsAwaitingRecreatedViews)
		functionsWithViewDeps, d.functionsAwaitingRecreatedViews = holdBackCallers(functionsWithViewDeps, d.functionsAwaitingRecreatedViews)
	}

	// A SQL-language function whose body reads a column that ALTER TABLE adds
	// to an existing table is validated against that column at creation, so it
	// is created in the modify phase, after the column, with the views held
	// back for the same reason (#624). A SQL function calling it waits with it.
	addedColLookup := buildModifiedTableAddedColumnLookup(d.modifiedTables, d.allNewTables)
	if len(addedColLookup) > 0 {
		deferAddedColumnReaders := func(fns []*ir.Function) []*ir.Function {
			var keep []*ir.Function
			for _, fn := range fns {
				if functionReadsAddedColumn(fn, addedColLookup) {
					d.functionsAwaitingDeferredViews = append(d.functionsAwaitingDeferredViews, fn)
				} else {
					keep = append(keep, fn)
				}
			}
			return keep
		}
		functionsWithoutViewDeps = deferAddedColumnReaders(functionsWithoutViewDeps)
		functionsWithViewDeps = deferAddedColumnReaders(functionsWithViewDeps)
		functionsWithoutViewDeps, d.functionsAwaitingDeferredViews = holdBackCallers(functionsWithoutViewDeps, d.functionsAwaitingDeferredViews)
		functionsWithViewDeps, d.functionsAwaitingDeferredViews = holdBackCallers(functionsWithViewDeps, d.functionsAwaitingDeferredViews)
	}

	// SQL-language functions whose body calls a new aggregate are validated
	// against it at creation, so they are created after the aggregates instead
	// of in the table-relative batches below (#580).
	// A kept aggregate dropped ahead of a pinned function counts too: its
	// callers wait for its recreation (#687).
	var functionsCallingAggregates []*ir.Function
	functionsWithoutViewDeps, functionsCallingAggregates = splitFunctionsCallingAggregates(functionsWithoutViewDeps, append(append([]*ir.Aggregate{}, d.addedAggregates...), d.aggregatesAwaitingRecreatedViews...))

	// Separate functions WITHOUT view deps into those that reference deferred
	// tables and those that don't. Functions that query new tables must be
	// created after those tables (issue #530). Functions referencing tables in
	// tablesAfterTableDomains (the last table batch) must come after even that
	// batch, or a signature using such a table's row type fails to resolve.
	buildTableLookup := func(tables []*ir.Table) map[string]struct{} {
		lookup := make(map[string]struct{}, len(tables))
		for _, table := range tables {
			qualified := fmt.Sprintf("%s.%s", strings.ToLower(table.Schema), strings.ToLower(table.Name))
			lookup[qualified] = struct{}{}
			lookup[strings.ToLower(table.Name)] = struct{}{}
		}
		return lookup
	}
	functionsWithoutTableDeps := functionsWithoutViewDeps
	var functionsWithTableDeps []*ir.Function
	var functionsAfterAllTables []*ir.Function
	// Readers of a composite attribute altered after a deferred domain batch,
	// created right after that alteration (issue #625)
	var readersAfterFunctionBatch, readersAfterTableBatch []*ir.Function
	if len(tablesWithDeps) > 0 || len(tablesAfterTableDomains) > 0 || len(functionDomainLookup) > 0 || len(tableDomainLookup) > 0 {
		tablesWithDepsLookup := buildTableLookup(tablesWithDeps)
		lastBatchLookup := buildTableLookup(tablesAfterTableDomains)
		afterSecondTableAttributes := deferredCompositeAttributes(d.modifiedTypes, attributesAt(afterSecondTables))
		afterThirdTableAttributes := deferredCompositeAttributes(d.modifiedTypes, attributesAt(afterThirdTables))
		functionsWithoutTableDeps = nil
		for _, fn := range functionsWithoutViewDeps {
			// A function whose signature uses a deferred type (a domain or
			// range created after the first functions, or after all tables)
			// waits for that type. SQL functions reading a row-typed
			// composite attribute also wait for its ALTER TYPE.
			switch {
			case functionReferencesNewTable(fn, lastBatchLookup) || functionSignatureReferencesRelation(fn, tableDomainLookup) || functionReadsCompositeAttribute(fn, afterThirdTableAttributes):
				functionsAfterAllTables = append(functionsAfterAllTables, fn)
			case functionReferencesNewTable(fn, tablesWithDepsLookup) || functionSignatureReferencesRelation(fn, functionDomainLookup) || functionReadsCompositeAttribute(fn, afterSecondTableAttributes):
				functionsWithTableDeps = append(functionsWithTableDeps, fn)
			default:
				functionsWithoutTableDeps = append(functionsWithoutTableDeps, fn)
			}
		}
		// A function whose body may depend on a postponed key (issue #653) is
		// validated at creation, so one referencing a hierarchy that completes
		// in a later batch moves after that batch, unless an earlier table or
		// domain needs it first.
		functionsWithoutTableDeps, functionsWithTableDeps, functionsAfterAllTables = holdBackKeyDependentFunctions(d.partitionIndexes, batches, d.addedTables, typesWithFunctionDepsOnly, functionsWithoutTableDeps, functionsWithTableDeps, functionsAfterAllTables)
		// A SQL-language function whose body reads a composite attribute that
		// is added or altered only after a deferred domain batch is validated
		// against it at creation, so it is created right after that
		// alteration, before the tables of that batch that may need it
		// (issue #625).
		afterFunctionBatch := deferredCompositeAttributes(d.modifiedTypes, attributesAt(afterFunctionTypes))
		afterTableBatch := deferredCompositeAttributes(d.modifiedTypes, attributesAt(afterTableTypes))
		if len(afterFunctionBatch) > 0 || len(afterTableBatch) > 0 {
			deferredDomains := append(append([]*ir.Type{}, typesWithFunctionDepsOnly...), domainsWithTableDeps...)
			functionsWithoutTableDeps, readersAfterFunctionBatch, functionsWithTableDeps, readersAfterTableBatch = holdBackDeferredAttributeReaders(functionsWithoutTableDeps, functionsWithTableDeps, afterFunctionBatch, afterTableBatch, deferredDomains)
		}
		// A SQL function calling a function from a later batch is validated against
		// it at creation, so it moves to that batch even if it touches no new table.
		ordered := holdBackCallersAcrossOrderedBatches(functionsWithoutTableDeps, readersAfterFunctionBatch, functionsWithTableDeps, readersAfterTableBatch, functionsAfterAllTables)
		functionsWithoutTableDeps, readersAfterFunctionBatch, functionsWithTableDeps, readersAfterTableBatch, functionsAfterAllTables = ordered[0], ordered[1], ordered[2], ordered[3], ordered[4]
	}

	// Create functions WITHOUT view dependencies AND WITHOUT table dependencies
	// (these are safe to create before tables with function/domain dependencies)
	generateCreateFunctionsSQL(functionsWithoutTableDeps, targetSchema, collector)

	// Create domains that only depend on functions (not tables). These must come
	// after functions but before tables, because tables may use these domains as
	// column types.
	generateCreateTypesSQL(typesWithFunctionDepsOnly, replaced, targetSchema, collector)

	// Composite attributes typed on a domain of that batch, then the SQL
	// functions reading them (issue #625)
	generateModifyCompositesSQL(d.modifiedTypes, targetSchema, collector, attributesAt(afterFunctionTypes))
	generateCreateFunctionsSQL(readersAfterFunctionBatch, targetSchema, collector)

	// Create procedures (procedures may depend on tables and domains)
	// A procedure whose body may depend on a postponed key (issue #653) waits
	// for the batch in which that hierarchy completes, like a function.
	proceduresNow, proceduresAfterSecondBatch, proceduresAfterThirdBatch := holdBackKeyDependentProcedures(d.partitionIndexes, batches, d.addedTables, d.addedProcedures)
	// A procedure whose parameter is a type created after all tables (a
	// domain or composite over a table's row type, issue #626) waits for the
	// last batch as well.
	if len(tableDomainLookup) > 0 {
		var now, second []*ir.Procedure
		for _, proc := range proceduresNow {
			if procedureSignatureReferencesRelation(proc, tableDomainLookup) {
				proceduresAfterThirdBatch = append(proceduresAfterThirdBatch, proc)
			} else {
				now = append(now, proc)
			}
		}
		for _, proc := range proceduresAfterSecondBatch {
			if procedureSignatureReferencesRelation(proc, tableDomainLookup) {
				proceduresAfterThirdBatch = append(proceduresAfterThirdBatch, proc)
			} else {
				second = append(second, proc)
			}
		}
		proceduresNow, proceduresAfterSecondBatch = now, second
	}
	generateCreateProceduresSQL(proceduresNow, targetSchema, collector)

	// Create tables WITH function/domain dependencies (now that functions and deferred domains exist)
	deferredPolicies2, deferredConstraints2 := generateCreateTablesSQL(tablesWithDeps, targetSchema, collector, existingTables, shouldDeferPolicy, d.suppressedInlineFKs, d.allNewTables, d.partitionIndexes, parentAddedColumns)
	generateModifyCompositesSQL(d.modifiedTypes, targetSchema, collector, attributesAt(afterSecondTables))

	// Create functions WITHOUT view deps that reference new tables (now that all tables exist)
	// These functions query tables that were created in tablesWithDeps above (issue #530)
	generateCreateFunctionsSQL(functionsWithTableDeps, targetSchema, collector)
	generateCreateProceduresSQL(proceduresAfterSecondBatch, targetSchema, collector)

	// Create domains whose base type is a new table's implicit row type (issue #535).
	// Emitted after ALL other tables so the row type exists, even if the domain also
	// depends on a function (which was already created above).
	generateCreateTypesSQL(domainsWithTableDeps, replaced, targetSchema, collector)

	// Composite attributes typed on a domain of that batch, then the SQL
	// functions reading them (issue #625)
	generateModifyCompositesSQL(d.modifiedTypes, targetSchema, collector, attributesAt(afterTableTypes))
	generateCreateFunctionsSQL(readersAfterTableBatch, targetSchema, collector)

	// Create tables that use table-dep domains as column types (now that those domains exist).
	deferredPolicies3, deferredConstraints3 := generateCreateTablesSQL(tablesAfterTableDomains, targetSchema, collector, existingTables, shouldDeferPolicy, d.suppressedInlineFKs, d.allNewTables, d.partitionIndexes, parentAddedColumns)
	generateModifyCompositesSQL(d.modifiedTypes, targetSchema, collector, attributesAt(afterThirdTables))

	// Create functions that reference tables in the last table batch above.
	generateCreateFunctionsSQL(functionsAfterAllTables, targetSchema, collector)
	generateCreateProceduresSQL(proceduresAfterThirdBatch, targetSchema, collector)

	// Emit COMMENT ON SEQUENCE for sequences created implicitly via CREATE TABLE (SERIAL/BIGSERIAL).
	// These were skipped from addedSequences but their comments must still be deployed.
	for _, seq := range d.addedSerialSeqComments {
		generateSequenceComment(seq, targetSchema, DiffOperationCreate, collector)
	}

	// Postponed PRIMARY KEY and UNIQUE constraints are normally added inside
	// the table batches as each hierarchy completes; any remaining family comes
	// before the standalone partitioned indexes, which may attach to them.
	d.partitionIndexes.generateDeferredConstraintSQL(targetSchema, collector)
	d.partitionIndexes.generateSQL(targetSchema, collector)

	// Add deferred foreign key constraints from ALL batches AFTER all tables are created
	// This ensures FK references to tables in any batch work correctly
	allDeferredConstraints := append(append(deferredConstraints1, deferredConstraints2...), deferredConstraints3...)
	allDeferredConstraints = topologicallySortDeferredConstraints(allDeferredConstraints)
	generateDeferredConstraintsSQL(allDeferredConstraints, targetSchema, collector)

	// Create aggregates after their transition/final functions AND all tables exist
	// (an aggregate may use a new table's row type as an argument or state type), and
	// before views, which may reference the aggregates in their definitions.
	// Aggregates that depend on a new view, either through their own argument,
	// state, or return type, or through a support function that does, are held
	// back until the view and the view-dependent functions exist (#580).
	// Aggregates typed on a view being recreated, or built on a function that is,
	// wait for the recreation in the modify phase, like those functions (issue #480).
	// This split comes first so an aggregate that also depends on a new view is
	// still held for the recreation, which happens after the whole create phase.
	// Kept aggregates dropped ahead of a pinned function are already waiting
	// there (issue #687).
	aggregatesToCreateNow, aggregatesAwaitingRecreatedViews := splitAggregatesByViewDeps(d.addedAggregates, recreatedViewLookup, buildFunctionLookup(d.functionsAwaitingRecreatedViews))
	d.aggregatesAwaitingRecreatedViews = append(d.aggregatesAwaitingRecreatedViews, aggregatesAwaitingRecreatedViews...)
	aggregatesToCreateNow, aggregatesWithViewDeps := splitAggregatesByViewDeps(aggregatesToCreateNow, newViewLookup, buildFunctionLookup(functionsWithViewDeps))
	// SQL-language functions that call an aggregate follow the batch that
	// creates it: callers of the aggregates created here stay here, the rest
	// join the view-dependent or recreated-view batch of their aggregate.
	var callersOfLateAggregates, callersOfRecreatedAggregates []*ir.Function
	functionsCallingAggregates, callersOfLateAggregates = splitFunctionsCallingAggregates(functionsCallingAggregates, append(append([]*ir.Aggregate{}, aggregatesWithViewDeps...), d.aggregatesAwaitingRecreatedViews...))
	callersOfLateAggregates, callersOfRecreatedAggregates = splitFunctionsCallingAggregates(callersOfLateAggregates, d.aggregatesAwaitingRecreatedViews)
	functionsWithViewDeps = append(functionsWithViewDeps, callersOfLateAggregates...)
	d.functionsAwaitingRecreatedViews = append(d.functionsAwaitingRecreatedViews, callersOfRecreatedAggregates...)

	// An aggregate built on a function held for an added column (#624) waits
	// with it in the modify phase, as does a SQL function calling that
	// aggregate, an aggregate built on that caller, and so on down the chain.
	// A chain may cross between the two pools, so both are revisited until
	// neither held partition grows.
	for len(d.functionsAwaitingDeferredViews) > 0 {
		functionsBefore, aggregatesBefore := len(d.functionsAwaitingDeferredViews), len(d.aggregatesAwaitingDeferredViews)
		functionsCallingAggregates, aggregatesToCreateNow, d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews = holdBackRoutineDependents(functionsCallingAggregates, aggregatesToCreateNow, d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews)
		functionsWithViewDeps, aggregatesWithViewDeps, d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews = holdBackRoutineDependents(functionsWithViewDeps, aggregatesWithViewDeps, d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews)
		if len(d.functionsAwaitingDeferredViews) == functionsBefore && len(d.aggregatesAwaitingDeferredViews) == aggregatesBefore {
			break
		}
	}
	// A routine held for an added column that calls one held for a view
	// recreation (an aggregate typed on that view, say) must follow it, so it
	// moves to that later batch with its own dependents.
	d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews, d.functionsAwaitingRecreatedViews, d.aggregatesAwaitingRecreatedViews = holdBackRoutineDependents(d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews, d.functionsAwaitingRecreatedViews, d.aggregatesAwaitingRecreatedViews)

	// Aggregates and their callers may chain (aggregate a -> SQL support
	// function calling a -> aggregate b), so they are scheduled together.
	generateFunctionsAndAggregatesSQL(functionsCallingAggregates, aggregatesToCreateNow, targetSchema, collector)

	// Merge deferred policies from all batches
	allDeferredPolicies := append(append(deferredPolicies1, deferredPolicies2...), deferredPolicies3...)

	// Create policies after functions/procedures to satisfy dependencies
	generateCreatePoliciesSQL(allDeferredPolicies, targetSchema, collector)

	// Create triggers (triggers may depend on functions/procedures)
	// Note: We need to create triggers for ALL tables, not just the original d.addedTables
	generateCreateTriggersFromTables(d.addedTables, targetSchema, collector)

	// Create views, deferring any whose body references a newly-added column on a
	// modified table. Those columns are emitted by generateModifyTablesSQL during
	// the modify phase, so deferred views are created there (issue #414).
	// CREATE MATERIALIZED VIEW also reads the rows. Defer it even when the
	// dependency is indirect, for example through another view or a function.
	viewsToCreateNow := d.addedViews
	deferMaterialized := len(d.dataDiffs) > 0 && slices.ContainsFunc(d.addedViews, func(v *ir.View) bool { return v.Materialized })
	if len(addedColLookup) > 0 || deferMaterialized {
		viewsToCreateNow = nil
		for _, v := range d.addedViews {
			if (deferMaterialized && v.Materialized) || viewReferencesAddedColumn(v, addedColLookup) {
				d.deferredAddedViews = append(d.deferredAddedViews, v)
			} else {
				viewsToCreateNow = append(viewsToCreateNow, v)
			}
		}

		// Transitive closure: also defer any view whose body references a view
		// already in deferredAddedViews. Iterate to fixpoint so chains of any
		// length (V3 -> V2 -> V1 -> added column) move together. Walking
		// viewsToCreateNow in order preserves topological ordering on each pass.
		// Each iteration reads d.deferredAddedViews fresh, so a view appended
		// during this pass is visible to the very next sibling examined — that
		// is what lets a topo-sorted chain drain in a single pass.
		for {
			var stillNow []*ir.View
			added := false
			for _, v := range viewsToCreateNow {
				if viewReferencesAnyDeferredView(v, d.deferredAddedViews) {
					d.deferredAddedViews = append(d.deferredAddedViews, v)
					added = true
				} else {
					stillNow = append(stillNow, v)
				}
			}
			viewsToCreateNow = stillNow
			if !added {
				break
			}
		}
		if deferMaterialized {
			// A regular view moved by the closure can sit between two
			// materialized views that were both deferred on the first pass.
			d.deferredAddedViews = topologicallySortViews(d.deferredAddedViews)
		}
	}
	// If any views were deferred to the modify phase, also defer functions whose
	// view dependency is on those deferred views, and aggregates built on such
	// functions — they must be created after the views exist.
	if len(d.deferredAddedViews) > 0 {
		deferredViewLookup := buildViewLookup(d.deferredAddedViews)
		var movedFunctions []*ir.Function
		functionsWithViewDeps, movedFunctions = splitFunctionsByViewDeps(functionsWithViewDeps, deferredViewLookup)
		d.functionsAwaitingDeferredViews = append(d.functionsAwaitingDeferredViews, movedFunctions...)
		var movedAggregates []*ir.Aggregate
		aggregatesWithViewDeps, movedAggregates = splitAggregatesByViewDeps(aggregatesWithViewDeps, deferredViewLookup, buildFunctionLookup(d.functionsAwaitingDeferredViews))
		d.aggregatesAwaitingDeferredViews = append(d.aggregatesAwaitingDeferredViews, movedAggregates...)
	}

	// A new view that reads a view this migration drops and creates again must
	// wait for it as well: created now, it would either find that view already
	// dropped ahead of the table changes, or hold it and block its RESTRICT drop.
	// The same goes for a new view reading such a waiting view, to any depth (#707).
	var movedDeferredViews bool
	viewsToCreateNow, d.deferredAddedViews, movedDeferredViews = d.holdViewsReadingRecreatedViews(viewsToCreateNow, d.deferredAddedViews)

	// A new view that calls a routine held for a view recreation must wait for
	// that routine too; it is created in the modify phase with that batch (#480).
	// So must a new view that calls a function being dropped and created again:
	// created now, it would bind to the old function and block its drop (#601).
	// The kept callers of a pinned routine, dropped at the start of the
	// migration, wait there too; the batch is sorted again to interleave them
	// with the new views built on them, or that they are built on (#687).
	// A routine typed on, or (SQL body) reading, a view held back this way
	// waits with it, as does a SQL function calling such a routine, and a new
	// view calling any of them waits in turn: repeat until nothing moves (#687).
	// A new view calling a routine held for an added column (#624) waits the
	// same way; the recreated-view batch is emitted after that routine. A held
	// routine that in turn depends on such a view moves to that batch as well.
	// A view held for an added column (#414) that calls such a routine, or
	// reads a view that moves, moves there with it.
	heldRoutines := append(recreatedFunctions(d.modifiedFunctions), d.functionsAwaitingRecreatedViews...)
	heldRoutines = append(heldRoutines, d.functionsAwaitingDeferredViews...)
	rounds := 0
	for {
		rounds++
		heldAggregates := append(append([]*ir.Aggregate{}, d.aggregatesAwaitingRecreatedViews...), d.aggregatesAwaitingDeferredViews...)
		heldRoutineLookup := buildRoutineLookup(heldRoutines, heldAggregates)
		viewsToCreateNow, d.viewsAwaitingRecreatedViews = splitViewsReferencingRoutines(viewsToCreateNow, heldRoutineLookup, d.viewsAwaitingRecreatedViews)
		awaitingBefore := len(d.viewsAwaitingRecreatedViews)
		d.deferredAddedViews, d.viewsAwaitingRecreatedViews = splitViewsReferencingRoutines(d.deferredAddedViews, heldRoutineLookup, d.viewsAwaitingRecreatedViews)
		for moved := true; moved; {
			moved = false
			var still []*ir.View
			for _, v := range d.deferredAddedViews {
				if viewReferencesAnyDeferredView(v, d.viewsAwaitingRecreatedViews) {
					d.viewsAwaitingRecreatedViews = append(d.viewsAwaitingRecreatedViews, v)
					moved = true
				} else {
					still = append(still, v)
				}
			}
			d.deferredAddedViews = still
		}
		movedDeferredViews = movedDeferredViews || len(d.viewsAwaitingRecreatedViews) > awaitingBefore
		awaitingViewLookup := buildViewLookup(d.viewsAwaitingRecreatedViews)
		var movedFunctions []*ir.Function
		functionsWithViewDeps, movedFunctions = splitFunctionsByViewDeps(functionsWithViewDeps, awaitingViewLookup)
		functionsWithViewDeps, movedFunctions = holdBackCallers(functionsWithViewDeps, movedFunctions)
		var movedAggregates []*ir.Aggregate
		aggregatesWithViewDeps, movedAggregates = splitAggregatesByViewDeps(aggregatesWithViewDeps, awaitingViewLookup, buildFunctionLookup(movedFunctions))
		var movedHeldFunctions []*ir.Function
		d.functionsAwaitingDeferredViews, movedHeldFunctions = splitFunctionsByViewDeps(d.functionsAwaitingDeferredViews, awaitingViewLookup)
		var movedHeldAggregates []*ir.Aggregate
		d.aggregatesAwaitingDeferredViews, movedHeldAggregates = splitAggregatesByViewDeps(d.aggregatesAwaitingDeferredViews, awaitingViewLookup, nil)
		d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews, movedHeldFunctions, movedHeldAggregates = holdBackRoutineDependents(d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews, movedHeldFunctions, movedHeldAggregates)
		movedFunctions = append(movedFunctions, movedHeldFunctions...)
		movedAggregates = append(movedAggregates, movedHeldAggregates...)
		if len(movedFunctions) == 0 && len(movedAggregates) == 0 {
			break
		}
		d.functionsAwaitingRecreatedViews = append(d.functionsAwaitingRecreatedViews, movedFunctions...)
		d.aggregatesAwaitingRecreatedViews = append(d.aggregatesAwaitingRecreatedViews, movedAggregates...)
		heldRoutines = append(heldRoutines, movedFunctions...)
	}
	// Views held back in a later round may be read by views held back
	// earlier, and kept callers come unsorted, so order the batch again.
	if rounds > 1 || movedDeferredViews || len(d.viewsAwaitingPinnedRoutines) > 0 {
		d.viewsAwaitingRecreatedViews = topologicallySortViews(d.viewsAwaitingRecreatedViews)
	}

	// Create views, then the functions and aggregates that reference views in
	// their signature or SQL body (issue #300, #580).
	generateViewsAndDependentRoutinesSQL(viewsToCreateNow, functionsWithViewDeps, aggregatesWithViewDeps, targetSchema, collector)

	// Revoke default grants on new tables that the user explicitly didn't include
	// This must happen AFTER tables are created but BEFORE explicit grants
	// See https://github.com/pgplex/pgschema/issues/253
	generateDropPrivilegesSQL(d.revokedDefaultGrantsOnNewTables, targetSchema, collector)

	// Revoke default PUBLIC privileges on the routines and types created in
	// this phase, right after their creation: a new SECURITY DEFINER function
	// must not stay callable by PUBLIC across a non-transactional step (a
	// concurrent index build) that may split the migration here. A revoke
	// on a function that is only created in the modify phase, after a view
	// it depends on is recreated (#480, #687) or dropped and created again
	// there, follows that creation instead.
	lateFunctions := make(map[string]bool)
	for _, functions := range [][]*ir.Function{d.functionsAwaitingRecreatedViews, d.functionsAwaitingDeferredViews, recreatedFunctions(d.modifiedFunctions)} {
		for _, fn := range functions {
			lateFunctions[functionPrivilegeObjectName(fn)] = true
		}
	}
	lateProcedures := make(map[string]bool)
	for _, pd := range d.modifiedProcedures {
		if pd.requiresRecreate() {
			lateProcedures[procedurePrivilegeObjectName(pd.New)] = true
		}
	}
	var revokesNow []*ir.RevokedDefaultPrivilege
	for _, r := range d.addedRevokedDefaultPrivs {
		if (r.ObjectType == ir.PrivilegeObjectTypeFunction && lateFunctions[r.ObjectName]) ||
			(r.ObjectType == ir.PrivilegeObjectTypeProcedure && lateProcedures[r.ObjectName]) {
			d.revokedDefaultPrivsAwaitingRoutines = append(d.revokedDefaultPrivsAwaitingRoutines, r)
		} else {
			revokesNow = append(revokesNow, r)
		}
	}
	generateRevokeDefaultPrivilegesSQL(revokesNow, targetSchema, collector)

	// Note: Explicit privilege creates and modifications are handled in
	// generateModifySQL (after object modifications/recreations) to ensure:
	// 1. DROP+CREATE'd objects (e.g., materialized views) don't wipe out privilege changes
	// 2. REVOKEs from modifications execute before new GRANTs
	// See https://github.com/pgplex/pgschema/issues/324
}

// populatesMaterializedView includes views rebuilt as dependents. Existing
// materialized views left in place keep their normal refresh schedule.
func (d *ddlDiff) populatesMaterializedView() bool {
	for key, view := range d.allNewViews {
		_, recreated := d.recreatedViewLookup[strings.ToLower(key)]
		if view.Materialized && (d.allOldViews[key] == nil || recreated) {
			return true
		}
	}
	return false
}

// generateModifySQL generates ALTER statements
// preDroppedViews contains views that were already dropped in the pre-drop phase
func (d *ddlDiff) generateModifySQL(targetSchema string, collector *diffCollector, preDroppedViews map[string]bool, typeDropsAfterTables []droppedTypeOrFunction) {
	// Modify schemas
	// Note: Schema modification is out of scope for schema-level comparisons

	// Modify domains (enum label additions already ran before the create phase)
	generateModifyDomainsSQL(d.modifiedTypes, targetSchema, collector)

	// Modify sequences
	generateModifySequencesSQL(d.modifiedSequences, targetSchema, collector)

	// Drop foreign keys bound to unique/PK constraints being replaced, so the
	// constraint drops below succeed; they are recreated right after (issue #439)
	generateDropRecreatedFKsSQL(d.fkPreDrops, targetSchema, collector)

	// Keep the column changes that require a backfill with the row statements.
	afterRows, beforeViews := d.splitDataColumnChanges(targetSchema)
	rows := append(d.dataDiffs, afterRows...)
	generateModifyTablesSQL(d.modifiedTables, d.droppedTables, d.fkPreDrops, d.suppressedInlineFKs, targetSchema, collector)

	// A view reading the column blocks ALTER TYPE. Finish a narrowing
	// conversion before recreating dependent views, just like other retypes.
	if beforeViews {
		collector.diffs = append(collector.diffs, rows...)
		rows = nil
	}

	// Columns inheritance descendants drop once every parent has (see inherit.go)
	generateInheritanceChildDropsSQL(d.inheritanceChildEffects, targetSchema, collector)

	// Drop the types held back by generateDropSQL, now that the columns using
	// them have been dropped or changed to another type (issue #710)
	generateDropTypesAndFunctionsSQL(typeDropsAfterTables, nil, targetSchema, collector)

	// Attach OWNED BY for explicitly created sequences whose owning column was
	// created by this migration, either with a new table (create phase) or by
	// ALTER TABLE ... ADD COLUMN just above. The sequence itself was created
	// before the tables so column defaults could reference it.
	for _, seq := range d.deferredSequenceOwners {
		generateSequenceOwnedBySQL(seq, targetSchema, DiffOperationCreate, collector)
	}
	for _, seq := range d.changedSequenceOwners {
		generateSequenceOwnedBySQL(seq, targetSchema, DiffOperationAlter, collector)
	}

	// Attach partitions now that the tables carry what the parent requires
	// (see partition.go). This precedes the deferred foreign keys because some
	// of them reference a key the attached table gains from its parent.
	generateAttachPartitionsSQL(d.modifiedTables, targetSchema, collector)

	// Likewise for tables joining an inheritance parent (see inherit.go)
	generateInheritSQL(d.modifiedTables, targetSchema, collector)

	// (Re)create the dependent foreign keys now that the replacement constraints exist
	generateDeferredConstraintsSQL(d.fkPostAdds, targetSchema, collector)

	// Comments on partitions' copies of inherited constraints, now that every
	// copy exists (see partition.go)
	generatePartitionConstraintCommentsSQL(d.oldTables, d.allNewTables, d.modifiedTables, d.fkPreDrops, d.partitionIndexes, targetSchema, collector)

	// Populate new and recreated materialized views from the final rows.
	if len(rows) > 0 && d.populatesMaterializedView() {
		collector.diffs = append(collector.diffs, rows...)
		rows = nil
	}

	// Create the deferred views and the routines that depend on them.
	generateViewsAndDependentRoutinesSQL(d.deferredAddedViews, d.functionsAwaitingDeferredViews, d.aggregatesAwaitingDeferredViews, targetSchema, collector)

	// Find views that depend on views being recreated (issue #268, #308)
	// Handles both materialized views and regular views with RequiresRecreate
	// Exclude newly added views - they will be created in CREATE phase after recreated views
	dependentViewsCtx := findDependentViewsForRecreatedViews(d.allNewViews, d.modifiedViews, d.addedViews)
	// A dependent that also calls a pinned routine was dropped at the start of
	// the migration and is created again with that routine below, not here (#687).
	dependentViewsCtx.exclude(d.viewsAwaitingPinnedRoutines)

	// Track views recreated as dependencies to avoid duplicate processing
	recreatedViews := make(map[string]bool)

	// Sort modifiedViews to process materialized views with RequiresRecreate first.
	// This ensures dependent views are added to recreatedViews before their own
	// modifications would be processed (and correctly skipped).
	sortModifiedViewsForProcessing(d.modifiedViews)

	// Functions that are dropped and created again while views call them go
	// first: the calling views are dropped, the functions recreated, and the
	// modify-views phase below then creates the views again (#601).
	functionsUnderViews, otherModifiedFunctions := d.splitFunctionsRecreatedUnderViews()
	if len(functionsUnderViews) > 0 {
		lookup := buildRoutineLookup(recreatedFunctions(functionsUnderViews), nil)
		var callingViews []*ir.View
		for _, viewDiff := range d.modifiedViews {
			if viewDiff.RequiresRecreate && referencesNewFunction(viewDiff.Old.Definition, viewDiff.Old.Schema, lookup) {
				callingViews = append(callingViews, viewDiff.Old)
			}
		}
		d.preDropViewsWithDependents(callingViews, targetSchema, collector, preDroppedViews)
		generateModifyFunctionsSQL(functionsUnderViews, targetSchema, collector)
	}

	// A recreated view that a kept view reads only in its live definition is
	// dropped below with the dependents its desired definition has, which
	// misses that view and makes the RESTRICT drop fail. Drop such views here
	// with everything that reads them in the database instead (#707).
	d.preDropViewsWithDependents(d.recreatedViewsWithLiveOnlyReaders(dependentViewsCtx, preDroppedViews), targetSchema, collector, preDroppedViews)

	// Modify views - pass preDroppedViews to skip DROP for already-dropped views.
	// Views replaced in place that read a view created below wait for it (#750).
	modifiedViews, modifiedViewsReadingHeldViews := d.splitModifiedViewsReadingHeldViews()
	generateModifyViewsSQL(modifiedViews, targetSchema, collector, preDroppedViews, dependentViewsCtx, recreatedViews)

	// Create functions deferred from generateCreateSQL because their return/parameter
	// type references a view just recreated above. Emitting them now (rather than in
	// the create phase) keeps the recreated view free of dependents during its
	// RESTRICT drop (issue #480).
	// Aggregates built on those functions, or typed on the recreated view, and
	// new views that call any of these routines, follow in dependency order.
	generateViewsAndDependentRoutinesSQL(d.viewsAwaitingRecreatedViews, d.functionsAwaitingRecreatedViews, d.aggregatesAwaitingRecreatedViews, targetSchema, collector)
	generateModifyViewsSQL(modifiedViewsReadingHeldViews, targetSchema, collector, preDroppedViews, dependentViewsCtx, recreatedViews)

	// Modify functions
	generateModifyFunctionsSQL(otherModifiedFunctions, targetSchema, collector)

	// Modify procedures
	generateModifyProceduresSQL(d.modifiedProcedures, targetSchema, collector)

	// Modify aggregates (DROP + CREATE for definitional changes)
	generateModifyAggregatesSQL(d.modifiedAggregates, targetSchema, collector)

	// Modify default privileges
	generateModifyDefaultPrivilegesSQL(d.modifiedDefaultPrivileges, targetSchema, collector)

	// All explicit privilege operations run AFTER object modifications/recreations
	// to avoid DROP+CREATE'd objects (e.g., materialized views) wiping out privilege changes.
	// Modifications (which contain REVOKEs) run before creates (which contain GRANTs)
	// to prevent table-level REVOKEs from undoing column-level GRANTs.
	// See https://github.com/pgplex/pgschema/issues/324
	// New REVOKE ... FROM PUBLIC on the routines created only in this phase
	// come first (see generateCreateSQL for the rest).
	generateRevokeDefaultPrivilegesSQL(d.revokedDefaultPrivsAwaitingRoutines, targetSchema, collector)
	generateModifyPrivilegesSQL(d.modifiedPrivileges, targetSchema, collector)
	generateModifyColumnPrivilegesSQL(d.modifiedColumnPrivileges, targetSchema, collector)
	generateCreatePrivilegesSQL(d.addedPrivileges, targetSchema, collector)
	generateCreateColumnPrivilegesSQL(d.addedColumnPrivileges, targetSchema, collector)

	collector.diffs = append(collector.diffs, rows...)
}

// generateDropSQL generates DROP statements in reverse dependency order
// preDroppedViews contains views that were already dropped in the pre-drop phase
// generateDropSQL emits the drop phase. It returns the type drops (with the
// functions those types reference) that must wait for the modify phase,
// because a column of a modified table still uses the type until that table's
// ALTER TABLE has run (issue #710).
func (d *ddlDiff) generateDropSQL(targetSchema string, collector *diffCollector, preDroppedViews map[string]bool) []droppedTypeOrFunction {

	// REVOKE privileges BEFORE dropping objects (objects must exist for REVOKE to succeed)
	// Skip REVOKEs on relations already dropped in the pre-drop phase: REVOKE has
	// no IF EXISTS and would fail, and dropping the relation removed its privileges.
	// Relations share a namespace, so matching the bare name is unambiguous.
	preDroppedNames := make(map[string]bool, len(preDroppedViews))
	for key := range preDroppedViews {
		if idx := strings.LastIndex(key, "."); idx >= 0 {
			preDroppedNames[key[idx+1:]] = true
		}
	}
	droppedColumnPrivileges := d.droppedColumnPrivileges
	droppedPrivileges := d.droppedPrivileges
	if len(preDroppedNames) > 0 {
		droppedColumnPrivileges = nil
		for _, cp := range d.droppedColumnPrivileges {
			if !preDroppedNames[cp.TableName] {
				droppedColumnPrivileges = append(droppedColumnPrivileges, cp)
			}
		}
		droppedPrivileges = nil
		for _, p := range d.droppedPrivileges {
			if !preDroppedNames[p.ObjectName] {
				droppedPrivileges = append(droppedPrivileges, p)
			}
		}
	}
	generateRestoreDefaultPrivilegesSQL(d.droppedRevokedDefaultPrivs, targetSchema, collector)
	generateDropColumnPrivilegesSQL(droppedColumnPrivileges, targetSchema, collector)
	generateDropPrivilegesSQL(droppedPrivileges, targetSchema, collector)
	generateDropDefaultPrivilegesSQL(d.droppedDefaultPrivileges, targetSchema, collector)

	// Drop triggers from modified tables and views first (triggers depend on functions)
	generateDropTriggersFromModifiedTables(d.modifiedTables, targetSchema, collector)
	generateDropTriggersFromModifiedViews(d.modifiedViews, targetSchema, collector, preDroppedViews)

	// Drop triggers from tables and views that are themselves being dropped.
	// This must happen before DROP FUNCTION so that trigger→function
	// dependencies are removed first (#505).
	generateDropTriggersFromDroppedTables(d.droppedTables, targetSchema, collector)
	generateDropTriggersFromDroppedViews(d.droppedViews, targetSchema, collector, preDroppedViews)

	// Drop aggregates before functions, since an aggregate depends on its
	// transition/final functions (issue #416).
	generateDropAggregatesSQL(d.droppedAggregates, targetSchema, collector)

	// Drop functions. A function that a dropped type still references (a
	// range's subtype_diff, a domain's CHECK or default) cannot go until the
	// type has, and the type cannot go until the tables using it have, so
	// those functions wait for the end of the drop phase.
	// The old definition of a replaced type (a changed range) is dropped here
	// as well; its new definition is created in the create phase.
	replaced := replacedTypes(d.modifiedTypes)
	droppedTypes := append([]*ir.Type{}, d.droppedTypes...)
	replacedOld := make(map[*ir.Type]*typeDiff, len(replaced))
	for _, diff := range replaced {
		droppedTypes = append(droppedTypes, diff.Old)
		replacedOld[diff.Old] = diff
	}
	functionsToDrop, functionsAfterTypes := holdBackFunctionsOfDroppedTypes(d.droppedFunctions, droppedTypes)
	generateDropFunctionsSQL(functionsToDrop, targetSchema, collector)

	// Drop procedures
	generateDropProceduresSQL(d.droppedProcedures, targetSchema, collector)

	// Drop views - filter out pre-dropped ones to avoid duplicate drops
	viewsToDrop := filterPreDroppedViews(d.droppedViews, preDroppedViews)
	generateDropViewsSQL(viewsToDrop, targetSchema, collector)

	// Detach partitions that leave their parent, before the parent may be
	// dropped and before any partition is created (see partition.go)
	generateDetachPartitionsSQL(d.modifiedTables, targetSchema, collector)

	// Likewise for tables leaving an inheritance parent (see inherit.go)
	generateNoInheritSQL(d.modifiedTables, targetSchema, collector)

	// Drop tables
	generateDropTablesSQL(d.droppedTables, targetSchema, collector)

	// Drop sequences
	generateDropSequencesSQL(d.droppedSequences, targetSchema, collector)

	// Drop the attributes removed from composite types, before a dropped type
	// one of them was the last use of (issue #625)
	generateDropCompositeAttributesSQL(d.modifiedTypes, targetSchema, collector)

	// Drop types, interleaved with the held-back functions in dependency
	// order: a range before its subtype_diff function, that function before
	// the subtype its signature takes, a domain before its CHECK function.
	// A dropped type that a modified table's column still uses waits, along
	// with whatever must be dropped after it, until that table has been
	// altered (issue #710). The old definition of a replaced type cannot
	// wait: its new definition is created in the create phase.
	usedByColumns := typesUsedByAlteredColumns(d.droppedTypes, d.modifiedTables)
	now, held := orderTypeAndFunctionDrops(droppedTypes, functionsAfterTypes, usedByColumns)
	var afterTables []droppedTypeOrFunction
	for _, node := range held {
		if _, ok := replacedOld[node.typeObj]; ok && node.typeObj != nil {
			now = append(now, node)
		} else {
			afterTables = append(afterTables, node)
		}
	}
	generateDropTypesAndFunctionsSQL(now, replacedOld, targetSchema, collector)

	// Drop schemas
	// Note: Schema deletion is out of scope for schema-level comparisons

	return afterTables
}

// generateDropTypesAndFunctionsSQL emits the drops in the given order. The
// old definition of a replaced type is reported against its diff.
func generateDropTypesAndFunctionsSQL(nodes []droppedTypeOrFunction, replacedOld map[*ir.Type]*typeDiff, targetSchema string, collector *diffCollector) {
	for _, node := range nodes {
		if node.function != nil {
			generateDropFunctionsSQL([]*ir.Function{node.function}, targetSchema, collector)
			continue
		}
		var source DiffSource = node.typeObj
		if diff, ok := replacedOld[node.typeObj]; ok {
			source = diff
		}
		generateDropTypeSQL(node.typeObj, source, targetSchema, collector)
	}
}

// typesUsedByAlteredColumns returns the dropped types that a column of a
// modified table uses in the current state: a column the migration drops, or
// one it changes to another type. Such a type can only be dropped once the
// table has been altered.
func typesUsedByAlteredColumns(droppedTypes []*ir.Type, modifiedTables []*tableDiff) map[*ir.Type]bool {
	if len(droppedTypes) == 0 || len(modifiedTables) == 0 {
		return nil
	}
	byKey := make(map[string]*ir.Type, len(droppedTypes))
	for _, t := range droppedTypes {
		byKey[typeGraphKey(t.Schema, t.Name)] = t
		// A column typed as a range's multirange depends on the range.
		if t.Kind == ir.TypeKindRange && t.MultirangeTypeName != "" {
			if key := extractTypeName(t.MultirangeTypeName, t.Schema); key != "" {
				byKey[key] = t
			}
		}
	}
	used := make(map[*ir.Type]bool)
	mark := func(table *ir.Table, column *ir.Column) {
		if t, ok := byKey[extractTypeName(column.DataType, table.Schema)]; ok {
			used[t] = true
		}
	}
	for _, td := range modifiedTables {
		for _, column := range td.DroppedColumns {
			mark(td.Table, column)
		}
		for _, columnDiff := range td.ModifiedColumns {
			mark(td.Table, columnDiff.Old)
		}
	}
	return used
}

// filterPreDroppedViews returns views that haven't been pre-dropped
func filterPreDroppedViews(views []*ir.View, preDropped map[string]bool) []*ir.View {
	if len(preDropped) == 0 {
		return views
	}

	filtered := make([]*ir.View, 0, len(views))
	for _, view := range views {
		key := view.Schema + "." + view.Name
		if !preDropped[key] {
			filtered = append(filtered, view)
		}
	}
	return filtered
}

// collectRecreatedColumns indexes the columns re-created by this migration
// (see tableDiff.RecreatedColumns) by their schema.table key. (#591)
func collectRecreatedColumns(modifiedTables []*tableDiff) map[string]map[string]bool {
	byTable := make(map[string]map[string]bool)
	for _, td := range modifiedTables {
		if len(td.RecreatedColumns) > 0 {
			byTable[td.Table.Schema+"."+td.Table.Name] = td.RecreatedColumns
		}
	}
	return byTable
}

// viewDependsOnRecreatedColumn reports whether a view reads a column that this
// migration re-creates or alters the type of (#707), in which case the view must be dropped before the
// column and created again afterwards. The column check is a textual match on
// the view definition, so a same-named column of another table the view also
// reads can cause a redundant recreation. (#591)
func viewDependsOnRecreatedColumn(view *ir.View, modifiedTables []*tableDiff) bool {
	for _, td := range modifiedTables {
		if len(td.RecreatedColumns) == 0 && len(td.TypeChangedColumns) == 0 {
			continue
		}
		if !viewDependsOnTable(view, td.Table.Schema, td.Table.Name) {
			continue
		}
		if exprReferencesAnyColumn(view.Definition, td.RecreatedColumns) || exprReferencesAnyColumn(view.Definition, td.TypeChangedColumns) {
			return true
		}
	}
	return false
}

// recreatedFunctions returns the desired state of the modified functions that
// are applied as DROP FUNCTION + CREATE FUNCTION (see functionRequiresRecreate).
func recreatedFunctions(modifiedFunctions []*functionDiff) []*ir.Function {
	var functions []*ir.Function
	for _, fd := range modifiedFunctions {
		if functionRequiresRecreate(fd.Old, fd.New) {
			functions = append(functions, fd.New)
		}
	}
	return functions
}

// splitFunctionsRecreatedUnderViews separates the modified functions that are
// dropped and created again while a view calls them: a live view (which the
// diff marks RequiresRecreate), a modified view whose desired definition
// starts calling them, or a view this migration adds. The match is by function
// name, so an overload of a recreated function counts as well and costs a
// redundant view recreation. (#601)
func (d *ddlDiff) splitFunctionsRecreatedUnderViews() (underViews, others []*functionDiff) {
	for _, fd := range d.modifiedFunctions {
		if functionRequiresRecreate(fd.Old, fd.New) && d.viewCallsFunction(fd.New) {
			underViews = append(underViews, fd)
		} else {
			others = append(others, fd)
		}
	}
	return underViews, others
}

// viewCallsFunction reports whether a recreated, modified, added or awaiting
// view calls fn. A modified view that only calls fn in its desired definition
// counts: if it were modified first, it would bind to the old function and
// block its drop.
func (d *ddlDiff) viewCallsFunction(fn *ir.Function) bool {
	lookup := buildRoutineLookup([]*ir.Function{fn}, nil)
	for _, viewDiff := range d.modifiedViews {
		if viewDiff.RequiresRecreate && referencesNewFunction(viewDiff.Old.Definition, viewDiff.Old.Schema, lookup) {
			return true
		}
		if referencesNewFunction(viewDiff.New.Definition, viewDiff.New.Schema, lookup) {
			return true
		}
	}
	for _, view := range d.addedViews {
		if referencesNewFunction(view.Definition, view.Schema, lookup) {
			return true
		}
	}
	// A kept caller of a pinned routine is created again from its desired
	// definition after this function's recreation (#687).
	for _, view := range d.viewsAwaitingRecreatedViews {
		if referencesNewFunction(view.Definition, view.Schema, lookup) {
			return true
		}
	}
	return false
}

// collectRecreatedViewKeys returns the schema.name keys of every view the
// migration drops and creates again: views marked RequiresRecreate and the
// views that transitively depend on them (see generateModifyViewsSQL).
//
// A kept view whose live definition reads such a view, but whose desired one
// does not, is dropped ahead of it all the same (see viewsToDropAhead). It is
// marked RequiresRecreate here so the modify-views phase creates it again,
// and the views that depend on it then count too (#707).
func collectRecreatedViewKeys(allNewViews, allOldViews map[string]*ir.View, modifiedViews []*viewDiff, addedViews []*ir.View) map[string]bool {
	keys := make(map[string]bool)
	for _, vd := range modifiedViews {
		if vd.RequiresRecreate {
			keys[vd.New.Schema+"."+vd.New.Name] = true
		}
	}
	if len(keys) == 0 {
		return keys
	}
	modifiedByKey := make(map[string]*viewDiff, len(modifiedViews))
	for _, vd := range modifiedViews {
		modifiedByKey[vd.New.Schema+"."+vd.New.Name] = vd
	}
	oldViewKeys := sortedKeys(allOldViews)
	for changed := true; changed; {
		changed = false
		ctx := findDependentViewsForRecreatedViews(allNewViews, modifiedViews, addedViews)
		for _, dependents := range ctx.dependents {
			for _, view := range dependents {
				keys[view.Schema+"."+view.Name] = true
			}
		}
		for _, key := range oldViewKeys {
			vd := modifiedByKey[key]
			if keys[key] || vd == nil {
				continue
			}
			for recreatedKey := range keys {
				recreated := allOldViews[recreatedKey]
				if recreated != nil && (viewDependsOnView(vd.Old, recreated.Name) ||
					viewDependsOnView(vd.Old, recreated.Schema+"."+recreated.Name)) {
					vd.RequiresRecreate = true
					keys[key] = true
					changed = true
					break
				}
			}
		}
	}
	return keys
}

// recreatedViewsWithLiveOnlyReaders returns the old definitions of the views
// marked RequiresRecreate, and not dropped yet, that a kept view not dropped
// yet reads in its live definition without being among their dependents in
// dependentViewsCtx.
func (d *ddlDiff) recreatedViewsWithLiveOnlyReaders(dependentViewsCtx *dependentViewsContext, preDropped map[string]bool) []*ir.View {
	var roots []*ir.View
	oldViewKeys := sortedKeys(d.allOldViews)
	for _, vd := range d.modifiedViews {
		rootKey := vd.Old.Schema + "." + vd.Old.Name
		if !vd.RequiresRecreate || preDropped[rootKey] {
			continue
		}
		dependents := make(map[string]bool)
		for _, view := range dependentViewsCtx.GetDependents(vd.New.Schema + "." + vd.New.Name) {
			dependents[view.Schema+"."+view.Name] = true
		}
		for _, key := range oldViewKeys {
			if key == rootKey || dependents[key] || preDropped[key] || d.allNewViews[key] == nil {
				continue
			}
			reader := d.allOldViews[key]
			if viewDependsOnView(reader, vd.Old.Name) || viewDependsOnView(reader, rootKey) {
				roots = append(roots, vd.Old)
				break
			}
		}
	}
	return roots
}

// splitModifiedViewsReadingHeldViews separates the modified views replaced in
// place (CREATE OR REPLACE) whose new definition reads a view in
// viewsAwaitingRecreatedViews, directly or through another such view. Those
// views are created after the modify-views phase, so their readers can only
// be replaced after that (#750).
func (d *ddlDiff) splitModifiedViewsReadingHeldViews() (now, afterHeld []*viewDiff) {
	sources := slices.Clone(d.viewsAwaitingRecreatedViews)
	held := make(map[*viewDiff]bool)
	for changed := len(sources) > 0; changed; {
		changed = false
		for _, vd := range d.modifiedViews {
			if !held[vd] && !vd.RequiresRecreate && viewReferencesAnyDeferredView(vd.New, sources) {
				held[vd] = true
				sources = append(sources, vd.New)
				changed = true
			}
		}
	}
	// Both halves keep the order of modifiedViews.
	for _, vd := range d.modifiedViews {
		if held[vd] {
			afterHeld = append(afterHeld, vd)
		} else {
			now = append(now, vd)
		}
	}
	return now, afterHeld
}

// holdViewsReadingRecreatedViews moves the new views that read a view this
// migration drops and creates again, directly or through another moved view,
// from now and deferred to viewsAwaitingRecreatedViews, which the modify phase
// creates after the recreations (#707). It reports whether any view moved.
func (d *ddlDiff) holdViewsReadingRecreatedViews(now, deferred []*ir.View) (stillNow, stillDeferred []*ir.View, moved bool) {
	if len(d.recreatedViewLookup) == 0 {
		return now, deferred, false
	}
	var sources []*ir.View
	for _, key := range sortedKeys(d.allNewViews) {
		view := d.allNewViews[key]
		if _, recreated := d.recreatedViewLookup[strings.ToLower(view.Schema+"."+view.Name)]; recreated {
			sources = append(sources, view)
		}
	}
	sources = append(sources, d.viewsAwaitingRecreatedViews...)
	stillNow, stillDeferred = now, deferred
	for changed := true; changed; {
		changed = false
		hold := func(views []*ir.View) []*ir.View {
			var keep []*ir.View
			for _, v := range views {
				if viewReferencesAnyDeferredView(v, sources) {
					d.viewsAwaitingRecreatedViews = append(d.viewsAwaitingRecreatedViews, v)
					sources = append(sources, v)
					changed, moved = true, true
				} else {
					keep = append(keep, v)
				}
			}
			return keep
		}
		stillNow = hold(stillNow)
		stillDeferred = hold(stillDeferred)
	}
	return stillNow, stillDeferred, moved
}

// columnPrivilegeTouchesColumns reports whether a column grant covers any of
// the given columns.
func columnPrivilegeTouchesColumns(cp *ir.ColumnPrivilege, columns map[string]bool) bool {
	if len(columns) == 0 {
		return false
	}
	for _, name := range cp.Columns {
		if columns[name] {
			return true
		}
	}
	return false
}

// getTableNameWithSchema returns the table name with schema qualification only when necessary
// If the table schema is different from the target schema, it returns "schema.table"
// If they are the same, it returns just "table"
func getTableNameWithSchema(tableSchema, tableName, targetSchema string) string {
	return getTableNameWithSchemaMode(tableSchema, tableName, targetSchema, false)
}

// getTableNameWithSchemaMode is like getTableNameWithSchema, but when qualifySchema
// is true the schema qualifier is always emitted — even for tables in the target schema.
func getTableNameWithSchemaMode(tableSchema, tableName, targetSchema string, qualifySchema bool) string {
	quotedTable := ir.QuoteIdentifier(tableName)
	if qualifySchema || tableSchema != targetSchema {
		quotedSchema := ir.QuoteIdentifier(tableSchema)
		return fmt.Sprintf("%s.%s", quotedSchema, quotedTable)
	}
	return quotedTable
}

// qualifyEntityName returns the properly qualified entity name based on target schema
// If entity is in target schema, returns just the name, otherwise returns schema.name
func qualifyEntityName(entitySchema, entityName, targetSchema string) string {
	return qualifyEntityNameMode(entitySchema, entityName, targetSchema, false)
}

// qualifyEntityNameMode is like qualifyEntityName, but when qualifySchema is true the
// schema qualifier is always emitted — even for entities in the target schema.
func qualifyEntityNameMode(entitySchema, entityName, targetSchema string, qualifySchema bool) string {
	quotedName := ir.QuoteIdentifier(entityName)
	if !qualifySchema && entitySchema == targetSchema {
		return quotedName
	}
	quotedSchema := ir.QuoteIdentifier(entitySchema)
	return fmt.Sprintf("%s.%s", quotedSchema, quotedName)
}

// qualifyColumnCommentTable returns the table name for use in COMMENT ON COLUMN
// statements. Like qualifyEntityNameMode, it omits the schema when the table is
// in the target schema — unless the table name itself matches the target schema,
// which would cause stripSchemaQualifications to strip the table qualifier.
func qualifyColumnCommentTable(tableSchema, tableName, targetSchema string, qualifySchema bool) string {
	if !qualifySchema && tableSchema == targetSchema && strings.EqualFold(tableName, targetSchema) {
		return fmt.Sprintf("%s.%s", ir.QuoteIdentifier(tableSchema), ir.QuoteIdentifier(tableName))
	}
	return qualifyEntityNameMode(tableSchema, tableName, targetSchema, qualifySchema)
}

// quoteString properly quotes a string for SQL, handling single quotes
func quoteString(s string) string {
	// Escape single quotes by doubling them
	escaped := strings.ReplaceAll(s, "'", "''")
	return fmt.Sprintf("'%s'", escaped)
}

// sortModifiedTables sorts modified tables alphabetically by schema then name
func sortModifiedTables(tables []*tableDiff) {
	sort.Slice(tables, func(i, j int) bool {
		// First sort by schema, then by table name
		if tables[i].Table.Schema != tables[j].Table.Schema {
			return tables[i].Table.Schema < tables[j].Table.Schema
		}
		return tables[i].Table.Name < tables[j].Table.Name
	})
}

// sortTableObjects sorts the objects within each table diff for consistent ordering
func sortTableObjects(tables []*tableDiff) {
	for _, tableDiff := range tables {
		// Sort dropped constraints
		sort.Slice(tableDiff.DroppedConstraints, func(i, j int) bool {
			return tableDiff.DroppedConstraints[i].Name < tableDiff.DroppedConstraints[j].Name
		})

		// Sort added constraints by type (PK, UNIQUE, FK, CHECK, EXCLUDE) then by name.
		// Type ordering ensures UNIQUE constraints exist before FKs that reference them
		// — even within a single ALTER TABLE block PostgreSQL processes statements in
		// order, so UNIQUE must come before FK. (#532)
		sort.Slice(tableDiff.AddedConstraints, func(i, j int) bool {
			oi, oj := constraintTypeOrder(tableDiff.AddedConstraints[i]), constraintTypeOrder(tableDiff.AddedConstraints[j])
			if oi != oj {
				return oi < oj
			}
			return tableDiff.AddedConstraints[i].Name < tableDiff.AddedConstraints[j].Name
		})

		// Sort modified constraints by type then by name
		sort.Slice(tableDiff.ModifiedConstraints, func(i, j int) bool {
			oi, oj := constraintTypeOrder(tableDiff.ModifiedConstraints[i].New), constraintTypeOrder(tableDiff.ModifiedConstraints[j].New)
			if oi != oj {
				return oi < oj
			}
			return tableDiff.ModifiedConstraints[i].New.Name < tableDiff.ModifiedConstraints[j].New.Name
		})
		sort.Slice(tableDiff.ConstraintCommentChanges, func(i, j int) bool {
			return tableDiff.ConstraintCommentChanges[i].New.Name < tableDiff.ConstraintCommentChanges[j].New.Name
		})

		// Sort dropped policies
		sort.Slice(tableDiff.DroppedPolicies, func(i, j int) bool {
			return tableDiff.DroppedPolicies[i].Name < tableDiff.DroppedPolicies[j].Name
		})

		// Sort added policies
		sort.Slice(tableDiff.AddedPolicies, func(i, j int) bool {
			return tableDiff.AddedPolicies[i].Name < tableDiff.AddedPolicies[j].Name
		})

		// Sort modified policies
		sort.Slice(tableDiff.ModifiedPolicies, func(i, j int) bool {
			return tableDiff.ModifiedPolicies[i].New.Name < tableDiff.ModifiedPolicies[j].New.Name
		})

		// Sort dropped triggers
		sort.Slice(tableDiff.DroppedTriggers, func(i, j int) bool {
			return tableDiff.DroppedTriggers[i].Name < tableDiff.DroppedTriggers[j].Name
		})

		// Sort added triggers
		sort.Slice(tableDiff.AddedTriggers, func(i, j int) bool {
			return tableDiff.AddedTriggers[i].Name < tableDiff.AddedTriggers[j].Name
		})

		// Sort modified triggers
		sort.Slice(tableDiff.ModifiedTriggers, func(i, j int) bool {
			return tableDiff.ModifiedTriggers[i].New.Name < tableDiff.ModifiedTriggers[j].New.Name
		})

		// Sort dropped indexes
		sort.Slice(tableDiff.DroppedIndexes, func(i, j int) bool {
			return tableDiff.DroppedIndexes[i].Name < tableDiff.DroppedIndexes[j].Name
		})

		// Sort added indexes
		sort.Slice(tableDiff.AddedIndexes, func(i, j int) bool {
			return tableDiff.AddedIndexes[i].Name < tableDiff.AddedIndexes[j].Name
		})

		// Sort modified indexes
		sort.Slice(tableDiff.ModifiedIndexes, func(i, j int) bool {
			return tableDiff.ModifiedIndexes[i].New.Name < tableDiff.ModifiedIndexes[j].New.Name
		})

		// Sort columns by position for consistent ordering
		sort.Slice(tableDiff.DroppedColumns, func(i, j int) bool {
			return tableDiff.DroppedColumns[i].Position < tableDiff.DroppedColumns[j].Position
		})

		sort.Slice(tableDiff.AddedColumns, func(i, j int) bool {
			return tableDiff.AddedColumns[i].Position < tableDiff.AddedColumns[j].Position
		})

		sort.Slice(tableDiff.ModifiedColumns, func(i, j int) bool {
			return tableDiff.ModifiedColumns[i].New.Position < tableDiff.ModifiedColumns[j].New.Position
		})
	}
}

// sortedKeys returns sorted keys from a map[string]T
func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// isSerialSequence reports whether seq is the implicit sequence behind a
// SERIAL column in tables, i.e. it is created and dropped together with that
// column rather than by explicit CREATE/DROP SEQUENCE statements.
func isSerialSequence(tables map[string]*ir.Table, seq *ir.Sequence) bool {
	if seq.OwnedByTable == "" || seq.OwnedByColumn == "" {
		return false
	}
	table, exists := tables[seq.Schema+"."+seq.OwnedByTable]
	if !exists {
		return false
	}
	for _, col := range table.Columns {
		if col.Name == seq.OwnedByColumn {
			return col.IsSerial
		}
	}
	return false
}

// downgradeCollidingSerialColumns rewrites newly added SERIAL columns (via
// CREATE TABLE or ALTER TABLE ADD COLUMN) whose implicit sequence name is
// already taken by a sequence from the old state. PostgreSQL's SERIAL
// shorthand always issues its own CREATE SEQUENCE for the deterministic
// <table>_<column>_seq name, which fails with "relation already exists" in
// that case, even though the sequence is meant to be adopted rather than
// recreated. The column is rendered with its underlying type and an
// explicit DEFAULT nextval(...) instead; ownership is attached separately
// by the modified-sequence pass. The name is derived the same way
// regardless of how many sequences the column owns (PostgreSQL allows more
// than one), rather than by looking one up among them.
func downgradeCollidingSerialColumns(diff *ddlDiff, oldSequences map[string]*ir.Sequence) {
	collides := func(schema, table, column string) bool {
		_, exists := oldSequences[schema+"."+ir.SerialSequenceName(table, column)]
		return exists
	}

	downgrade := func(column *ir.Column) *ir.Column {
		downgraded := *column
		downgraded.IsSerial = false
		return &downgraded
	}

	for i, table := range diff.addedTables {
		var cloned bool
		for j, column := range table.Columns {
			if !column.IsSerial || !collides(table.Schema, table.Name, column.Name) {
				continue
			}
			if !cloned {
				clone := *table
				clone.Columns = append([]*ir.Column{}, table.Columns...)
				table = &clone
				diff.addedTables[i] = table
				cloned = true
			}
			table.Columns[j] = downgrade(column)
		}
	}

	for _, td := range diff.modifiedTables {
		for i, column := range td.AddedColumns {
			if column.IsSerial && collides(td.Table.Schema, td.Table.Name, column.Name) {
				td.AddedColumns[i] = downgrade(column)
			}
		}
	}
}

// columnExistsInTables checks if a column exists in the given tables map
func columnExistsInTables(tables map[string]*ir.Table, schema, tableName, columnName string) bool {
	tableKey := schema + "." + tableName
	if table, exists := tables[tableKey]; exists {
		for _, col := range table.Columns {
			if col.Name == columnName {
				return true
			}
		}
	}
	return false
}

// buildSchemaNameLookup builds a case-insensitive lookup map from schema/name pairs.
// Keys include both unqualified (name only) and schema-qualified identifiers.
func buildSchemaNameLookup(names []struct{ schema, name string }) map[string]struct{} {
	if len(names) == 0 {
		return nil
	}

	lookup := make(map[string]struct{}, len(names)*2)
	for _, n := range names {
		name := strings.ToLower(n.name)
		if name == "" {
			continue
		}
		lookup[name] = struct{}{}

		if n.schema != "" {
			lookup[strings.ToLower(n.schema)+"."+name] = struct{}{}
		}
	}
	return lookup
}

// buildFunctionLookup returns lookup keys for newly added functions. Unlike
// buildSchemaNameLookup, this is not purely case-insensitive: PostgreSQL only
// folds unquoted identifiers to lowercase, so a name that requires quoting
// (mixed case, reserved word, special characters) keeps its exact case here,
// matching functionLookupKeyPart used when normalizing scanned expressions.
func buildFunctionLookup(functions []*ir.Function) map[string]struct{} {
	return buildRoutineLookup(functions, nil)
}

// buildRoutineLookup returns lookup keys for newly added functions and
// aggregates, which share call syntax, for use with referencesNewFunction.
// Case folding follows the rules described on buildFunctionLookup.
func buildRoutineLookup(functions []*ir.Function, aggregates []*ir.Aggregate) map[string]struct{} {
	if len(functions) == 0 && len(aggregates) == 0 {
		return nil
	}

	lookup := make(map[string]struct{}, 2*(len(functions)+len(aggregates)))
	add := func(schema, name string) {
		key := functionLookupKeyPart(name)
		if key == "" {
			return
		}
		lookup[key] = struct{}{}
		if schema != "" {
			lookup[functionGraphKey(schema, name)] = struct{}{}
		}
	}
	for _, fn := range functions {
		add(fn.Schema, fn.Name)
		// Identity keys, for references that name a signature rather than a
		// call (a range's subtype_diff takes two arguments of the subtype).
		add(fn.Schema, fn.Name+"("+fn.GetArguments()+")")
	}
	for _, agg := range aggregates {
		add(agg.Schema, agg.Name)
	}
	return lookup
}

// functionGraphKey builds the lookup key for a schema-qualified function
// name, case-folding each part via functionLookupKeyPart and joining with a
// NUL byte, which cannot appear in a PostgreSQL identifier. This ensures
// distinct (schema, name) pairs never collide even when a name legally
// contains a '.' (e.g. schema `a.b` function `c` vs schema `a` function
// `b.c`, which a plain "."-joined string would flatten to the same key).
// Same pattern as typeGraphKey in topological.go.
func functionGraphKey(schema, name string) string {
	return functionLookupKeyPart(schema) + "\x00" + functionLookupKeyPart(name)
}

// functionLookupKeyPart normalizes a single schema or function name segment
// for lookup. PostgreSQL folds an unquoted identifier to lowercase, so a name
// that doesn't require quoting is safely case-folded here; a name that does
// require quoting is kept as-is since it can only ever be referenced quoted,
// with its exact case intact.
func functionLookupKeyPart(name string) string {
	if ir.NeedsQuoting(name) {
		return name
	}
	return strings.ToLower(name)
}

// buildViewLookup returns case-insensitive lookup keys for newly added views.
func buildViewLookup(views []*ir.View) map[string]struct{} {
	names := make([]struct{ schema, name string }, len(views))
	for i, v := range views {
		names[i] = struct{ schema, name string }{v.Schema, v.Name}
	}
	return buildSchemaNameLookup(names)
}

// buildViewKeyLookup returns case-insensitive lookup keys (see
// buildSchemaNameLookup) for the views whose schema.name keys are given,
// resolved through the view map.
func buildViewKeyLookup(keys map[string]bool, views map[string]*ir.View) map[string]struct{} {
	var names []struct{ schema, name string }
	for key := range keys {
		if view := views[key]; view != nil {
			names = append(names, struct{ schema, name string }{view.Schema, view.Name})
		}
	}
	return buildSchemaNameLookup(names)
}

// functionReferencesNewView determines if a function references any newly added views
// in its return type or parameter types. This handles cases where functions use
// view composite types (e.g., RETURNS SETOF view_name or parameter of view_name type).
func functionReferencesNewView(fn *ir.Function, newViews map[string]struct{}) bool {
	if functionSignatureReferencesRelation(fn, newViews) {
		return true
	}
	// A SQL-language body is resolved against the catalog when the function is
	// created, so querying a new view is a creation-time dependency. Other
	// languages (plpgsql) resolve relations at run time; treating their body
	// mentions as dependencies would push trigger functions past the triggers
	// that reference them, since triggers are created before views (#580).
	if fn == nil || !strings.EqualFold(fn.Language, "sql") || fn.Definition == "" {
		return false
	}
	return bodyReferencesRelation(fn.Definition, newViews)
}

// bodyReferencesRelation reports whether a function body references a relation
// in the lookup in relation position (see relationReferences).
func bodyReferencesRelation(body string, relations map[string]struct{}) bool {
	for _, name := range relationReferences(body) {
		if _, ok := relations[normalizeRelationReference(name)]; ok {
			return true
		}
	}
	return false
}

// aggregateReferencesNewView reports whether an aggregate's argument, state,
// moving-state, or return type is a new view's row type. Such an aggregate must
// be created after the view (#580).
func aggregateReferencesNewView(agg *ir.Aggregate, newViews map[string]struct{}) bool {
	if agg == nil || len(newViews) == 0 {
		return false
	}
	candidates := append([]string{agg.StateType, agg.MStateType, agg.ReturnType}, aggregateArgumentTypes(agg.Arguments)...)
	for _, typ := range candidates {
		if typeMatchesLookup(extractBaseTypeName(typ), agg.Schema, newViews) {
			return true
		}
	}
	return false
}

// aggregateUsesFunction reports whether any of the aggregate's support functions
// (transition, final, combine, serial/deserial, and their moving-aggregate
// variants) is in a lookup built by buildFunctionLookup.
func aggregateUsesFunction(agg *ir.Aggregate, functions map[string]struct{}) bool {
	if agg == nil || len(functions) == 0 {
		return false
	}
	for _, name := range []string{
		agg.TransitionFunction, agg.FinalFunction, agg.CombineFunction,
		agg.SerialFunction, agg.DeserialFunction,
		agg.MTransitionFunction, agg.MInvTransitionFunction, agg.MFinalFunction,
	} {
		if name == "" {
			continue
		}
		identifier := normalizeFunctionIdentifier(name)
		if _, ok := functions[identifier]; ok {
			return true
		}
		if !strings.Contains(identifier, "\x00") && agg.Schema != "" {
			if _, ok := functions[functionGraphKey(agg.Schema, identifier)]; ok {
				return true
			}
		}
	}
	return false
}

// splitFunctionsByViewDeps partitions functions into those that can be created
// now and those whose signature or SQL body references a view in the lookup.
// Order within each partition is preserved.
func splitFunctionsByViewDeps(functions []*ir.Function, views map[string]struct{}) (now, later []*ir.Function) {
	if len(views) == 0 {
		return functions, nil
	}
	for _, fn := range functions {
		if functionReferencesNewView(fn, views) {
			later = append(later, fn)
		} else {
			now = append(now, fn)
		}
	}
	return now, later
}

// splitFunctionsCallingAggregates partitions functions into those that can be
// created before the given aggregates and those whose SQL-language body calls
// one of them, directly or through another such function. PostgreSQL resolves
// a SQL body at creation, so the caller must follow the aggregate. Other
// languages resolve calls at run time and are never held back. Order within
// each partition is preserved.
func splitFunctionsCallingAggregates(functions []*ir.Function, aggregates []*ir.Aggregate) (now, later []*ir.Function) {
	if len(aggregates) == 0 {
		return functions, nil
	}
	calls := func(fn *ir.Function, routines map[string]struct{}) bool {
		return strings.EqualFold(fn.Language, "sql") && referencesNewFunction(fn.Definition, fn.Schema, routines)
	}
	aggregateLookup := buildRoutineLookup(nil, aggregates)
	for _, fn := range functions {
		if calls(fn, aggregateLookup) {
			later = append(later, fn)
		} else {
			now = append(now, fn)
		}
	}
	// Transitive closure: a function that calls a held-back function waits too.
	return holdBackCallers(now, later)
}

// holdBackCallersAcrossBatches applies holdBackCallers to three consecutive function
// batches until none changes. A single round is not enough: a function that joins a
// later batch in one step can strand a caller that an earlier step already examined.
// functionsNeededEarly returns the functions of pool that a new table's
// default or CHECK, or a deferred domain, needs before it is created, along
// with the functions those call (a SQL function is validated against its
// callees at creation). A hold-back that would move one of them to a later
// batch must leave it where it is.
func functionsNeededEarly(pool []*ir.Function, addedTables []*ir.Table, domains []*ir.Type) map[*ir.Function]bool {
	needed := make(map[*ir.Function]bool)
	for _, fn := range pool {
		lookup := buildFunctionLookup([]*ir.Function{fn})
		for _, table := range addedTables {
			if tableReferencesNewFunction(table, lookup) {
				needed[fn] = true
				break
			}
		}
		for _, domain := range domains {
			if !needed[fn] && typeReferencesNewFunction(domain, lookup) {
				needed[fn] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for fn := range needed {
			if !strings.EqualFold(fn.Language, "sql") {
				continue
			}
			for _, callee := range pool {
				if !needed[callee] && referencesNewFunction(fn.Definition, fn.Schema, buildFunctionLookup([]*ir.Function{callee})) {
					needed[callee] = true
					changed = true
				}
			}
		}
	}
	return needed
}

// holdBackKeyDependentFunctions moves a function that references a table of a
// hierarchy with postponed keys (issue #653) to the function batch after the
// table batch in which that hierarchy completes. Whether the body depends on
// the key (ON CONFLICT ON CONSTRAINT, GROUP BY functional dependency) is not
// known, so every such function moves unless a table default or CHECK, or a
// domain created earlier, needs it: then the parent -> function -> partition
// chain keeps its order. batches maps table keys to their creation batch;
// first, second and third are the function batches created after table
// batches 0, 1 and 2.
func holdBackKeyDependentFunctions(plan *partitionIndexCreationPlan, batches map[string]int, addedTables []*ir.Table, domains []*ir.Type, first, second, third []*ir.Function) ([]*ir.Function, []*ir.Function, []*ir.Function) {
	if plan == nil || len(plan.roots) == 0 {
		return first, second, third
	}
	completion, lookups := hierarchyCompletion(plan, batches, addedTables)
	pool := append(append(append([]*ir.Function{}, first...), second...), third...)
	needed := functionsNeededEarly(pool, addedTables, domains)
	var result [3][]*ir.Function
	for batch, fns := range [][]*ir.Function{first, second, third} {
		for _, fn := range fns {
			target := batch
			for root, lookup := range lookups {
				if completion[root] > target && functionReferencesNewTable(fn, lookup) {
					target = completion[root]
				}
			}
			if target != batch && needed[fn] {
				target = batch
			}
			result[target] = append(result[target], fn)
		}
	}
	return result[0], result[1], result[2]
}

// hierarchyCompletion returns, per hierarchy root with postponed keys, the
// table batch in which its last partition is created, and a relation lookup
// of its tables in the form bodyReferencesRelation expects.
func hierarchyCompletion(plan *partitionIndexCreationPlan, batches map[string]int, addedTables []*ir.Table) (map[string]int, map[string]map[string]struct{}) {
	completion := make(map[string]int)
	lookups := make(map[string]map[string]struct{})
	for _, table := range addedTables {
		root := plan.hierarchyRoot(table)
		if root == "" {
			continue
		}
		key := table.Schema + "." + table.Name
		if batches[key] > completion[root] {
			completion[root] = batches[key]
		}
		if lookups[root] == nil {
			lookups[root] = make(map[string]struct{})
		}
		lookups[root][strings.ToLower(key)] = struct{}{}
		lookups[root][strings.ToLower(table.Name)] = struct{}{}
	}
	return completion, lookups
}

// holdBackKeyDependentProcedures is the procedure counterpart of
// holdBackKeyDependentFunctions. A SQL-standard procedure body is validated
// at creation, so one referencing a hierarchy that completes in a later
// table batch is created after that batch. Nothing created earlier can
// depend on a procedure, so none is needed earlier.
func holdBackKeyDependentProcedures(plan *partitionIndexCreationPlan, batches map[string]int, addedTables []*ir.Table, procedures []*ir.Procedure) ([]*ir.Procedure, []*ir.Procedure, []*ir.Procedure) {
	if plan == nil || len(plan.roots) == 0 {
		return procedures, nil, nil
	}
	completion, lookups := hierarchyCompletion(plan, batches, addedTables)
	var result [3][]*ir.Procedure
	for _, procedure := range procedures {
		target := 0
		for root, lookup := range lookups {
			if completion[root] > target && bodyReferencesRelation(procedure.Definition, lookup) {
				target = completion[root]
			}
		}
		result[target] = append(result[target], procedure)
	}
	return result[0], result[1], result[2]
}

func holdBackCallersAcrossBatches(first, second, third []*ir.Function) ([]*ir.Function, []*ir.Function, []*ir.Function) {
	ordered := holdBackCallersAcrossOrderedBatches(first, second, third)
	return ordered[0], ordered[1], ordered[2]
}

// holdBackCallersAcrossOrderedBatches moves a SQL function calling one of a
// later batch to that batch, for batches created in the given order, until
// no batch changes.
func holdBackCallersAcrossOrderedBatches(batches ...[]*ir.Function) [][]*ir.Function {
	for {
		changed := false
		for later := len(batches) - 1; later > 0; later-- {
			for earlier := 0; earlier < later; earlier++ {
				before := len(batches[later])
				batches[earlier], batches[later] = holdBackCallers(batches[earlier], batches[later])
				if len(batches[later]) != before {
					changed = true
				}
			}
		}
		// Functions only ever move to a later batch, so unchanged sizes mean a fixpoint.
		if !changed {
			return batches
		}
	}
}

// holdBackCallers moves every SQL-language function in now that calls a function
// in later over to later, transitively. A SQL-language body is validated when the
// function is created, so a caller cannot be created in an earlier batch than its
// callee; topologicallySortFunctions only orders functions within one batch.
// Order within now is preserved.
func holdBackCallers(now, later []*ir.Function) ([]*ir.Function, []*ir.Function) {
	for changed := len(later) > 0; changed; {
		changed = false
		lateLookup := buildFunctionLookup(later)
		var still []*ir.Function
		for _, fn := range now {
			if strings.EqualFold(fn.Language, "sql") && referencesNewFunction(fn.Definition, fn.Schema, lateLookup) {
				later = append(later, fn)
				changed = true
			} else {
				still = append(still, fn)
			}
		}
		now = still
	}
	return now, later
}

// holdBackRoutineDependents moves every routine in the now partitions that
// depends on one in the later partitions over to later, transitively: a SQL
// function calling a later function or aggregate, and an aggregate built on a
// later function, for as many levels as the chain has. Order within each
// partition is preserved.
func holdBackRoutineDependents(nowFunctions []*ir.Function, nowAggregates []*ir.Aggregate, laterFunctions []*ir.Function, laterAggregates []*ir.Aggregate) ([]*ir.Function, []*ir.Aggregate, []*ir.Function, []*ir.Aggregate) {
	for {
		functionsBefore, aggregatesBefore := len(laterFunctions), len(laterAggregates)
		nowFunctions, laterFunctions = holdBackCallers(nowFunctions, laterFunctions)
		var movedAggregates []*ir.Aggregate
		nowAggregates, movedAggregates = splitAggregatesByViewDeps(nowAggregates, nil, buildFunctionLookup(laterFunctions))
		laterAggregates = append(laterAggregates, movedAggregates...)
		var callers []*ir.Function
		nowFunctions, callers = splitFunctionsCallingAggregates(nowFunctions, laterAggregates)
		laterFunctions = append(laterFunctions, callers...)
		// Routines only ever move to later, so unchanged sizes mean a fixpoint.
		if len(laterFunctions) == functionsBefore && len(laterAggregates) == aggregatesBefore {
			return nowFunctions, nowAggregates, laterFunctions, laterAggregates
		}
	}
}

// splitAggregatesByViewDeps partitions aggregates into those that can be
// created now and those that depend on a view in the lookup, either through
// their own argument, state, or return type or through a support function in
// the functions lookup (one that itself depends on such a view). Order within
// each partition is preserved.
func splitAggregatesByViewDeps(aggregates []*ir.Aggregate, views, functions map[string]struct{}) (now, later []*ir.Aggregate) {
	if len(views) == 0 && len(functions) == 0 {
		return aggregates, nil
	}
	for _, agg := range aggregates {
		if aggregateReferencesNewView(agg, views) || aggregateUsesFunction(agg, functions) {
			later = append(later, agg)
		} else {
			now = append(now, agg)
		}
	}
	return now, later
}

// generateViewsAndDependentRoutinesSQL creates views together with the functions
// and aggregates that depend on them. A view that calls one of those routines is
// created after it, and a routine that depends on such a view follows that view
// in turn (#580), for as many levels as the chain has (#687). Each round emits
// the views that call none of the remaining routines, then the routines that
// depend on none of the remaining views. Anything that never becomes ready (a
// cycle PostgreSQL would reject as well) is emitted as is so it still surfaces
// in the plan. Every argument may be empty.
func generateViewsAndDependentRoutinesSQL(views []*ir.View, functions []*ir.Function, aggregates []*ir.Aggregate, targetSchema string, collector *diffCollector) {
	for len(views) > 0 || len(functions) > 0 || len(aggregates) > 0 {
		viewsNow, viewsLater := splitViewsReferencingRoutines(views, buildRoutineLookup(functions, aggregates), nil)
		lateViewLookup := buildViewLookup(viewsLater)
		functionsNow, functionsLater := splitFunctionsByViewDeps(functions, lateViewLookup)
		// A SQL-language function calling a later function waits with it, an
		// aggregate built on a later function is later itself, and a SQL
		// function calling a later aggregate waits for it: repeat until the
		// partitions settle.
		var aggregatesNow, aggregatesLater []*ir.Aggregate
		for {
			functionsNow, functionsLater = holdBackCallers(functionsNow, functionsLater)
			aggregatesNow, aggregatesLater = splitAggregatesByViewDeps(aggregates, lateViewLookup, buildFunctionLookup(functionsLater))
			var callers []*ir.Function
			functionsNow, callers = splitFunctionsCallingAggregates(functionsNow, aggregatesLater)
			if len(callers) == 0 {
				break
			}
			functionsLater = append(functionsLater, callers...)
		}
		if len(viewsNow) == 0 && len(functionsNow) == 0 && len(aggregatesNow) == 0 {
			generateCreateViewsSQL(views, targetSchema, collector)
			generateFunctionsAndAggregatesSQL(functions, aggregates, targetSchema, collector)
			return
		}
		generateCreateViewsSQL(viewsNow, targetSchema, collector)
		generateFunctionsAndAggregatesSQL(functionsNow, aggregatesNow, targetSchema, collector)
		views, functions, aggregates = viewsLater, functionsLater, aggregatesLater
	}
}

// generateFunctionsAndAggregatesSQL creates functions and aggregates that may
// depend on each other: an aggregate needs its support functions, and a
// SQL-language function that calls an aggregate needs that aggregate. Each
// round emits the functions that call none of the remaining aggregates, then
// the aggregates whose support functions are all created, until nothing is
// left. Anything that never becomes ready (a cycle PostgreSQL would reject
// as well) is emitted as is so it still surfaces in the plan.
func generateFunctionsAndAggregatesSQL(functions []*ir.Function, aggregates []*ir.Aggregate, targetSchema string, collector *diffCollector) {
	for len(functions) > 0 || len(aggregates) > 0 {
		functionsNow, functionsLater := splitFunctionsCallingAggregates(functions, aggregates)
		aggregatesNow, aggregatesLater := splitAggregatesByViewDeps(aggregates, nil, buildFunctionLookup(functionsLater))
		if len(functionsNow) == 0 && len(aggregatesNow) == 0 {
			generateCreateFunctionsSQL(functions, targetSchema, collector)
			generateCreateAggregatesSQL(aggregates, targetSchema, collector)
			return
		}
		generateCreateFunctionsSQL(functionsNow, targetSchema, collector)
		generateCreateAggregatesSQL(aggregatesNow, targetSchema, collector)
		functions, aggregates = functionsLater, aggregatesLater
	}
}

// splitViewsReferencingRoutines partitions views into those that can be created
// now and those that call a routine in the lookup, directly or through another
// held-back view. The input is topologically sorted, so a single pass suffices:
// a view built on a held-back view appears after it and sees it in `later`.
// Views in held are held back already (they are created with the routines) and
// start `later`, so views built on them are held back too (#687).
func splitViewsReferencingRoutines(views []*ir.View, routines map[string]struct{}, held []*ir.View) (now, later []*ir.View) {
	if len(routines) == 0 && len(held) == 0 {
		return views, nil
	}
	later = append(later, held...)
	for _, v := range views {
		if referencesNewFunction(v.Definition, v.Schema, routines) || viewReferencesAnyDeferredView(v, later) {
			later = append(later, v)
		} else {
			now = append(now, v)
		}
	}
	return now, later
}

// RelationLookup builds a case-insensitive lookup of table and view names, keyed
// both unqualified and schema-qualified, for use with
// FunctionSignatureReferencesRelation.
func RelationLookup(tables []*ir.Table, views []*ir.View) map[string]struct{} {
	names := make([]struct{ schema, name string }, 0, len(tables)+len(views))
	for _, t := range tables {
		names = append(names, struct{ schema, name string }{t.Schema, t.Name})
	}
	for _, v := range views {
		names = append(names, struct{ schema, name string }{v.Schema, v.Name})
	}
	return buildSchemaNameLookup(names)
}

// FunctionSignatureReferencesRelation reports whether a function's return type
// or parameter types name a relation in the lookup (see RelationLookup). Such a
// function must be created after that relation exists.
// FunctionLookup builds the lookup SQLFunctionCallsFunction expects.
func FunctionLookup(functions []*ir.Function) map[string]struct{} {
	return buildFunctionLookup(functions)
}

// SQLFunctionCallsFunction reports whether a SQL-language function's body
// calls one of the functions in the lookup. PostgreSQL resolves such a body
// when the function is created, so the callee must exist by then.
func SQLFunctionCallsFunction(fn *ir.Function, functions map[string]struct{}) bool {
	return fn != nil && strings.EqualFold(fn.Language, "sql") && referencesNewFunction(fn.Definition, fn.Schema, functions)
}

func FunctionSignatureReferencesRelation(fn *ir.Function, relations map[string]struct{}) bool {
	return functionSignatureReferencesRelation(fn, relations)
}

// FunctionReferencesRelation reports whether a function's signature or body
// references a relation in the lookup (see RelationLookup). This is the same
// check the diff uses to order functions after the tables they query (#530).
func FunctionReferencesRelation(fn *ir.Function, relations map[string]struct{}) bool {
	return functionReferencesNewTable(fn, relations)
}

// functionSignatureReferencesRelation determines if a function's return type or
// parameter types reference a relation in the lookup. PostgreSQL exposes both
// tables and views as composite types, so a function using one in its signature
// must be created after that relation exists.
func functionSignatureReferencesRelation(fn *ir.Function, relations map[string]struct{}) bool {
	if len(relations) == 0 || fn == nil {
		return false
	}

	// Check return type (e.g., "SETOF public.actor", "actor", "SETOF actor")
	if fn.ReturnType != "" {
		typeName := extractBaseTypeName(fn.ReturnType)
		if typeMatchesLookup(typeName, fn.Schema, relations) {
			return true
		}
	}

	// Check output column types of a TABLE(...) return type (e.g.,
	// "TABLE(r uses, n integer)"). pg_get_function_arguments excludes
	// TABLE-mode columns, so they only appear in the return type.
	for _, colType := range tableReturnColumnTypes(fn.ReturnType) {
		if typeMatchesLookup(extractBaseTypeName(colType), fn.Schema, relations) {
			return true
		}
	}

	// Check parameter types
	for _, param := range fn.Parameters {
		if param.DataType != "" {
			typeName := extractBaseTypeName(param.DataType)
			if typeMatchesLookup(typeName, fn.Schema, relations) {
				return true
			}
		}
	}

	return false
}

// tableReturnColumnTypes extracts the column type expressions from a TABLE(...)
// return type produced by pg_get_function_result, e.g. "TABLE(r uses, n integer)"
// yields ["uses", "integer"]. Returns nil when the return type is not TABLE(...).
func tableReturnColumnTypes(returnType string) []string {
	t := strings.TrimSpace(returnType)
	if len(t) < 7 || !strings.EqualFold(t[:6], "TABLE(") || !strings.HasSuffix(t, ")") {
		return nil
	}
	inner := t[6 : len(t)-1]

	var types []string
	for _, col := range splitTopLevelCommas(inner) {
		// Each column is "name type"; drop the name to leave the type expression.
		if typeExpr := stripLeadingIdentifier(strings.TrimSpace(col)); typeExpr != "" {
			types = append(types, typeExpr)
		}
	}
	return types
}

// stripLeadingIdentifier removes a leading identifier (bare, or quoted and
// possibly containing spaces) from a declaration such as `name type` or
// `"my col" numeric(10,2)` and returns the remainder, trimmed. It returns ""
// when the declaration has no second part.
func stripLeadingIdentifier(decl string) string {
	var rest string
	if strings.HasPrefix(decl, `"`) {
		if end := quotedIdentEnd(decl, 0); end > 0 {
			rest = decl[end:]
		}
	} else if idx := strings.IndexByte(decl, ' '); idx >= 0 {
		rest = decl[idx+1:]
	}
	return strings.TrimSpace(rest)
}

// quotedIdentEnd returns the index just past the quoted identifier starting at
// s[start] (which must be a double quote), honoring "" escapes, or -1 if the
// identifier is unterminated.
func quotedIdentEnd(s string, start int) int {
	for i := start + 1; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		if i+1 < len(s) && s[i+1] == '"' {
			i++
			continue
		}
		return i + 1
	}
	return -1
}

// findUnquotedOrderBy returns the index of the "ORDER BY " separator that
// pg_get_function_identity_arguments emits for ordered-set aggregates, or -1.
// The match is case-insensitive, must start a token, and is ignored inside a
// quoted identifier such as "Order By V".
func findUnquotedOrderBy(s string) int {
	const sep = "ORDER BY "
	inQuote := false
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i] == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote || (i > 0 && s[i-1] != ' ') {
			continue
		}
		if strings.EqualFold(s[i:i+len(sep)], sep) {
			return i
		}
	}
	return -1
}

// aggregateArgumentTypes extracts candidate type expressions from an
// aggregate's identity argument list, which may carry argument names, a
// VARIADIC marker, and the ORDER BY separator of ordered-set aggregates
// (e.g. "r v", "ORDER BY v", "x integer ORDER BY v"). Each argument yields
// both its whole declaration and the part after a leading name, so the type
// is found whether or not the argument is named.
func aggregateArgumentTypes(args string) []string {
	var types []string
	for _, arg := range splitTopLevelCommas(args) {
		arg = strings.TrimSpace(arg)
		if idx := findUnquotedOrderBy(arg); idx >= 0 {
			types = append(types, aggregateArgumentTypes(arg[:idx])...)
			arg = strings.TrimSpace(arg[idx+len("ORDER BY "):])
		}
		if len(arg) > 9 && strings.EqualFold(arg[:9], "VARIADIC ") {
			arg = strings.TrimSpace(arg[9:])
		}
		if arg == "" {
			continue
		}
		types = append(types, arg)
		if rest := stripLeadingIdentifier(arg); rest != "" {
			types = append(types, rest)
		}
	}
	return types
}

// splitTopLevelCommas splits s on commas that are not inside parentheses (e.g.
// numeric(10,2)) or quoted identifiers.
func splitTopLevelCommas(s string) []string {
	var parts []string
	depth, start := 0, 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '(':
			if !inQuote {
				depth++
			}
		case ')':
			if !inQuote {
				depth--
			}
		case ',':
			if !inQuote && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// extractBaseTypeName extracts the base type name from a type expression,
// stripping SETOF prefix, array notation, and double quotes from identifiers.
func extractBaseTypeName(typeExpr string) string {
	t := strings.TrimSpace(typeExpr)
	// Strip SETOF prefix (case-insensitive)
	if len(t) > 6 && strings.EqualFold(t[:6], "setof ") {
		t = strings.TrimSpace(t[6:])
	}
	// Strip array notation
	for len(t) > 2 && t[len(t)-2:] == "[]" {
		t = t[:len(t)-2]
	}
	// Strip double quotes from identifiers (e.g., public."ViewName" -> public.ViewName)
	t = strings.ReplaceAll(t, "\"", "")
	return t
}

// typeMatchesLookup checks if a type name matches any entry in a lookup map,
// trying both unqualified and schema-qualified forms.
func typeMatchesLookup(typeName, defaultSchema string, lookup map[string]struct{}) bool {
	if typeName == "" || len(lookup) == 0 {
		return false
	}

	lower := strings.ToLower(typeName)
	if _, ok := lookup[lower]; ok {
		return true
	}

	// If unqualified, try with default schema
	if !strings.Contains(lower, ".") && defaultSchema != "" {
		qualified := fmt.Sprintf("%s.%s", strings.ToLower(defaultSchema), lower)
		if _, ok := lookup[qualified]; ok {
			return true
		}
	}

	return false
}

var functionCallRegex = regexp.MustCompile(`(?i)((?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*")(?:\s*\.\s*(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*"))*)\s*\(`)

// normalizeIdentSegment folds a single raw identifier segment as captured by
// functionCallRegex to lookup form. Whether to fold must be decided from the
// segment's own quote characters, not from ir.NeedsQuoting on its unquoted
// content: PostgreSQL folds every *unquoted* identifier to lowercase
// regardless of how it's spelled, so an unquoted call like MYFUNC() still
// resolves to the same function as myfunc() and must fold to "myfunc" - it
// cannot be told apart from a genuinely quoted "MYFUNC"() once the quotes
// are already stripped. The segment is trimmed first since functionCallRegex
// allows (PostgreSQL-legal) whitespace around the separating dot.
func normalizeIdentSegment(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		return unquoteIdent(raw)
	}
	return strings.ToLower(raw)
}

// normalizeFunctionIdentifier converts a (possibly schema-qualified) function
// identifier captured by functionCallRegex into the same key format used by
// buildFunctionLookup: the bare (case-folded) name if unqualified, or a
// functionGraphKey(schema, name) if schema-qualified. Splitting on the last
// unquoted dot (via findLastUnquotedDot, shared with topological.go's
// typeGraphKey) and keying schema/name separately - rather than lowercasing
// and rejoining every dot-separated segment into one string - avoids
// collisions between e.g. schema `a.b` function `c` and schema `a` function
// `b.c`, which would otherwise flatten to the same "a.b.c" key.
func normalizeFunctionIdentifier(raw string) string {
	if idx := findLastUnquotedDot(raw); idx != -1 {
		return functionGraphKey(normalizeIdentSegment(raw[:idx]), normalizeIdentSegment(raw[idx+1:]))
	}
	return normalizeIdentSegment(raw)
}

// tableReferencesNewFunction determines if a table references any newly added functions
// in any expression emitted at create time: column defaults, generated columns, CHECK
// and EXCLUDE constraints, the partition key, and its indexes (expression/functional
// index columns and partial index WHERE predicates). All of these are emitted
// immediately alongside their table by generateCreateTablesSQL, so a table whose only
// tie to a new function is one of them must still be deferred until after the function.
func tableReferencesNewFunction(table *ir.Table, newFunctions map[string]struct{}) bool {
	if len(newFunctions) == 0 || table == nil {
		return false
	}

	// Check column defaults and generated expressions
	for _, col := range table.Columns {
		// Check default value
		if col.DefaultValue != nil && *col.DefaultValue != "" {
			if referencesNewFunction(*col.DefaultValue, table.Schema, newFunctions) {
				return true
			}
		}
		// Check generated column expression
		if col.GeneratedExpr != nil && *col.GeneratedExpr != "" {
			if referencesNewFunction(*col.GeneratedExpr, table.Schema, newFunctions) {
				return true
			}
		}
	}

	// Check CHECK constraints and EXCLUDE constraints (whose index elements and
	// WHERE predicate may call functions)
	for _, constraint := range table.Constraints {
		switch constraint.Type {
		case ir.ConstraintTypeCheck:
			if constraint.CheckClause != "" && referencesNewFunction(constraint.CheckClause, table.Schema, newFunctions) {
				return true
			}
		case ir.ConstraintTypeExclusion:
			if constraint.ExclusionDefinition != "" && referencesNewFunction(constraint.ExclusionDefinition, table.Schema, newFunctions) {
				return true
			}
		}
	}

	// Check the partition key expression (e.g. PARTITION BY RANGE (fn(col)))
	if table.PartitionKey != "" && referencesNewFunction(table.PartitionKey, table.Schema, newFunctions) {
		return true
	}

	// Check expression index columns and partial index predicates
	for _, index := range table.Indexes {
		if index.IsExpression {
			for _, col := range index.Columns {
				if referencesNewFunction(col.Name, table.Schema, newFunctions) {
					return true
				}
			}
		}
		if index.IsPartial && index.Where != "" {
			if referencesNewFunction(index.Where, table.Schema, newFunctions) {
				return true
			}
		}
	}

	return false
}

// policyReferencesNewFunction determines if a policy references any newly added functions.
func policyReferencesNewFunction(policy *ir.RLSPolicy, newFunctions map[string]struct{}) bool {
	if len(newFunctions) == 0 || policy == nil {
		return false
	}

	for _, expr := range []string{policy.Using, policy.WithCheck} {
		if referencesNewFunction(expr, policy.Schema, newFunctions) {
			return true
		}
	}
	return false
}

// policyReferencesOtherNewTable determines if a policy's USING or WITH CHECK expressions
// reference any newly added table other than the policy's own table (#373).
// newTables keys are fully qualified (schema.table) to avoid cross-schema collisions.
func policyReferencesOtherNewTable(policy *ir.RLSPolicy, newTables map[string]struct{}) bool {
	if len(newTables) == 0 || policy == nil {
		return false
	}

	ownQualified := fmt.Sprintf("%s.%s", strings.ToLower(policy.Schema), strings.ToLower(policy.Table))

	for _, expr := range []string{policy.Using, policy.WithCheck} {
		if expr == "" {
			continue
		}
		exprLower := strings.ToLower(expr)
		for qualifiedName := range newTables {
			// Skip the policy's own table
			if qualifiedName == ownQualified {
				continue
			}
			// Extract the unqualified table name for substring matching.
			// Policy expressions may use unqualified or qualified references.
			parts := strings.SplitN(qualifiedName, ".", 2)
			tableName := parts[len(parts)-1]
			if strings.Contains(exprLower, tableName) {
				return true
			}
		}
	}
	return false
}

// tableUsesDeferredDomain determines if a table uses any deferred domain types in its columns.
func tableUsesDeferredDomain(table *ir.Table, deferredDomains map[string]struct{}) bool {
	if len(deferredDomains) == 0 || table == nil {
		return false
	}

	for _, col := range table.Columns {
		if col.DataType == "" {
			continue
		}
		// An array of the type, or a quoted name, still needs the type.
		if typeMatchesLookup(extractBaseTypeName(col.DataType), table.Schema, deferredDomains) {
			return true
		}
	}
	return false
}

// typeReferencesNewTable determines if a type is built on the composite row
// type implicitly created by a new table. Tables create an implicit composite
// type with the same name, so CREATE DOMAIN y AS x and CREATE TYPE r AS (xs x[])
// both require CREATE TABLE x to exist first (issues #535 and #626).
func typeReferencesNewTable(typeObj *ir.Type, newTables map[string]struct{}) bool {
	if len(newTables) == 0 || typeObj == nil {
		return false
	}
	// The inspector renders a pg_catalog type unqualified and any other type
	// schema-qualified, so an unqualified name is a built-in, never a table's
	// row type, even when a new table shares its name (e.g. a table "text").
	isNewTableRowType := func(dataType string) bool {
		name := extractBaseTypeName(dataType)
		return strings.Contains(name, ".") && typeMatchesLookup(name, typeObj.Schema, newTables)
	}
	switch typeObj.Kind {
	case ir.TypeKindDomain:
		return isNewTableRowType(typeObj.BaseType)
	case ir.TypeKindComposite:
		for _, attr := range typeObj.Columns {
			if isNewTableRowType(attr.DataType) {
				return true
			}
		}
	}
	return false
}

// procedureSignatureReferencesRelation reports whether a parameter of the
// procedure is typed on one of the given relations (or types deferred with
// them). A procedure's parameter types are resolved at creation, so one
// taking a type created in a later batch must wait for that batch.
func procedureSignatureReferencesRelation(proc *ir.Procedure, relations map[string]struct{}) bool {
	if len(relations) == 0 || proc == nil {
		return false
	}
	for _, param := range proc.Parameters {
		if param.DataType != "" && typeMatchesLookup(extractBaseTypeName(param.DataType), proc.Schema, relations) {
			return true
		}
	}
	return false
}

// holdBackFunctionsOfDroppedTypes splits the dropped functions into those that
// can go in the usual slot and those a dropped type still references, which
// must wait until after the types are dropped. A function a held function
// depends on (a callee recorded in Dependencies) is held as well, since it
// cannot be dropped while its caller exists. Order within each part is kept.
func holdBackFunctionsOfDroppedTypes(functions []*ir.Function, types []*ir.Type) (now, afterTypes []*ir.Function) {
	if len(functions) == 0 || len(types) == 0 {
		return functions, nil
	}
	held := make(map[*ir.Function]bool)
	for _, fn := range functions {
		lookup := buildFunctionLookup([]*ir.Function{fn})
		for _, typeObj := range types {
			if typeReferencesNewFunction(typeObj, lookup) {
				held[fn] = true
				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for caller := range held {
			for _, callee := range functions {
				if held[callee] {
					continue
				}
				key := callee.Schema + "." + callee.Name + "(" + callee.GetArguments() + ")"
				if slices.Contains(caller.Dependencies, key) {
					held[callee] = true
					changed = true
				}
			}
		}
	}
	for _, fn := range functions {
		if held[fn] {
			afterTypes = append(afterTypes, fn)
		} else {
			now = append(now, fn)
		}
	}
	return now, afterTypes
}

// functionDependsOnType reports whether PostgreSQL records fn as depending on
// the type, or on a range's multirange: a parameter or return type, a type a
// SQL-standard body casts to or a parameter default names (pg_depend, loaded
// into Function.TypeDependencies as schema.name).
func functionDependsOnType(fn *ir.Function, t *ir.Type) bool {
	if len(fn.TypeDependencies) == 0 {
		return false
	}
	keys := map[string]bool{t.Schema + "." + t.Name: true}
	if t.Kind == ir.TypeKindRange && t.MultirangeTypeName != "" {
		if idx := findLastUnquotedDot(t.MultirangeTypeName); idx != -1 {
			keys[unquoteIdent(t.MultirangeTypeName[:idx])+"."+unquoteIdent(t.MultirangeTypeName[idx+1:])] = true
		} else {
			keys[t.Schema+"."+unquoteIdent(t.MultirangeTypeName)] = true
		}
	}
	for _, dep := range fn.TypeDependencies {
		if keys[dep] {
			return true
		}
	}
	return false
}

// droppedTypeOrFunction is one node of the joint drop order below.
type droppedTypeOrFunction struct {
	typeObj  *ir.Type
	function *ir.Function
}

// orderTypeAndFunctionDrops interleaves the dropped types and the held-back
// functions so that every object goes before what it depends on: a type
// before the type it is built on, a type before the function it names (a
// range's subtype_diff, a domain's CHECK), a function before the type its
// signature uses (that subtype_diff takes the subtype), and a caller before
// its callee. Ties break with types first, then by name, so the output stays
// deterministic.
//
// The held types, and everything that has to be dropped after one of them,
// are returned separately (in the same order) for the caller to emit later.
func orderTypeAndFunctionDrops(types []*ir.Type, functions []*ir.Function, held map[*ir.Type]bool) (now, later []droppedTypeOrFunction) {
	typeMap, _, typeEdges := buildTypeGraph(types)
	typeKey := func(t *ir.Type) string { return "t\x00" + typeGraphKey(t.Schema, t.Name) }
	fnKey := func(f *ir.Function) string { return "f\x00" + f.Schema + "." + f.Name + "(" + f.GetArguments() + ")" }

	nodes := make(map[string]droppedTypeOrFunction, len(types)+len(functions))
	for _, t := range types {
		nodes[typeKey(t)] = droppedTypeOrFunction{typeObj: t}
	}
	for _, f := range functions {
		nodes[fnKey(f)] = droppedTypeOrFunction{function: f}
	}

	// after[a] lists the nodes that must be dropped after a.
	after := make(map[string][]string, len(nodes))
	inDegree := make(map[string]int, len(nodes))
	addEdge := func(first, second string) {
		if first == second {
			return
		}
		after[first] = append(after[first], second)
		inDegree[second]++
	}
	// Every edge is a catalog fact: type structure, a type naming a
	// function, a function's signature or recorded type dependencies, and
	// recorded function-to-function dependencies.
	for dep, dependents := range typeEdges {
		for _, dependent := range dependents {
			addEdge("t\x00"+dependent, "t\x00"+dep)
		}
	}
	for _, f := range functions {
		lookup := buildFunctionLookup([]*ir.Function{f})
		names := make(map[string]struct{})
		for _, t := range types {
			if typeReferencesNewFunction(t, lookup) {
				addEdge(typeKey(t), fnKey(f))
			}
		}
		for key, t := range typeMap {
			clear(names)
			names[strings.ToLower(t.Name)] = struct{}{}
			names[strings.ToLower(t.Schema)+"."+strings.ToLower(t.Name)] = struct{}{}
			if t.Kind == ir.TypeKindRange && t.MultirangeTypeName != "" {
				multirange := strings.ToLower(unquoteIdent(t.MultirangeTypeName))
				names[multirange] = struct{}{}
				if !strings.Contains(multirange, ".") {
					names[strings.ToLower(t.Schema)+"."+multirange] = struct{}{}
				}
			}
			if functionSignatureReferencesRelation(f, names) || functionDependsOnType(f, t) {
				addEdge(fnKey(f), "t\x00"+key)
			}
		}
		for _, callee := range functions {
			if slices.Contains(f.Dependencies, callee.Schema+"."+callee.Name+"("+callee.GetArguments()+")") {
				addEdge(fnKey(f), fnKey(callee))
			}
		}
	}

	// Holding a node holds everything that must be dropped after it.
	heldKeys := make(map[string]bool)
	var queue []string
	for _, t := range types {
		if held[t] {
			heldKeys[typeKey(t)] = true
			queue = append(queue, typeKey(t))
		}
	}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, next := range after[current] {
			if _, exists := nodes[next]; exists && !heldKeys[next] {
				heldKeys[next] = true
				queue = append(queue, next)
			}
		}
	}

	var ready []string
	for key := range nodes {
		if inDegree[key] == 0 {
			ready = append(ready, key)
		}
	}
	sort.Strings(ready) // "f\x00" sorts before "t\x00"; reversed below so types lead
	done := make(map[string]bool, len(nodes))
	for len(done) < len(nodes) {
		if len(ready) == 0 {
			// A cycle cannot occur in PostgreSQL's catalog; keep going
			// deterministically rather than drop nodes on the floor.
			var pending []string
			for key := range nodes {
				if !done[key] {
					pending = append(pending, key)
				}
			}
			sort.Strings(pending)
			ready = append(ready, pending[len(pending)-1])
		}
		current := ready[len(ready)-1]
		ready = ready[:len(ready)-1]
		if done[current] {
			continue
		}
		done[current] = true
		if heldKeys[current] {
			later = append(later, nodes[current])
		} else {
			now = append(now, nodes[current])
		}
		for _, next := range after[current] {
			inDegree[next]--
			if inDegree[next] <= 0 && !done[next] {
				ready = append(ready, next)
				sort.Strings(ready)
			}
		}
	}
	return now, later
}

// typeReferencesNewFunction determines if a domain references any newly added
// functions in its CHECK constraints or default value, or if a range type names
// one as its subtype_diff. (A canonical function can only be C, so it is never
// one pgschema creates.)
func typeReferencesNewFunction(typeObj *ir.Type, newFunctions map[string]struct{}) bool {
	if len(newFunctions) == 0 || typeObj == nil {
		return false
	}
	if typeObj.Kind == ir.TypeKindRange {
		if typeObj.SubtypeDiff == "" {
			return false
		}
		// Match the signature, not just the name: an overload of the same
		// name that takes the range itself depends on the range instead.
		// The subtype is a format_type rendering; parameter types are
		// normalized (timestamp without time zone -> timestamp), so apply
		// the same normalization after stripping the schema as the
		// inspector does for parameters.
		subtype := ir.NormalizeTypeName(stripSchemaPrefixMode(typeObj.Subtype, typeObj.Schema, false))
		identity := "(" + subtype + ", " + subtype + ")"
		name := normalizeFunctionIdentifier(typeObj.SubtypeDiff)
		if name == "" {
			return false
		}
		if _, ok := newFunctions[name+identity]; ok {
			return true
		}
		if !strings.Contains(name, "\x00") && typeObj.Schema != "" {
			if _, ok := newFunctions[functionGraphKey(typeObj.Schema, name+identity)]; ok {
				return true
			}
		}
		return false
	}
	if typeObj.Kind != ir.TypeKindDomain {
		return false
	}

	// Check default value
	if typeObj.Default != "" {
		if referencesNewFunction(typeObj.Default, typeObj.Schema, newFunctions) {
			return true
		}
	}

	// Check CHECK constraints
	for _, constraint := range typeObj.Constraints {
		if constraint.Definition != "" {
			if referencesNewFunction(constraint.Definition, typeObj.Schema, newFunctions) {
				return true
			}
		}
	}

	return false
}

func referencesNewFunction(expr, defaultSchema string, newFunctions map[string]struct{}) bool {
	if expr == "" || len(newFunctions) == 0 {
		return false
	}

	matches := functionCallRegex.FindAllStringSubmatch(expr, -1)
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		if functionNameInLookup(match[1], defaultSchema, newFunctions) {
			return true
		}
	}
	return false
}

// functionNameInLookup reports whether a (possibly schema-qualified, possibly
// quoted) function name is one of the newFunctions, resolving a bare name
// against defaultSchema the way referencesNewFunction does for a call.
func functionNameInLookup(name, defaultSchema string, newFunctions map[string]struct{}) bool {
	identifier := normalizeFunctionIdentifier(name)
	if identifier == "" {
		return false
	}
	if _, ok := newFunctions[identifier]; ok {
		return true
	}
	if !strings.Contains(identifier, "\x00") && defaultSchema != "" {
		if _, ok := newFunctions[functionGraphKey(defaultSchema, identifier)]; ok {
			return true
		}
	}
	return false
}

// tableRefPattern matches SQL table references: FROM table, JOIN table,
// INSERT INTO table, UPDATE [ONLY] table, DELETE FROM table, TABLE table.
// Captures the table name (possibly schema-qualified) in group 1.
// relationKeywordPattern finds the keywords that introduce a relation or a
// relation list: FROM, JOIN, INTO, UPDATE, DELETE FROM, TABLE, and the USING
// of DELETE and MERGE (a JOIN's USING is always followed by a column list in
// parentheses and is skipped by relationReferences).
var relationKeywordPattern = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE|DELETE\s+FROM|TABLE|USING)\s+`)

// qualifiedIdentExpr matches a possibly quoted, possibly schema-qualified identifier.
const qualifiedIdentExpr = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*")(?:\s*\.\s*(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*"))*`

// leadingQualifiedIdent extracts the identifier at the start of a string.
var leadingQualifiedIdent = regexp.MustCompile(`(?i)^` + qualifiedIdentExpr)

// relationReferences returns the relation names a SQL body references in
// relation position: after FROM, JOIN, INTO, UPDATE, DELETE FROM, or TABLE,
// walking a comma-separated list of table references. Function calls and
// subqueries are skipped, ONLY and the parenthesized ONLY (name) form are
// accepted, and an alias with an optional column list is consumed only when
// another list item follows it, so a keyword after the last item is never
// mistaken for an alias. This is a heuristic scan, not a parser: a string
// literal or comment that mimics a FROM clause is scanned like real SQL.
func relationReferences(body string) []string {
	var refs []string
	for _, loc := range relationKeywordPattern.FindAllStringIndex(body, -1) {
		// After INTO the next token is always a relation, so "t(a, b)" is a
		// column list, not a function call.
		keyword := strings.ToUpper(strings.TrimSpace(body[loc[0]:loc[1]]))
		callAllowed := keyword != "INTO"
		i := skipSpaces(body, loc[1])
		if keyword == "USING" && i < len(body) && body[i] == '(' {
			continue // JOIN ... USING (columns), not a relation source
		}
		for {
			i = skipSpaces(body, i)
			if keywordAt(body, i, "ONLY") {
				i = skipSpaces(body, i+len("ONLY"))
			}
			if i < len(body) && body[i] == '(' {
				// Either "(name)" or a subquery; only the former is a relation.
				end := matchingParen(body, i)
				inner := strings.TrimSpace(body[i+1 : end])
				if name := leadingQualifiedIdent.FindString(inner); name != "" && name == inner {
					refs = append(refs, name)
				}
				i = end + 1
			} else {
				name := leadingQualifiedIdent.FindString(body[i:])
				if name == "" {
					break
				}
				i += len(name)
				if callAllowed && i < len(body) && body[i] == '(' {
					i = matchingParen(body, i) + 1 // function call, not a relation
					if k := skipSpaces(body, i); keywordAt(body, k, "WITH") {
						if k = skipSpaces(body, k+len("WITH")); keywordAt(body, k, "ORDINALITY") {
							i = k + len("ORDINALITY")
						}
					}
				} else {
					refs = append(refs, name)
				}
			}

			// Another item follows directly, or after "[AS] alias [(columns)]".
			next := skipSpaces(body, i)
			if next < len(body) && body[next] == ',' {
				i = next + 1
				continue
			}
			if keywordAt(body, next, "AS") {
				next = skipSpaces(body, next+len("AS"))
			}
			alias := leadingQualifiedIdent.FindString(body[next:])
			if alias == "" || strings.Contains(alias, ".") {
				break
			}
			next = skipSpaces(body, next+len(alias))
			if next < len(body) && body[next] == '(' {
				next = skipSpaces(body, matchingParen(body, next)+1)
			}
			if next < len(body) && body[next] == ',' {
				i = next + 1
				continue
			}
			break
		}
	}
	return refs
}

// skipSpaces returns the index of the first non-whitespace byte at or after i.
func skipSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

// keywordAt reports whether the keyword occurs at s[i] as a whole word,
// case-insensitively.
func keywordAt(s string, i int, keyword string) bool {
	end := i + len(keyword)
	if i < 0 || end > len(s) || !strings.EqualFold(s[i:end], keyword) {
		return false
	}
	return end == len(s) || !isIdentByte(s[end])
}

// isIdentByte reports whether b can appear in a bare SQL identifier.
func isIdentByte(b byte) bool {
	return b == '_' || b == '$' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// matchingParen returns the index of the parenthesis closing the one at s[i],
// skipping quoted identifiers and string literals, or len(s)-1 if unbalanced.
func matchingParen(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '"':
			if end := quotedIdentEnd(s, j); end > 0 {
				j = end - 1
			}
		case '\'':
			for j++; j < len(s); j++ {
				if s[j] == '\'' {
					if j+1 < len(s) && s[j+1] == '\'' {
						j++
						continue
					}
					break
				}
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(s) - 1
}

// normalizeRelationReference converts a relation reference captured by
// tableRefPattern, possibly quoted and possibly schema-qualified, into the
// lowercase "name" or "schema.name" key format of buildSchemaNameLookup.
func normalizeRelationReference(raw string) string {
	if idx := findLastUnquotedDot(raw); idx != -1 {
		return strings.ToLower(unquoteIdent(strings.TrimSpace(raw[:idx])) + "." + unquoteIdent(strings.TrimSpace(raw[idx+1:])))
	}
	return strings.ToLower(unquoteIdent(strings.TrimSpace(raw)))
}

// functionReferencesNewTable determines if a function references any newly
// added table that will be created after the first function batch (tablesWithDeps).
// It checks the function signature for table composite types (issue #545) and
// looks for table names in SQL table-reference contexts (FROM, JOIN,
// INSERT INTO, UPDATE, DELETE FROM) in the body rather than scanning the entire
// body, avoiding false positives from comments, literals, and aliases.
// See https://github.com/pgplex/pgschema/issues/530
func functionReferencesNewTable(fn *ir.Function, newTables map[string]struct{}) bool {
	if len(newTables) == 0 || fn == nil {
		return false
	}

	// A table also defines an implicit composite row type, so a function using
	// it as a parameter or return type must be created after the table.
	if functionSignatureReferencesRelation(fn, newTables) {
		return true
	}

	if fn.Definition == "" {
		return false
	}

	// The lookup contains both qualified (schema.table) and unqualified
	// (table) keys for each table, so a single check covers both forms.
	return bodyReferencesRelation(fn.Definition, newTables)
}

// wildcardSelectRegex matches a whole-row select list: SELECT *, SELECT
// DISTINCT * or alias.*; count(*) has a parenthesis before the star and does
// not match.
var wildcardSelectRegex = regexp.MustCompile(`(?i)(?:\bselect\s+(?:(?:all|distinct)\s+)?|[\w"]\.)\*`)

// deferredCompositeAttributes returns, per modified composite type, the names
// of the attributes that generateAlterCompositeStatements adds or alters for
// it and that include accepts: the attributes whose ALTER TYPE waits for a
// deferred domain batch (issue #625).
func deferredCompositeAttributes(diffs []*typeDiff, include func(*ir.Type, *ir.TypeColumn) bool) map[*ir.Type][]string {
	attrs := make(map[*ir.Type][]string)
	for _, diff := range diffs {
		if diff.Old.Kind != ir.TypeKindComposite || diff.New.Kind != ir.TypeKindComposite {
			continue
		}
		oldTypes := make(map[string]string, len(diff.Old.Columns))
		for _, attr := range diff.Old.Columns {
			oldTypes[attr.Name] = attr.DataType
		}
		for _, attr := range diff.New.Columns {
			if oldType, exists := oldTypes[attr.Name]; exists && oldType == attr.DataType {
				continue
			}
			if include(diff.New, attr) {
				attrs[diff.New] = append(attrs[diff.New], attr.Name)
			}
		}
	}
	return attrs
}

// holdBackDeferredAttributeReaders takes the functions that read an attribute
// of afterFunctionBatch or afterTableBatch out of the first and second
// function batches, into the slot created right after that attribute's ALTER
// TYPE: after the function-dependent domains and before the second table
// batch, or after the table-dependent domains and before the third
// (issue #625). A function that one of the deferred domains needs stays:
// the attribute match is a name match on the body, so it may be a parameter
// of the same name rather than the attribute, and the domain needs the
// function before the attribute can exist in any case.
func holdBackDeferredAttributeReaders(first, second []*ir.Function, afterFunctionBatch, afterTableBatch map[*ir.Type][]string, domains []*ir.Type) (keepFirst, readersAfterFunctionBatch, keepSecond, readersAfterTableBatch []*ir.Function) {
	if len(afterFunctionBatch) == 0 && len(afterTableBatch) == 0 {
		return first, nil, second, nil
	}
	needed := functionsNeededEarly(append(append([]*ir.Function{}, first...), second...), nil, domains)
	for _, fn := range first {
		switch {
		case needed[fn]:
			keepFirst = append(keepFirst, fn)
		case functionReadsCompositeAttribute(fn, afterTableBatch):
			readersAfterTableBatch = append(readersAfterTableBatch, fn)
		case functionReadsCompositeAttribute(fn, afterFunctionBatch):
			readersAfterFunctionBatch = append(readersAfterFunctionBatch, fn)
		default:
			keepFirst = append(keepFirst, fn)
		}
	}
	for _, fn := range second {
		if !needed[fn] && functionReadsCompositeAttribute(fn, afterTableBatch) {
			readersAfterTableBatch = append(readersAfterTableBatch, fn)
		} else {
			keepSecond = append(keepSecond, fn)
		}
	}
	return keepFirst, readersAfterFunctionBatch, keepSecond, readersAfterTableBatch
}

// functionReadsCompositeAttribute reports whether a SQL-language function
// uses one of the composite types in attrs (in its signature, its body or
// its pg_depend type dependencies) and names one of that type's listed
// attributes in its body. Only SQL-language bodies are resolved at creation;
// other languages resolve attributes at run time (issue #625).
func functionReadsCompositeAttribute(fn *ir.Function, attrs map[*ir.Type][]string) bool {
	if fn == nil || !strings.EqualFold(fn.Language, "sql") || fn.Definition == "" || len(attrs) == 0 {
		return false
	}
	for typeObj, names := range attrs {
		qualified := typeObj.Schema + "." + typeObj.Name
		lookup := map[string]struct{}{strings.ToLower(qualified): {}, strings.ToLower(typeObj.Name): {}}
		usesType := functionSignatureReferencesRelation(fn, lookup) || containsIdentifier(fn.Definition, qualified) || containsIdentifier(fn.Definition, typeObj.Name)
		for _, dep := range fn.TypeDependencies {
			if usesType {
				break
			}
			usesType = strings.EqualFold(dep, qualified)
		}
		if !usesType {
			continue
		}
		for _, name := range names {
			if containsIdentifier(fn.Definition, name) {
				return true
			}
		}
	}
	return false
}

// functionReadsAddedColumn reports whether a SQL-language function body reads
// a modified table in relation position and depends on one of the columns
// being added to it by this migration: it names the column in the body or in
// a RETURNS TABLE list, or it returns a TABLE list from a whole-row select,
// which PostgreSQL checks against the table's columns positionally at
// creation. The relation check is required, as for views (see
// viewReferencesAddedColumn), so a function is not held back for a
// same-named column added to an unrelated table. Only SQL-language bodies
// are resolved at creation; other languages resolve columns at run time
// (#624).
func functionReadsAddedColumn(fn *ir.Function, addedCols map[string]map[string]struct{}) bool {
	if fn == nil || !strings.EqualFold(fn.Language, "sql") || fn.Definition == "" || len(addedCols) == 0 {
		return false
	}
	returnsTable := strings.HasPrefix(fn.ReturnType, "TABLE(")
	for tableKey, cols := range addedCols {
		_, table, ok := strings.Cut(tableKey, ".")
		if !ok || !bodyReferencesRelation(fn.Definition, map[string]struct{}{tableKey: {}, table: {}}) {
			continue
		}
		if returnsTable && wildcardSelectRegex.MatchString(stripStringLiterals(fn.Definition)) {
			return true
		}
		for col := range cols {
			if containsIdentifier(fn.Definition, col) || (returnsTable && containsIdentifier(fn.ReturnType, col)) {
				return true
			}
		}
	}
	return false
}

// GetObjectName implementations for DiffSource interface
func (d *schemaDiff) GetObjectName() string     { return d.New.Name }
func (d *functionDiff) GetObjectName() string   { return d.New.Name }
func (d *procedureDiff) GetObjectName() string  { return d.New.Name }
func (d *aggregateDiff) GetObjectName() string  { return d.New.Name }
func (d *typeDiff) GetObjectName() string       { return d.New.Name }
func (d *sequenceDiff) GetObjectName() string   { return d.New.Name }
func (d *triggerDiff) GetObjectName() string    { return d.New.Name }
func (d *viewDiff) GetObjectName() string       { return d.New.Name }
func (d *tableDiff) GetObjectName() string      { return d.Table.Name }
func (d *ColumnDiff) GetObjectName() string     { return d.New.Name }
func (d *ConstraintDiff) GetObjectName() string { return d.New.Name }
func (d *IndexDiff) GetObjectName() string      { return d.New.Name }
func (d *policyDiff) GetObjectName() string     { return d.New.Name }
func (d *rlsChange) GetObjectName() string      { return d.Table.Name }
