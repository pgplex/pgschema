package ir

import (
	"slices"
	"sort"
	"strings"
	"sync"
)

// IR represents the complete database schema intermediate representation
type IR struct {
	Metadata Metadata           `json:"metadata"`
	Schemas  map[string]*Schema `json:"schemas"` // schema_name -> Schema
	// Cluster is the roles and memberships [cluster] manages, read from a
	// target only when the section is present.
	Cluster *Cluster `json:"cluster,omitempty"`
	// Database holds the selected database-level state.
	Database *Database    `json:"database,omitempty"`
	mu       sync.RWMutex // Protects concurrent access to Schemas
}

// Database is the database a run targets. The name is part of the fingerprint:
// ALTER DATABASE names its database and works from a session in any other, so
// a saved plan applied to a second database would change the first.
type Database struct {
	Name              string          `json:"name"`
	Owner             string          `json:"owner"`
	DefaultPrivileges *GlobalDefaults `json:"default_privileges,omitempty"`
}

// GetObjectName returns the database's name.
func (d *Database) GetObjectName() string { return d.Name }

// Metadata contains information about the schema dump
type Metadata struct {
	DatabaseVersion  string `json:"database_version"`
	QuotedSchemaName string `json:"-"` // spelling used by PostgreSQL's deparsers
	// ShadowedOperators lists the operator names in the inspected and managed
	// schemas whose every overload duplicates a pg_catalog operator's name and
	// operand types. pg_catalog is searched first, so an unqualified reference
	// to such a name resolves to the catalog operator; ruleutils always
	// deparses these as OPERATOR(schema.op) and normalization keeps that form
	// (issue #697). See Inspector.buildShadowedOperators for why this is
	// decided per name rather than per overload.
	ShadowedOperators []string `json:"shadowed_operators,omitempty"`
	// ShadowedTypes lists the type names in the inspected and managed schemas
	// that a pg_catalog type also has (e.g. the row type of a table called
	// "name"). pg_catalog is searched first, so a same-schema reference to
	// such a type must stay schema-qualified (issue #701).
	ShadowedTypes []string `json:"shadowed_types,omitempty"`
	// ShadowedFunctions lists the function and procedure names in the
	// inspected and managed schemas of which at least one overload has the
	// argument types of a pg_catalog function of the same name (e.g. a
	// public.lower(text)). pg_catalog is searched first, so DROP FUNCTION or
	// DROP PROCEDURE with the bare name resolves to the built-in: drops of
	// these names stay schema-qualified (issue #790).
	ShadowedFunctions []string `json:"shadowed_functions,omitempty"`
}

// Schema represents a single database schema (namespace)
type Schema struct {
	// Owner ACL entries are only used to recognize satisfied GRANTs.
	// They are never dumped, fingerprinted or revoked on omission.
	ownerGrants map[string][]string
	// Tables of the target that belong to a role other than the session's.
	// Never dumped or fingerprinted, like ownerGrants.
	otherTableOwners map[string]string

	Name string `json:"name"`
	// Owner is the schema's owner. On a target it is read only when ownership
	// is managed ([schema] owner); on the desired state it is that setting, and
	// empty means ownership is not compared.
	Owner string `json:"owner"`
	// DatabaseOwner is the owner of the database the schema is in, read with
	// Owner: a schema owned by pg_database_owner follows it.
	DatabaseOwner string `json:"database_owner,omitempty"`
	// Note: Indexes, Triggers, and RLS Policies are stored at table level (Table.Indexes, Table.Triggers, Table.Policies)
	Tables                   map[string]*Table          `json:"tables"`                               // table_name -> Table
	Views                    map[string]*View           `json:"views"`                                // view_name -> View
	Functions                map[string]*Function       `json:"functions"`                            // function_name -> Function
	Procedures               map[string]*Procedure      `json:"procedures"`                           // procedure_name -> Procedure
	Aggregates               map[string]*Aggregate      `json:"aggregates"`                           // "name(arguments)" -> Aggregate (keyed by signature for overloading)
	Sequences                map[string]*Sequence       `json:"sequences"`                            // sequence_name -> Sequence
	Types                    map[string]*Type           `json:"types"`                                // type_name -> Type
	DefaultPrivileges        []*DefaultPrivilege        `json:"default_privileges,omitempty"`         // Default privileges for future objects
	Privileges               []*Privilege               `json:"privileges,omitempty"`                 // Explicit privilege grants on objects
	ColumnPrivileges         []*ColumnPrivilege         `json:"column_privileges,omitempty"`          // Column-level privilege grants
	RevokedDefaultPrivileges []*RevokedDefaultPrivilege `json:"revoked_default_privileges,omitempty"` // Explicit revokes of default PUBLIC privileges
	mu                       sync.RWMutex               // Protects concurrent access to all maps
}

// LikeClause represents a LIKE clause in CREATE TABLE statement
type LikeClause struct {
	SourceSchema string `json:"source_schema"`
	SourceTable  string `json:"source_table"`
	Options      string `json:"options"` // e.g., "INCLUDING ALL" or "INCLUDING DEFAULTS EXCLUDING INDEXES"
}

// Table represents a database table
type Table struct {
	Schema            string                 `json:"schema"`
	Name              string                 `json:"name"`
	Owner             string                 `json:"owner,omitempty"`       // owner for dumping default privilege exceptions
	Type              TableType              `json:"type"`                  // BASE_TABLE, VIEW, etc.
	IsExternal        bool                   `json:"is_external,omitempty"` // True if table is externally managed (e.g., in ignored schemas)
	Columns           []*Column              `json:"columns"`
	Constraints       map[string]*Constraint `json:"constraints"` // constraint_name -> Constraint
	Indexes           map[string]*Index      `json:"indexes"`     // index_name -> Index
	Triggers          map[string]*Trigger    `json:"triggers"`    // trigger_name -> Trigger
	RLSEnabled        bool                   `json:"rls_enabled"`
	RLSForced         bool                   `json:"rls_forced"`
	Policies          map[string]*RLSPolicy  `json:"policies"` // policy_name -> RLSPolicy
	Dependencies      []TableDependency      `json:"dependencies"`
	Comment           string                 `json:"comment,omitempty"`
	IsPartitioned     bool                   `json:"is_partitioned"`
	PartitionStrategy string                 `json:"partition_strategy,omitempty"`  // RANGE, LIST, HASH
	PartitionKey      string                 `json:"partition_key,omitempty"`       // Columns and expressions used for partitioning, with collations and operator classes
	PartitionOf       string                 `json:"partition_of,omitempty"`        // Parent table name (partition children)
	PartitionOfSchema string                 `json:"partition_of_schema,omitempty"` // Parent table schema (partition children)
	PartitionBound    string                 `json:"partition_bound,omitempty"`     // Partition bound expression (e.g. "FOR VALUES IN (1, 2)" or "DEFAULT")
	LikeClauses       []LikeClause           `json:"like_clauses,omitempty"`        // LIKE clauses in CREATE TABLE
	Unlogged          bool                   `json:"unlogged,omitempty"`            // True for UNLOGGED tables
	StorageParameters []string               `json:"storage_parameters,omitempty"`  // Explicit table and toast.* options, sorted by name.
	// AllConstraintNames records every constraint name present on the table in
	// the database, including constraints not represented in the IR (NOT NULL
	// constraints on PG18+, redundant CHECK (col IS NOT NULL) constraints,
	// ignored constraints). Online rewrites consult it to pick collision-free
	// names for the constraints they create. Derived state, not part of the
	// schema definition, so it is excluded from serialization (and thereby
	// from fingerprints and plan JSON).
	AllConstraintNames map[string]bool `json:"-"`
	// PartitionParentColumns holds comparison metadata when a partition's
	// parent is outside the managed IR, e.g. an extension member. It preserves
	// child DEFAULT/NOT NULL overrides without managing or fingerprinting the
	// parent itself.
	PartitionParentColumns []*Column `json:"-"`
	// AllPartitionChildren records catalog children, including ignored or external
	// tables. Creation planning uses this metadata to identify complete hierarchies.
	AllPartitionChildren []TableDependency `json:"-"`
	// InheritedConstraints maps a parent constraint name to the name PostgreSQL
	// gave this partition's copy of it, for PRIMARY KEY, UNIQUE and FOREIGN KEY
	// constraints. The copies are not managed constraints; creation planning
	// uses the names to recreate them explicitly so a generated copy cannot
	// take a standalone index's name (issue #653), and partition detachment
	// uses them to reconcile the copies the child keeps (issue #639).
	// Inspection metadata, excluded from serialization and fingerprints.
	InheritedConstraints map[string]string `json:"-"`
	// InheritedConstraintComments maps the name of such a copy to the comment
	// set on it. PostgreSQL does not propagate a parent constraint's comment to
	// the copies, so each carries its own (issue #674). Unlike the names, the
	// comments are managed state and take part in fingerprints.
	InheritedConstraintComments map[string]string `json:"inherited_constraint_comments,omitempty"`
	// Inherits lists the parents of a regular inheritance child
	// (CREATE TABLE ... INHERITS), in inhseqno order. Empty for partitions,
	// which record their parent in PartitionOf instead.
	Inherits []TableRef `json:"inherits,omitempty"`
	// AllInheritanceChildren records the catalog's inheritance children of
	// this table, including ignored or external ones. Inspection metadata,
	// excluded from serialization and fingerprints.
	AllInheritanceChildren []TableDependency `json:"-"`
	// MergedInheritedChecks names the CHECK constraints this inheritance
	// child shares with a parent and also declares itself (conislocal); they
	// are left out of Constraints like other shared checks but survive the
	// parent's DROP CONSTRAINT as local constraints. Inspection metadata,
	// excluded from serialization and fingerprints.
	MergedInheritedChecks map[string]bool `json:"-"`
	// DataManaged marks tables whose rows belong to the desired state.
	// These fields are inspection metadata and stay out of schema JSON.
	DataManaged bool `json:"-"`
	// IgnoredDataColumns names the columns of this table that [data]
	// ignore_columns says to leave alone, in position order. They are not part
	// of DataColumns, so their values are never read.
	IgnoredDataColumns []string `json:"-"`
	// Rows holds the rows of a DataManaged table, ordered by primary key, with
	// one value per column of DataColumns. Nil when the rows were not read:
	// the table is not DataManaged, or it has no primary key to order by.
	Rows []*Row `json:"-"`
	// KeyFromSequence records whether a key was supplied by a serial or
	// identity sequence while loading the desired state.
	KeyFromSequence bool `json:"-"`
	// IncomingForeignKeys records actions that can change other rows when
	// this table is updated or deleted. Only target inspection reads them.
	IncomingForeignKeys []*IncomingForeignKey `json:"-"`
}

// TableRef identifies a table within a schema.
type TableRef struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

// Column represents a table column
type Column struct {
	Name          string    `json:"name"`
	Position      int       `json:"position"` // ordinal_position
	DataType      string    `json:"data_type"`
	IsNullable    bool      `json:"is_nullable"`
	DefaultValue  *string   `json:"default_value,omitempty"`
	MaxLength     *int      `json:"max_length,omitempty"`
	Precision     *int      `json:"precision,omitempty"`
	Scale         *int      `json:"scale,omitempty"`
	Comment       string    `json:"comment,omitempty"`
	Identity      *Identity `json:"identity,omitempty"`
	GeneratedExpr *string   `json:"generated_expr,omitempty"` // Expression for generated columns
	IsGenerated   bool      `json:"is_generated,omitempty"`   // True if this is a generated column
	GeneratedKind string    `json:"generated_kind,omitempty"` // "s" for STORED, "v" for VIRTUAL (PG18+)
	// Collation is the column's explicit collation, already quoted and
	// schema-qualified unless it lives in pg_catalog (e.g. "C", public.my_coll).
	// Empty when the column uses its data type's default collation (issue #593).
	Collation string `json:"collation,omitempty"`
	// InvalidNotNullConstraint is the name of a NOT NULL constraint on this
	// column that was added NOT VALID and has not been validated yet (PG18+).
	// The column already reads as NOT NULL (attnotnull is set), so without this
	// the pending VALIDATE CONSTRAINT would be invisible to the diff (issue #564).
	// Only ever set on the current state; a freshly created desired state has no
	// invalid constraints.
	InvalidNotNullConstraint string `json:"invalid_not_null_constraint,omitempty"`
	// IsInherited is true for a column the table shares with an inheritance
	// parent (attinhcount > 0), whether purely inherited or also declared in
	// the child and merged with the parent's definition. Such a column is not
	// printed in CREATE TABLE ... INHERITS: its type follows the parent, and
	// the DEFAULT and NOT NULL the child sets on it are rendered as ALTER
	// TABLE ONLY child ALTER COLUMN. Set only on INHERITS children;
	// partitions leave it false.
	IsInherited bool `json:"inherited,omitempty"`
	// IsMergedInherited is true for an inherited column the table also
	// declares itself (attislocal): it survives the parent's DROP COLUMN as
	// a local column, so the child must drop it on its own. Inspection
	// metadata, excluded from serialization and fingerprints.
	IsMergedInherited bool `json:"-"`
	// IsLocalNotNull is true when the table declares the column's NOT NULL
	// itself (PostgreSQL 18+, where NOT NULL is a constraint with conislocal),
	// so it survives a parent's DROP NOT NULL. Set only on INHERITS children.
	// Inspection metadata, excluded from serialization and fingerprints.
	IsLocalNotNull bool `json:"-"`
	// IsSerial is true when the column was created with the SERIAL shorthand:
	// its default is nextval() on a sequence that is owned by this column
	// (pg_depend) and that carries PostgreSQL's default <table>_<column>_seq
	// name. Only such columns may be rendered back as SERIAL; a column that
	// merely references a shared or custom-named sequence keeps its explicit
	// DEFAULT (issue #573). Derived during normalization, not serialized.
	IsSerial bool `json:"-"`
	// DefaultFromOtherSchema is true when the default draws from a sequence of
	// another schema than the table's. Normalization drops the schema from the
	// default, so the text alone does not say. Not serialized.
	DefaultFromOtherSchema bool `json:"-"`
}

// Identity represents PostgreSQL identity column configuration
type Identity struct {
	Generation string `json:"generation,omitempty"` // "ALWAYS" or "BY DEFAULT"
	Start      *int64 `json:"start,omitempty"`
	Increment  *int64 `json:"increment,omitempty"`
	Maximum    *int64 `json:"maximum,omitempty"`
	Minimum    *int64 `json:"minimum,omitempty"`
	Cache      *int64 `json:"cache,omitempty"`
	Cycle      bool   `json:"cycle,omitempty"`
}

// TableType represents different types of table objects
type TableType string

const (
	TableTypeBase TableType = "BASE_TABLE"
	TableTypeView TableType = "VIEW"
	TableTypeTemp TableType = "TEMPORARY"
)

// DependencyType represents different types of database object dependencies
type DependencyType string

const (
	DependencyTypeTable    DependencyType = "TABLE"
	DependencyTypeView     DependencyType = "VIEW"
	DependencyTypeFunction DependencyType = "FUNCTION"
	DependencyTypeSequence DependencyType = "SEQUENCE"
)

// TableDependency represents a dependency between database objects
type TableDependency struct {
	Schema string         `json:"schema"`
	Name   string         `json:"name"`
	Type   DependencyType `json:"type"`
}

// View represents a database view
type View struct {
	Schema         string              `json:"schema"`
	Name           string              `json:"name"`
	Owner          string              `json:"owner,omitempty"` // owner for dumping default privilege exceptions
	Definition     string              `json:"definition"`
	Columns        []string            `json:"columns,omitempty"` // Ordered list of output column names
	ColumnTypes    []string            `json:"-"`                 // Formatted type per column, parallel to Columns; derived from Definition, so kept out of JSON and the fingerprint
	Options        []string            `json:"options,omitempty"` // View options (e.g., "security_invoker=true", "security_barrier=true")
	Comment        string              `json:"comment,omitempty"`
	ColumnComments map[string]string   `json:"column_comments,omitempty"` // Column name -> comment, for commented columns only
	Materialized   bool                `json:"materialized,omitempty"`
	Indexes        map[string]*Index   `json:"indexes,omitempty"`  // For materialized views only
	Triggers       map[string]*Trigger `json:"triggers,omitempty"` // For INSTEAD OF triggers on views
}

// Function represents a database function
type Function struct {
	Schema              string       `json:"schema"`
	Name                string       `json:"name"`
	Owner               string       `json:"owner,omitempty"` // owner for dumping default privilege exceptions
	Definition          string       `json:"definition"`
	QualifiedDefinition string       `json:"-"` // SQL-standard body with fully qualified references, used for comparison
	ReturnType          string       `json:"return_type"`
	Language            string       `json:"language"`
	Parameters          []*Parameter `json:"parameters,omitempty"`
	IdentityArguments   string       `json:"-"` // pg_get_function_identity_arguments form, qualified as privileges name functions; derived from Parameters, so kept out of JSON
	Comment             string       `json:"comment,omitempty"`
	Volatility          string       `json:"volatility,omitempty"`          // IMMUTABLE, STABLE, VOLATILE
	IsStrict            bool         `json:"is_strict,omitempty"`           // STRICT or null behavior
	IsSecurityDefiner   bool         `json:"is_security_definer,omitempty"` // SECURITY DEFINER
	IsLeakproof         bool         `json:"is_leakproof,omitempty"`        // LEAKPROOF
	Parallel            string       `json:"parallel,omitempty"`            // SAFE, UNSAFE, RESTRICTED
	Cost                string       `json:"cost,omitempty"`                // COST n planner estimate; empty when default (DefaultCost)
	Rows                string       `json:"rows,omitempty"`                // ROWS n planner estimate of a set-returning function; empty when default (1000) or not set-returning
	SetConfig           []string     `json:"set_config,omitempty"`          // SET clauses from pg_proc.proconfig (e.g., "search_path=public", "TimeZone=UTC")
	Dependencies        []string     `json:"dependencies,omitempty"`        // Function keys (name(args)) this function depends on
	TypeDependencies    []string     `json:"-"`                             // schema.name of the types this function depends on per pg_depend (signature, SQL-standard body, defaults); ordering data, kept out of the fingerprint
}

// DefaultCost returns the COST PostgreSQL gives the function when none is
// specified: 1 for C and internal functions, 100 for every other language.
func (f *Function) DefaultCost() string {
	switch strings.ToLower(f.Language) {
	case "c", "internal":
		return "1"
	default:
		return "100"
	}
}

// GetArguments returns the function arguments string (types only) for function identification.
// This is built dynamically from the Parameters array to ensure it uses normalized types.
// Per PostgreSQL DROP FUNCTION syntax, only input parameters are included (IN, INOUT, VARIADIC).
func (f *Function) GetArguments() string {
	return getInputParameterTypes(f.Parameters)
}

// getInputParameterTypes extracts input parameter types from a parameter list.
// Per PostgreSQL DROP FUNCTION/PROCEDURE syntax, only input parameters are included
// (IN, INOUT, VARIADIC). OUT and TABLE mode parameters are excluded as they're part
// of the return signature.
func getInputParameterTypes(params []*Parameter) string {
	if len(params) == 0 {
		return ""
	}

	var argTypes []string
	for _, param := range params {
		if isInputParameter(param.Mode) {
			argTypes = append(argTypes, param.DataType)
		}
	}

	return strings.Join(argTypes, ", ")
}

// isInputParameter returns true if the parameter mode represents an input parameter.
// PostgreSQL DROP FUNCTION/PROCEDURE syntax only includes input parameters.
func isInputParameter(mode string) bool {
	return mode == "" || mode == "IN" || mode == "INOUT" || mode == "VARIADIC"
}

// Parameter represents a function parameter
type Parameter struct {
	Name         string  `json:"name"`
	DataType     string  `json:"data_type"`
	Mode         string  `json:"mode"` // IN, OUT, INOUT
	Position     int     `json:"position"`
	DefaultValue *string `json:"default_value,omitempty"`
}

// Sequence represents a database sequence
type Sequence struct {
	Schema        string `json:"schema"`
	Name          string `json:"name"`
	Owner         string `json:"owner,omitempty"` // owner for dumping default privilege exceptions
	DataType      string `json:"data_type"`
	StartValue    int64  `json:"start_value"`
	MinValue      *int64 `json:"min_value,omitempty"`
	MaxValue      *int64 `json:"max_value,omitempty"`
	Increment     int64  `json:"increment"`
	CycleOption   bool   `json:"cycle_option"`
	Cache         *int64 `json:"cache,omitempty"`
	OwnedByTable  string `json:"owned_by_table,omitempty"`
	OwnedByColumn string `json:"owned_by_column,omitempty"`
	Comment       string `json:"comment,omitempty"`
}

// Constraint represents a table constraint
type Constraint struct {
	// BackingIndex identifies the index created by this constraint. Inspection
	// records it for attached indexes; it does not change constraint generation.
	BackingIndex        *IndexRef           `json:"-"`
	Schema              string              `json:"schema"`
	Table               string              `json:"table"`
	Name                string              `json:"name"`
	Type                ConstraintType      `json:"type"`
	Columns             []*ConstraintColumn `json:"columns"`
	IncludeColumns      []string            `json:"include_columns,omitempty"` // Ordered non-key columns of the backing index
	ReferencedSchema    string              `json:"referenced_schema,omitempty"`
	ReferencedTable     string              `json:"referenced_table,omitempty"`
	ReferencedColumns   []*ConstraintColumn `json:"referenced_columns,omitempty"`
	CheckClause         string              `json:"check_clause,omitempty"`
	ExclusionDefinition string              `json:"exclusion_definition,omitempty"` // Full EXCLUDE definition from pg_get_constraintdef()
	DeleteRule          string              `json:"delete_rule,omitempty"`
	DeleteSetColumns    []string            `json:"delete_set_columns,omitempty"` // PG15+: column list of ON DELETE SET NULL/SET DEFAULT (confdelsetcols)
	UpdateRule          string              `json:"update_rule,omitempty"`
	MatchFull           bool                `json:"match_full,omitempty"` // FOREIGN KEY ... MATCH FULL (confmatchtype = 'f')
	Deferrable          bool                `json:"deferrable,omitempty"`
	InitiallyDeferred   bool                `json:"initially_deferred,omitempty"`
	IsValid             bool                `json:"is_valid,omitempty"`
	NoInherit           bool                `json:"no_inherit,omitempty"`         // CHECK constraint NO INHERIT modifier
	IsTemporal          bool                `json:"is_temporal,omitempty"`        // PG18: temporal constraint (WITHOUT OVERLAPS on PK/UNIQUE, PERIOD on FK)
	NullsNotDistinct    bool                `json:"nulls_not_distinct,omitempty"` // PG15+: UNIQUE constraint treats NULLs as not distinct
	Comment             string              `json:"comment,omitempty"`
}

// ConstraintColumn represents a column within a constraint with its position
type ConstraintColumn struct {
	Name     string `json:"name"`
	Position int    `json:"position"` // ordinal_position within the constraint
}

// ConstraintType represents different types of database constraints
type ConstraintType string

const (
	ConstraintTypePrimaryKey ConstraintType = "PRIMARY_KEY"
	ConstraintTypeUnique     ConstraintType = "UNIQUE"
	ConstraintTypeForeignKey ConstraintType = "FOREIGN_KEY"
	ConstraintTypeCheck      ConstraintType = "CHECK"
	ConstraintTypeExclusion  ConstraintType = "EXCLUSION"
)

// IndexRef identifies an index within a schema.
type IndexRef struct {
	Schema string
	Name   string
}

// Index represents a database index
type Index struct {
	Schema            string         `json:"schema"`
	Table             string         `json:"table"`
	Name              string         `json:"name"`
	Type              IndexType      `json:"type"`
	Method            string         `json:"method"` // btree, hash, gin, gist, etc.
	Columns           []*IndexColumn `json:"columns"`
	IncludeColumns    []string       `json:"include_columns,omitempty"`    // INCLUDE columns (non-key)
	IsPartial         bool           `json:"is_partial"`                   // has a WHERE clause
	IsExpression      bool           `json:"is_expression"`                // functional/expression index
	Where             string         `json:"where,omitempty"`              // partial index condition
	NullsNotDistinct  bool           `json:"nulls_not_distinct,omitempty"` // NULLS NOT DISTINCT (PG15+)
	IsPartitioned     bool           `json:"is_partitioned,omitempty"`     // index target is a partitioned parent (relkind 'p')
	ParentIndex       string         `json:"parent_index,omitempty"`       // attached parent index, empty for unattached indexes
	ParentIndexSchema string         `json:"parent_index_schema,omitempty"`
	StorageParameters []string       `json:"storage_parameters,omitempty"` // WITH (fillfactor=100, ...)
	Comment           string         `json:"comment,omitempty"`
	// IsValid mirrors pg_index.indisvalid. A failed CREATE INDEX CONCURRENTLY
	// leaves an invalid index behind; the plan must never adopt one as the
	// finished candidate of an online rewrite. Inspection metadata only, not
	// part of the managed schema or its fingerprint.
	IsValid bool `json:"-"`
	// AttachedPartitions records catalog attachments, including ignored children.
	// Dump validation uses it to detect excluded dependencies. It is inspection
	// metadata, not part of the managed schema or its fingerprint.
	AttachedPartitions []IndexRef `json:"-"`
}

// IndexColumn represents a column within an index
type IndexColumn struct {
	Name      string `json:"name"`
	Position  int    `json:"position"`
	Direction string `json:"direction,omitempty"`  // ASC, DESC
	NullOrder string `json:"null_order,omitempty"` // NULLS FIRST, NULLS LAST (only when non-default)
	Operator  string `json:"operator,omitempty"`   // operator class with its parameters, e.g. gist_trgm_ops (siglen='32')
	Collation string `json:"collation,omitempty"`  // explicit collation, quoted, schema-qualified unless in pg_catalog (only when it differs from the column's)
}

// IndexType represents different types of database indexes
type IndexType string

const (
	IndexTypeRegular IndexType = "REGULAR"
	IndexTypePrimary IndexType = "PRIMARY"
	IndexTypeUnique  IndexType = "UNIQUE"
)

// Trigger represents a database trigger
type Trigger struct {
	Schema            string              `json:"schema"`
	Table             string              `json:"table"`
	Name              string              `json:"name"`
	Timing            TriggerTiming       `json:"timing"`                   // BEFORE, AFTER, INSTEAD OF
	Events            []TriggerEvent      `json:"events"`                   // INSERT, UPDATE, DELETE
	UpdateColumns     []string            `json:"update_columns,omitempty"` // Column names for UPDATE OF
	Level             TriggerLevel        `json:"level"`                    // ROW, STATEMENT
	Function          string              `json:"function"`
	Condition         string              `json:"condition,omitempty"` // WHEN condition
	Comment           string              `json:"comment,omitempty"`
	IsConstraint      bool                `json:"is_constraint,omitempty"`      // Whether this is a constraint trigger
	Deferrable        bool                `json:"deferrable,omitempty"`         // Can be deferred until end of transaction
	InitiallyDeferred bool                `json:"initially_deferred,omitempty"` // Whether deferred by default
	OldTable          string              `json:"old_table,omitempty"`          // REFERENCING OLD TABLE AS name
	NewTable          string              `json:"new_table,omitempty"`          // REFERENCING NEW TABLE AS name
	EnabledState      TriggerEnabledState `json:"enabled_state,omitempty"`      // pg_trigger.tgenabled; omitted = enabled on origin (Postgres default)
}

// TriggerEnabledState represents when a trigger fires (pg_trigger.tgenabled)
type TriggerEnabledState string

const (
	TriggerEnabledOrigin   TriggerEnabledState = ""         // tgenabled='O': ENABLE TRIGGER (Postgres default)
	TriggerEnabledDisabled TriggerEnabledState = "DISABLED" // tgenabled='D': DISABLE TRIGGER
	TriggerEnabledReplica  TriggerEnabledState = "REPLICA"  // tgenabled='R': ENABLE REPLICA TRIGGER
	TriggerEnabledAlways   TriggerEnabledState = "ALWAYS"   // tgenabled='A': ENABLE ALWAYS TRIGGER
)

// TriggerTiming represents the timing of trigger execution
type TriggerTiming string

const (
	TriggerTimingBefore    TriggerTiming = "BEFORE"
	TriggerTimingAfter     TriggerTiming = "AFTER"
	TriggerTimingInsteadOf TriggerTiming = "INSTEAD OF"
)

// TriggerEvent represents the event that triggers the trigger
type TriggerEvent string

const (
	TriggerEventInsert   TriggerEvent = "INSERT"
	TriggerEventUpdate   TriggerEvent = "UPDATE"
	TriggerEventDelete   TriggerEvent = "DELETE"
	TriggerEventTruncate TriggerEvent = "TRUNCATE"
)

// TriggerLevel represents the level at which the trigger fires
type TriggerLevel string

const (
	TriggerLevelRow       TriggerLevel = "ROW"
	TriggerLevelStatement TriggerLevel = "STATEMENT"
)

// RLSPolicy represents a Row Level Security policy
type RLSPolicy struct {
	Schema     string        `json:"schema"`
	Table      string        `json:"table"`
	Name       string        `json:"name"`
	Command    PolicyCommand `json:"command"` // SELECT, INSERT, UPDATE, DELETE, ALL
	Permissive bool          `json:"permissive"`
	Roles      []string      `json:"roles,omitempty"`
	Using      string        `json:"using,omitempty"`      // USING expression
	WithCheck  string        `json:"with_check,omitempty"` // WITH CHECK expression
	Comment    string        `json:"comment,omitempty"`
}

// PolicyCommand represents the command for which the policy applies
type PolicyCommand string

const (
	PolicyCommandAll    PolicyCommand = "ALL"
	PolicyCommandSelect PolicyCommand = "SELECT"
	PolicyCommandInsert PolicyCommand = "INSERT"
	PolicyCommandUpdate PolicyCommand = "UPDATE"
	PolicyCommandDelete PolicyCommand = "DELETE"
)

// TypeKind represents the kind of PostgreSQL type
type TypeKind string

const (
	TypeKindEnum      TypeKind = "ENUM"
	TypeKindComposite TypeKind = "COMPOSITE"
	TypeKindDomain    TypeKind = "DOMAIN"
	TypeKindRange     TypeKind = "RANGE"
)

// TypeColumn represents a column in a composite type
type TypeColumn struct {
	Name     string `json:"name"`
	DataType string `json:"data_type"`
	Position int    `json:"position"`
}

// DomainConstraint represents a constraint on a domain
type DomainConstraint struct {
	Name       string `json:"name"`
	Definition string `json:"definition"` // without the NOT VALID suffix; see NotValid
	// NotValid is set when the constraint was added NOT VALID and has not been
	// validated (pg_constraint.convalidated is false). CREATE DOMAIN does not
	// accept NOT VALID, so such a constraint is added by ALTER DOMAIN after
	// the domain is created (issue #789).
	NotValid bool `json:"not_valid,omitempty"`
}

// Type represents a PostgreSQL user-defined type
type Type struct {
	Schema      string              `json:"schema"`
	Name        string              `json:"name"`
	Owner       string              `json:"owner,omitempty"` // owner for dumping default privilege exceptions
	Kind        TypeKind            `json:"kind"`
	Comment     string              `json:"comment,omitempty"`
	EnumValues  []string            `json:"enum_values,omitempty"` // For ENUM types
	Columns     []*TypeColumn       `json:"columns,omitempty"`     // For composite types
	BaseType    string              `json:"base_type,omitempty"`   // For DOMAIN types
	NotNull     bool                `json:"not_null,omitempty"`    // For DOMAIN types
	Default     string              `json:"default,omitempty"`     // For DOMAIN types
	Constraints []*DomainConstraint `json:"constraints,omitempty"` // For DOMAIN types

	// Range types (Kind == TypeKindRange). Subtype follows the domain BaseType
	// convention: format_type for pg_catalog types, otherwise quote_ident-qualified,
	// with the target-schema prefix stripped at render time. Function references
	// follow the aggregate convention: bare when in the type's own schema,
	// qualified otherwise, emitted verbatim. SubtypeOpclass and Collation are
	// empty when they are the subtype's defaults, matching what pg_dump prints.
	// MultirangeTypeName is always populated by the inspector (bare when it lives
	// in the range's schema); the renderer prints it only when it differs from
	// the PostgreSQL default.
	//
	// For domains (Kind == TypeKindDomain), Collation is the domain's explicit
	// collation, already quoted and schema-qualified unless it lives in
	// pg_catalog. Empty when the domain uses its base type's default collation
	// (issue #731), mirroring the column rule from issue #593.
	Subtype            string `json:"subtype,omitempty"`
	SubtypeOpclass     string `json:"subtype_opclass,omitempty"`
	Collation          string `json:"collation,omitempty"`
	Canonical          string `json:"canonical,omitempty"`
	SubtypeDiff        string `json:"subtype_diff,omitempty"`
	MultirangeTypeName string `json:"multirange_type_name,omitempty"`
}

// Aggregate represents a database aggregate function.
//
// Support-function references (TransitionFunction, FinalFunction, ...) are stored
// pre-quoted and schema-qualified only when they live in a different schema than the
// aggregate itself (see GetAggregatesForSchema). They are therefore emitted verbatim in
// the generated DDL and need no schema normalization.
type Aggregate struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Arguments  string `json:"arguments,omitempty"` // identity arg types (for DROP/COMMENT and the overload key)
	Signature  string `json:"signature,omitempty"` // full arg list incl. ORDER BY for ordered-set (for CREATE)
	Kind       string `json:"kind,omitempty"`      // 'n' normal, 'o' ordered-set, 'h' hypothetical-set
	ReturnType string `json:"return_type"`
	Parallel   string `json:"parallel,omitempty"` // 's' safe, 'r' restricted, 'u' unsafe (default)

	// Transition (state) function and state value
	TransitionFunction string `json:"transition_function"`
	StateType          string `json:"state_type"`
	StateSpace         int    `json:"state_space,omitempty"`
	// InitialCondition is a pointer so a genuine NULL agginitval (nil) is distinct from
	// an explicit empty-string initial condition (INITCOND = ''), which are semantically
	// different in PostgreSQL.
	InitialCondition *string `json:"initial_condition,omitempty"`

	// Final function
	FinalFunction   string `json:"final_function,omitempty"`
	FinalFuncExtra  bool   `json:"final_func_extra,omitempty"`
	FinalFuncModify string `json:"final_func_modify,omitempty"` // 'r' read_only (default), 's' shareable, 'w' read_write

	// Parallel-aggregation support functions
	CombineFunction  string `json:"combine_function,omitempty"`
	SerialFunction   string `json:"serial_function,omitempty"`
	DeserialFunction string `json:"deserial_function,omitempty"`

	// Moving-aggregate support functions and state
	MTransitionFunction    string  `json:"mtransition_function,omitempty"`
	MInvTransitionFunction string  `json:"minv_transition_function,omitempty"`
	MStateType             string  `json:"mstate_type,omitempty"`
	MStateSpace            int     `json:"mstate_space,omitempty"`
	MFinalFunction         string  `json:"mfinal_function,omitempty"`
	MFinalFuncExtra        bool    `json:"mfinal_func_extra,omitempty"`
	MFinalFuncModify       string  `json:"mfinal_func_modify,omitempty"`
	MInitialCondition      *string `json:"minitial_condition,omitempty"` // pointer: nil NULL vs explicit '' (see InitialCondition)

	// Sort operator (preformatted as OPERATOR(...); only meaningful for normal aggregates)
	SortOperator string `json:"sort_operator,omitempty"`

	Comment string `json:"comment,omitempty"`

	// ArgumentTypes is the argument types alone, as privileges name the
	// aggregate: GRANT ... ON FUNCTION takes no ORDER BY and no argument names.
	ArgumentTypes string `json:"-"`
	Owner         string `json:"owner,omitempty"` // owner for dumping default privilege exceptions
}

// Procedure represents a database procedure
type Procedure struct {
	Schema              string       `json:"schema"`
	Name                string       `json:"name"`
	Owner               string       `json:"owner,omitempty"` // owner for dumping default privilege exceptions
	Definition          string       `json:"definition"`
	QualifiedDefinition string       `json:"-"` // SQL-standard body with fully qualified references, used for comparison
	Language            string       `json:"language"`
	IdentityArguments   string       `json:"-"`                             // pg_get_function_identity_arguments as used by procedure privileges
	IsSecurityDefiner   bool         `json:"is_security_definer,omitempty"` // SECURITY DEFINER
	SetConfig           []string     `json:"set_config,omitempty"`          // SET clauses from pg_proc.proconfig
	Parameters          []*Parameter `json:"parameters,omitempty"`
	Comment             string       `json:"comment,omitempty"`
}

// GetArguments returns the procedure arguments string (types only) for procedure identification.
// This is built dynamically from the Parameters array to ensure it uses normalized types.
// Per PostgreSQL DROP PROCEDURE syntax, only input parameters are included (IN, INOUT, VARIADIC).
func (p *Procedure) GetArguments() string {
	return getInputParameterTypes(p.Parameters)
}

// DefaultPrivilegeObjectType represents the object type for default privileges
type DefaultPrivilegeObjectType string

const (
	DefaultPrivilegeObjectTypeTables    DefaultPrivilegeObjectType = "TABLES"
	DefaultPrivilegeObjectTypeSequences DefaultPrivilegeObjectType = "SEQUENCES"
	DefaultPrivilegeObjectTypeFunctions DefaultPrivilegeObjectType = "FUNCTIONS"
	DefaultPrivilegeObjectTypeTypes     DefaultPrivilegeObjectType = "TYPES"
)

// DefaultPrivilege represents an ALTER DEFAULT PRIVILEGES setting
type DefaultPrivilege struct {
	OwnerRole       string                     `json:"owner_role"`        // Role that owns the default privilege
	ObjectType      DefaultPrivilegeObjectType `json:"object_type"`       // TABLES, SEQUENCES, FUNCTIONS, TYPES
	Grantee         string                     `json:"grantee"`           // Role name or "PUBLIC"
	Privileges      []string                   `json:"privileges"`        // SELECT, INSERT, UPDATE, etc.
	WithGrantOption bool                       `json:"with_grant_option"` // Can grantee grant to others?
}

// GetObjectName returns a unique identifier for the default privilege
func (d *DefaultPrivilege) GetObjectName() string {
	return d.OwnerRole + ":" + string(d.ObjectType) + ":" + d.Grantee
}

// PrivilegeObjectType represents the object type for explicit privilege grants
type PrivilegeObjectType string

const (
	PrivilegeObjectTypeAggregate PrivilegeObjectType = "AGGREGATE"
	PrivilegeObjectTypeTable     PrivilegeObjectType = "TABLE"
	PrivilegeObjectTypeView      PrivilegeObjectType = "VIEW"
	PrivilegeObjectTypeSequence  PrivilegeObjectType = "SEQUENCE"
	PrivilegeObjectTypeFunction  PrivilegeObjectType = "FUNCTION"
	PrivilegeObjectTypeProcedure PrivilegeObjectType = "PROCEDURE"
	PrivilegeObjectTypeType      PrivilegeObjectType = "TYPE"
)

// Privilege represents an explicit privilege grant on a schema object
type Privilege struct {
	// Owner scopes inherited grants when comparing database-wide defaults.
	Owner           string              `json:"owner,omitempty"`
	ObjectType      PrivilegeObjectType `json:"object_type"`
	ObjectName      string              `json:"object_name"`       // table name or function signature
	Grantee         string              `json:"grantee"`           // role name or "PUBLIC"
	Privileges      []string            `json:"privileges"`        // [SELECT, INSERT, UPDATE, ...] or [EXECUTE] or [USAGE]
	WithGrantOption bool                `json:"with_grant_option"` // Can grantee grant to others?
}

// GetObjectKey returns a unique identifier for the privilege (object + grantee)
// Note: This intentionally excludes WithGrantOption so that privilege modifications
// (e.g., adding or removing GRANT OPTION) are detected as modifications, not as
// separate add/drop operations.
func (p *Privilege) GetObjectKey() string {
	return string(p.ObjectType) + ":" + p.ObjectName + ":" + p.Grantee
}

// HasOwnerGrant reports whether the object's own ACL already covers a
// requested grant. The owner always has the grant option.
func (s *Schema) HasOwnerGrant(p *Privilege) bool {
	if s == nil || len(s.ownerGrants) == 0 {
		return false
	}
	held := s.ownerGrants[p.GetObjectKey()]
	for _, priv := range p.Privileges {
		if !slices.Contains(held, priv) {
			return false
		}
	}
	return true
}

// OtherTableOwner returns the owner of a table on the target that belongs to
// a role other than the one inspecting it, and "" for any other table.
func (s *Schema) OtherTableOwner(table string) string {
	if s == nil {
		return ""
	}
	return s.otherTableOwners[table]
}

// GetFullKey returns a unique identifier including WithGrantOption.
// Use this when you need to distinguish between the same privilege with different grant options.
func (p *Privilege) GetFullKey() string {
	grantOption := "0"
	if p.WithGrantOption {
		grantOption = "1"
	}
	return string(p.ObjectType) + ":" + p.ObjectName + ":" + p.Grantee + ":" + grantOption
}

// GetObjectName returns the object name for the privilege
func (p *Privilege) GetObjectName() string {
	return p.ObjectName
}

// RevokedDefaultPrivilege represents an explicit revoke of a default PUBLIC privilege
// This is used to track when default PUBLIC grants (e.g., EXECUTE on functions) are revoked
type RevokedDefaultPrivilege struct {
	// A routine or type owned by another role may have been transferred
	// after creation, including by older versions of pgschema.
	OtherOwner bool                `json:"-"`
	Owner      string              `json:"owner,omitempty"`
	ObjectType PrivilegeObjectType `json:"object_type"`
	ObjectName string              `json:"object_name"` // function signature or type name
	Privileges []string            `json:"privileges"`  // [EXECUTE] or [USAGE]
}

// IsRoutine reports whether the type is one whose privileges name the object
// by a signature: a function, a procedure or an aggregate.
func (t PrivilegeObjectType) IsRoutine() bool {
	return t == PrivilegeObjectTypeFunction || t == PrivilegeObjectTypeProcedure || t == PrivilegeObjectTypeAggregate
}

// GetObjectKey returns a unique identifier for the revoked default privilege
func (r *RevokedDefaultPrivilege) GetObjectKey() string {
	return string(r.ObjectType) + ":" + r.ObjectName
}

// GetObjectName returns the object name for the revoked default privilege
func (r *RevokedDefaultPrivilege) GetObjectName() string {
	return r.ObjectName
}

// ColumnPrivilege represents a column-level privilege grant on a table
// Column-level grants allow fine-grained access control on specific columns
// rather than the entire table. Stored in pg_attribute.attacl.
type ColumnPrivilege struct {
	TableName       string   `json:"table_name"`        // table containing the columns
	Columns         []string `json:"columns"`           // columns for this grant (sorted alphabetically)
	Grantee         string   `json:"grantee"`           // role name or "PUBLIC"
	Privileges      []string `json:"privileges"`        // SELECT, INSERT, UPDATE, REFERENCES only
	WithGrantOption bool     `json:"with_grant_option"` // Can grantee grant to others?
}

// GetObjectKey returns a unique identifier for the column privilege.
// MUST include sorted columns - two grants on same table/role with different columns are different objects.
func (cp *ColumnPrivilege) GetObjectKey() string {
	sortedCols := make([]string, len(cp.Columns))
	copy(sortedCols, cp.Columns)
	sort.Strings(sortedCols)
	colKey := strings.Join(sortedCols, ",")
	return "COLUMN:" + cp.TableName + ":" + colKey + ":" + cp.Grantee
}

// GetFullKey returns a unique identifier including grant option.
// Use this when you need to distinguish between the same privilege with different grant options.
func (cp *ColumnPrivilege) GetFullKey() string {
	grantOption := "0"
	if cp.WithGrantOption {
		grantOption = "1"
	}
	return cp.GetObjectKey() + ":" + grantOption
}

// GetObjectName returns the table name for the column privilege
func (cp *ColumnPrivilege) GetObjectName() string {
	return cp.TableName
}

// NewIR creates a new empty catalog IR
func NewIR() *IR {
	return &IR{
		Schemas: make(map[string]*Schema),
	}
}

// GetSchema retrieves a schema by name with thread safety.
// Returns the schema and true if found, or nil and false if not found.
func (c *IR) GetSchema(name string) (*Schema, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	schema, ok := c.Schemas[name]
	return schema, ok
}

// CreateSchema creates a new schema with the given name.
// If the schema already exists, it returns the existing schema.
func (c *IR) CreateSchema(name string) *Schema {
	return c.getOrCreateSchema(name)
}

// GetOrCreateSchema gets or creates a database schema by name with thread safety.
// This is an exported version of the internal getOrCreateSchema method.
func (c *IR) GetOrCreateSchema(name string) *Schema {
	return c.getOrCreateSchema(name)
}

// getOrCreateSchema gets or creates a database schema by name (internal method)
func (c *IR) getOrCreateSchema(name string) *Schema {
	c.mu.Lock()
	defer c.mu.Unlock()

	if schema, exists := c.Schemas[name]; exists {
		return schema
	}

	schema := &Schema{
		Name:       name,
		Tables:     make(map[string]*Table),
		Views:      make(map[string]*View),
		Functions:  make(map[string]*Function),
		Procedures: make(map[string]*Procedure),
		Aggregates: make(map[string]*Aggregate),
		Sequences:  make(map[string]*Sequence),
		Types:      make(map[string]*Type),
	}
	c.Schemas[name] = schema
	return schema
}

// Thread-safe getter and setter methods for Schema

// GetTable retrieves a table from the schema with thread safety
func (s *Schema) GetTable(name string) (*Table, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	table, ok := s.Tables[name]
	return table, ok
}

// SetTable sets a table in the schema with thread safety
func (s *Schema) SetTable(name string, table *Table) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Tables[name] = table
}

// GetView retrieves a view from the schema with thread safety
func (s *Schema) GetView(name string) (*View, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view, ok := s.Views[name]
	return view, ok
}

// SetView sets a view in the schema with thread safety
func (s *Schema) SetView(name string, view *View) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Views[name] = view
}

// GetFunction retrieves a function from the schema with thread safety
func (s *Schema) GetFunction(name string) (*Function, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	function, ok := s.Functions[name]
	return function, ok
}

// SetFunction sets a function in the schema with thread safety
func (s *Schema) SetFunction(name string, function *Function) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Functions[name] = function
}

// GetProcedure retrieves a procedure from the schema with thread safety
func (s *Schema) GetProcedure(name string) (*Procedure, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	procedure, ok := s.Procedures[name]
	return procedure, ok
}

// SetProcedure sets a procedure in the schema with thread safety
func (s *Schema) SetProcedure(name string, procedure *Procedure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Procedures[name] = procedure
}

// GetAggregate retrieves an aggregate from the schema with thread safety
func (s *Schema) GetAggregate(name string) (*Aggregate, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	aggregate, ok := s.Aggregates[name]
	return aggregate, ok
}

// SetAggregate sets an aggregate in the schema with thread safety
func (s *Schema) SetAggregate(name string, aggregate *Aggregate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Aggregates[name] = aggregate
}

// GetSequence retrieves a sequence from the schema with thread safety
func (s *Schema) GetSequence(name string) (*Sequence, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sequence, ok := s.Sequences[name]
	return sequence, ok
}

// SetSequence sets a sequence in the schema with thread safety
func (s *Schema) SetSequence(name string, sequence *Sequence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Sequences[name] = sequence
}

// GetType retrieves a type from the schema with thread safety
func (s *Schema) GetType(name string) (*Type, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	typ, ok := s.Types[name]
	return typ, ok
}

// SetType sets a type in the schema with thread safety
func (s *Schema) SetType(name string, typ *Type) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Types[name] = typ
}

// GetObjectName implementations for DiffSource interface
func (t *Table) GetObjectName() string      { return t.Name }
func (c *Column) GetObjectName() string     { return c.Name }
func (c *Constraint) GetObjectName() string { return c.Name }
func (i *Index) GetObjectName() string      { return i.Name }
func (t *Trigger) GetObjectName() string    { return t.Name }
func (p *RLSPolicy) GetObjectName() string  { return p.Name }
func (f *Function) GetObjectName() string   { return f.Name }
func (p *Procedure) GetObjectName() string  { return p.Name }
func (v *View) GetObjectName() string       { return v.Name }
func (s *Sequence) GetObjectName() string   { return s.Name }
func (t *Type) GetObjectName() string       { return t.Name }
func (a *Aggregate) GetObjectName() string  { return a.Name }
