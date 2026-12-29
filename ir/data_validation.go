package ir

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// dataKeyTypes are the built-in types a primary key column of a table listed
// under [data] may have, as the inspector spells them in Column.DataType:
// varchar(n) is "varchar" and char(n) is "character". An enum of the inspected
// schema is allowed too. Rows are matched by the text of their key values, and
// v1 accepts no other type for them: a domain is rejected whatever it is over.
var dataKeyTypes = []string{"smallint", "integer", "bigint", "text", "varchar", "character", "uuid", "boolean", "date"}

// dataKeyTypesText names the allowed key types the way a user writes them.
const dataKeyTypesText = "smallint, integer, bigint, text, varchar, char, uuid, boolean, date or an enum of the same schema"

// oidAliasTypes print the name of the object an OID refers to. The name depends
// on the search_path and on the schema the object is in, which differs in the
// plan database (see DataSessionSettings); a role or a database need not exist
// there at all. regdatabase is new in PostgreSQL 19.
var oidAliasTypes = []string{
	"regclass", "regtype", "regproc", "regprocedure", "regoper", "regoperator",
	"regnamespace", "regrole", "regconfig", "regdictionary", "regcollation",
	"regdatabase",
}

// ValidateDataTables checks that pgschema can manage the rows of every table
// of the schema that is listed under [data], and that every ignore_columns
// entry names a column of one of them. It returns the first problem it finds.
//
// It checks one database state, and that must be a state the user writes: the
// desired state in plan, the inspected database in dump. It must not run on
// the current state in plan. A target database that breaks a rule is repaired
// by a plan, and that plan could not be made.
//
// Validate the configuration syntax separately with DataConfig.Validate.
// The schema must include the foreign keys of the listed tables so that
// self-references and cycles can be detected.
func ValidateDataTables(schemaIR *IR, schemaName string, cfg *DataConfig) error {
	if cfg == nil {
		return nil
	}

	var tables []*Table
	if dbSchema, ok := schemaIR.GetSchema(schemaName); ok {
		for _, name := range slices.Sorted(maps.Keys(dbSchema.Tables)) {
			// An ignored table may still have a placeholder for its triggers.
			table := dbSchema.Tables[name]
			if !table.IsExternal && cfg.IsDataTable(name) {
				tables = append(tables, table)
			}
		}
		for _, table := range tables {
			if err := validateDataTable(dbSchema, table, cfg); err != nil {
				return err
			}
		}
	}

	for _, entry := range cfg.IgnoreColumns {
		if !ignoreColumnsEntryNamesAny(entry, tables) {
			return fmt.Errorf("[data] ignore_columns: entry %q matches no column of a table listed under [data] tables; an entry is a \"column\" or \"table.column\" name, not a pattern", entry)
		}
	}

	if cycle := dataForeignKeyCycle(tables); cycle != nil {
		quoted := make([]string, len(cycle))
		for i, name := range cycle {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		return fmt.Errorf("foreign key cycle between tables listed under [data]: %s; pgschema cannot order the row changes of tables that reference each other", strings.Join(quoted, " -> "))
	}
	return nil
}

// validateDataTable checks one listed table on its own.
func validateDataTable(dbSchema *Schema, table *Table, cfg *DataConfig) error {
	// Before the primary key: a partition has no primary key of its own in the
	// IR, and "has no primary key" would send the user the wrong way.
	if table.IsPartitioned {
		return fmt.Errorf("table %q is partitioned; [data] tables cannot list a partitioned table", table.Name)
	}
	if table.PartitionOf != "" {
		return fmt.Errorf("table %q is a partition of %q; [data] tables cannot list a partition", table.Name, table.PartitionOf)
	}

	key := table.PrimaryKeyColumns()
	if len(key) == 0 {
		return fmt.Errorf("table %q has no primary key; a table listed under [data] needs one, because its rows are matched by primary key", table.Name)
	}
	columns := table.columnsByPosition()
	for _, name := range key {
		for _, column := range columns {
			if column.Name != name {
				continue
			}
			if err := validateDataKeyColumn(dbSchema, table, column, cfg); err != nil {
				return err
			}
		}
	}

	if len(table.AllInheritanceChildren) > 0 {
		children := make([]string, len(table.AllInheritanceChildren))
		for i, child := range table.AllInheritanceChildren {
			children[i] = fmt.Sprintf("%q", child.Name)
			if child.Schema != table.Schema {
				children[i] = fmt.Sprintf("%q.%q", child.Schema, child.Name)
			}
		}
		sort.Strings(children)
		return fmt.Errorf("table %q has INHERITS children (%s); [data] tables cannot list a table that other tables inherit from, because reading it returns their rows too", table.Name, strings.Join(children, ", "))
	}

	for _, name := range slices.Sorted(maps.Keys(table.Constraints)) {
		constraint := table.Constraints[name]
		if constraint.Type == ConstraintTypeForeignKey && constraint.ReferencedSchema == table.Schema && constraint.ReferencedTable == table.Name {
			return fmt.Errorf("table %q has a foreign key to itself (%s); [data] tables cannot list a table whose rows reference each other", table.Name, name)
		}
	}

	for _, column := range columns {
		if cfg.IgnoresColumn(table.Name, column.Name) {
			// A generated column is never written, and an identity column
			// always has a value to fall back on.
			if !dbSchema.CanOmitDataColumn(column) {
				return fmt.Errorf("[data] ignore_columns: column %q of table %q is NOT NULL and has no default; an ignored column must be nullable or have a default, because pgschema inserts rows without it", column.Name, table.Name)
			}
			continue
		}
		if column.IsGenerated {
			continue
		}
		if relation := rowTypeIn(dbSchema, column.DataType); relation != "" {
			return fmt.Errorf("table %q: column %q has type %s, which holds a row of %s; pgschema does not look into the row type of a table or view, whose values depend on the order and the types of its columns; add the column to [data] ignore_columns or remove the table from [data] tables", table.Name, column.Name, column.DataType, relation)
		}
		if alias := oidAliasIn(dbSchema, column.DataType); alias != "" {
			contains := ""
			if strings.TrimSuffix(column.DataType, "[]") != alias {
				contains = ", which contains " + alias
			}
			return fmt.Errorf("table %q: column %q has type %s%s; the text of a %s value names an object differently from one database to another; add the column to [data] ignore_columns or remove the table from [data] tables", table.Name, column.Name, column.DataType, contains, alias)
		}
	}
	return nil
}

// validateDataKeyColumn checks one primary key column of a listed table.
func validateDataKeyColumn(dbSchema *Schema, table *Table, column *Column, cfg *DataConfig) error {
	if column.IsGenerated {
		return fmt.Errorf("table %q: primary key column %q is generated; a table listed under [data] needs a primary key that can be written", table.Name, column.Name)
	}
	if cfg.IgnoresColumn(table.Name, column.Name) {
		return fmt.Errorf("[data] ignore_columns: column %q of table %q is part of the primary key, which identifies the rows and cannot be ignored", column.Name, table.Name)
	}
	// An identity column has no DefaultValue.
	if column.DefaultValue != nil && !dataSequenceDefault(*column.DefaultValue, column.DataType) {
		return fmt.Errorf("table %q: primary key column %q has a default, %s; under [data] the only default a primary key column may have is a sequence (serial or nextval) or an identity", table.Name, column.Name, *column.DefaultValue)
	}
	keyType := schemaType(dbSchema, column.DataType)
	if !slices.Contains(dataKeyTypes, column.DataType) && (keyType == nil || keyType.Kind != TypeKindEnum) {
		typeName := column.DataType
		if typeName == "char" {
			// The one-byte internal type. char(n) is spelled "character".
			typeName = `"char"`
		}
		return fmt.Errorf("table %q: primary key column %q has type %s; under [data] a primary key column must be %s", table.Name, column.Name, typeName, dataKeyTypesText)
	}
	// Collation is already quoted. Which collations are deterministic is in the
	// catalog, and v1 does not look there.
	if column.Collation != "" && column.Collation != `"C"` && column.Collation != `"POSIX"` {
		return fmt.Errorf("table %q: primary key column %q has collation %s; under [data] a primary key column must have the default collation, \"C\" or \"POSIX\"", table.Name, column.Name, column.Collation)
	}
	return nil
}

// dataSequenceDefault also accepts a direct cast to the key type. PostgreSQL
// prints nextval('seq')::integer as (nextval('seq'::regclass))::integer.
// Keep the stricter serial shorthand check in nextvalSequenceName unchanged.
func dataSequenceDefault(value, keyType string) bool {
	return nextvalSequenceName(withoutCastTo(value, keyType)) != ""
}

// withoutCastTo returns a default without a cast to the type of its column.
func withoutCastTo(value, dataType string) string {
	// The inspector normalizes type names (e.g. character varying to
	// varchar), while the cast still has the spelling from pg_get_expr.
	if i := strings.LastIndex(value, "::"); i >= 0 && NormalizeTypeName(value[i+2:]) == dataType {
		value = value[:i]
		if strings.HasPrefix(value, "(") && strings.HasSuffix(value, ")") {
			value = value[1 : len(value)-1]
		}
	}
	return value
}

// DefaultSequence returns the sequence of the schema that the default of the
// column draws from, or nil. A sequence of another schema, or one that
// [ignore] leaves out, is not in the IR. An identity column has no default.
func (s *Schema) DefaultSequence(column *Column) *Sequence {
	if column.DefaultValue == nil {
		return nil
	}
	value := withoutCastTo(*column.DefaultValue, column.DataType)
	// The name is in a string literal, which doubles a quote in it.
	sequence, ok := s.Sequences[strings.ReplaceAll(nextvalSequenceName(value), "''", "'")]
	if !ok {
		return nil
	}
	// The name alone could be that of a sequence in another schema.
	for _, name := range []string{
		QuoteIdentifier(sequence.Name),
		s.Name + "." + QuoteIdentifier(sequence.Name),
		QuoteIdentifier(s.Name) + "." + QuoteIdentifier(sequence.Name),
	} {
		if strings.TrimSpace(value) == "nextval('"+strings.ReplaceAll(name, "'", "''")+"'::regclass)" {
			return sequence
		}
	}
	return nil
}

// CanOmitDataColumn reports whether an INSERT can omit this column or an
// ALTER TABLE can add it to existing rows without an explicit value.
func (schema *Schema) CanOmitDataColumn(column *Column) bool {
	if schema.SuppliesColumn(column) {
		return true
	}
	// IsNullable covers the column and its immediate domain. PostgreSQL
	// also enforces NOT NULL on each base domain, stopping at an array or
	// composite whose elements do not constrain the column itself.
	if !column.IsNullable {
		return false
	}
	seen := make(map[*Type]bool)
	domain := schemaType(schema, column.DataType)
	for domain != nil && domain.Kind == TypeKindDomain && !seen[domain] {
		if domain.NotNull {
			return false
		}
		seen[domain] = true
		domain = schemaType(schema, domain.BaseType)
	}
	return true
}

// SuppliesColumn reports whether a row written without the column gets a
// value for it: from the default of the column or of its domain, from an
// identity, or because the column is generated. A domain created over another
// has the default of that one as its own.
//
// A domain of another schema is not in the IR (see schemaType), and its
// default is not seen.
func (s *Schema) SuppliesColumn(column *Column) bool {
	if column.DefaultValue != nil || column.Identity != nil || column.IsGenerated {
		return true
	}
	domain := schemaType(s, column.DataType)
	return domain != nil && domain.Kind == TypeKindDomain && domain.Default != ""
}

// schemaObjectName returns the name of the object of the inspected schema
// that dataType names, without its quotes, and whether dataType names one. A
// column of a user-defined type, an attribute of a composite and the base of a
// domain are all spelled schema.name, the name quoted as quote_ident does. The
// schema is spelled in one of two ways: quoted by quote_ident in an inspected
// database, and never quoted in the desired state of plan, where the
// temporary schema of the plan database was renamed to the target schema as
// plain text ("My Schema".status and My Schema.status).
func schemaObjectName(dbSchema *Schema, dataType string) (string, bool) {
	for _, schemaName := range []string{dbSchema.Name, `"` + strings.ReplaceAll(dbSchema.Name, `"`, `""`) + `"`} {
		name, qualified := strings.CutPrefix(dataType, schemaName+".")
		if !qualified || name == "" || nextIdentifier(name) != name {
			continue
		}
		return unquoteIdentifier(name), true
	}
	return "", false
}

// schemaType returns the type of the inspected schema that dataType names, or
// nil (see schemaObjectName for how it is spelled).
//
// A type of another schema is not in the IR and is not found, whatever it is.
func schemaType(dbSchema *Schema, dataType string) *Type {
	if name, ok := schemaObjectName(dbSchema, dataType); ok {
		return dbSchema.Types[name]
	}
	return nil
}

// findInDataType returns what leaf says of the first type, among dataType and
// the types a value of it is made of, that it says anything of, or "". It
// looks through arrays and into the domains, composites and ranges of the
// inspected schema, to any depth. visited holds the types already looked
// into, so that a type that contains itself ends the search.
//
// Known limitation: a wrapper type of another schema is not in the IR (see
// schemaType), and neither is a multirange, so nothing inside one of those is
// found.
func findInDataType(dbSchema *Schema, dataType string, visited map[*Type]bool, leaf func(element string) string) string {
	element := strings.TrimSuffix(dataType, "[]")
	if found := leaf(element); found != "" {
		return found
	}
	wrapper := schemaType(dbSchema, element)
	if wrapper == nil || visited[wrapper] {
		return ""
	}
	visited[wrapper] = true
	switch wrapper.Kind {
	case TypeKindDomain:
		return findInDataType(dbSchema, wrapper.BaseType, visited, leaf)
	case TypeKindRange:
		return findInDataType(dbSchema, wrapper.Subtype, visited, leaf)
	case TypeKindComposite:
		for _, attribute := range wrapper.Columns {
			if found := findInDataType(dbSchema, attribute.DataType, visited, leaf); found != "" {
				return found
			}
		}
	}
	return ""
}

// oidAliasIn returns the OID-alias type that a value of dataType holds, or ""
// when it holds none (see findInDataType for where it looks).
func oidAliasIn(dbSchema *Schema, dataType string) string {
	return findInDataType(dbSchema, dataType, map[*Type]bool{}, func(element string) string {
		if slices.Contains(oidAliasTypes, element) {
			return element
		}
		return ""
	})
}

// rowTypeIn returns the table or view of the inspected schema whose row type
// a value of dataType holds, as dataType spells it, or "" when it holds none.
// Every table and view is a composite type of its own name. Those are not
// among the types of the IR, so what is inside one is not looked at: an
// OID-alias column, whose text differs from one database to another, or
// columns in another order than the schema files have them.
//
// A table that [ignore] matches is not in the IR and is not found, and
// neither is one of another schema.
func rowTypeIn(dbSchema *Schema, dataType string) string {
	return findInDataType(dbSchema, dataType, map[*Type]bool{}, func(element string) string {
		name, ok := schemaObjectName(dbSchema, element)
		if !ok {
			return ""
		}
		if _, isTable := dbSchema.Tables[name]; isTable {
			return element
		}
		if _, isView := dbSchema.Views[name]; isView {
			return element
		}
		return ""
	})
}

// ignoreColumnsEntryNamesAny reports whether an ignore_columns entry names a
// column of one of the tables.
func ignoreColumnsEntryNamesAny(entry string, tables []*Table) bool {
	for _, table := range tables {
		for _, column := range table.Columns {
			if ignoreColumnsEntryNames(entry, table.Name, column.Name) {
				return true
			}
		}
	}
	return false
}

// dataForeignKeyCycle returns the names of tables whose foreign keys form a
// cycle, the first one repeated at the end, or nil when there is no cycle.
// Only foreign keys from one of the given tables to another count: a cycle
// that goes through a table pgschema does not write rows to is no obstacle.
func dataForeignKeyCycle(tables []*Table) []string {
	byName := make(map[string]*Table, len(tables))
	for _, table := range tables {
		byName[table.Name] = table
	}

	const (
		unvisited = iota
		onPath
		done
	)
	state := make(map[string]int, len(tables))
	var path []string
	var visit func(table *Table) []string
	visit = func(table *Table) []string {
		state[table.Name] = onPath
		path = append(path, table.Name)
		for _, name := range slices.Sorted(maps.Keys(table.Constraints)) {
			constraint := table.Constraints[name]
			referenced, listed := byName[constraint.ReferencedTable]
			if constraint.Type != ConstraintTypeForeignKey || constraint.ReferencedSchema != table.Schema || !listed {
				continue
			}
			switch state[referenced.Name] {
			case onPath:
				start := slices.Index(path, referenced.Name)
				return append(slices.Clone(path[start:]), referenced.Name)
			case unvisited:
				if cycle := visit(referenced); cycle != nil {
					return cycle
				}
			}
		}
		path = path[:len(path)-1]
		state[table.Name] = done
		return nil
	}
	for _, table := range tables {
		if state[table.Name] != unvisited {
			continue
		}
		if cycle := visit(table); cycle != nil {
			return cycle
		}
	}
	return nil
}
