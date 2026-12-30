package ir

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// MaxDataRows is the most rows a table listed under [data] may have. The rows
// are held in memory and compared one by one, which suits config tables only.
const MaxDataRows = 10000

// DataTables returns the tables of the schema that are listed under [data],
// in name order. One with no row is among them: Table.DataManaged says that
// a table is listed, whatever it holds.
func (s *Schema) DataTables() []*Table {
	if s == nil {
		return nil
	}
	var tables []*Table
	for _, name := range slices.Sorted(maps.Keys(s.Tables)) {
		if table := s.Tables[name]; table.DataManaged && !table.IsExternal {
			tables = append(tables, table)
		}
	}
	return tables
}

// ConstraintColumnNames returns the names of the columns of a constraint, in
// the order given.
func ConstraintColumnNames(columns []*ConstraintColumn) []string {
	names := make([]string, len(columns))
	for i, column := range columns {
		names[i] = column.Name
	}
	return names
}

// InheritanceChildNames returns the tables that inherit from the table, each
// in double quotes and with its schema when that is another one, sorted.
func (t *Table) InheritanceChildNames() []string {
	children := make([]string, len(t.AllInheritanceChildren))
	for i, child := range t.AllInheritanceChildren {
		children[i] = fmt.Sprintf("%q", child.Name)
		if child.Schema != t.Schema {
			children[i] = fmt.Sprintf("%q.%q", child.Schema, child.Name)
		}
	}
	slices.Sort(children)
	return children
}

// Row is one row of a table listed under [data]. Values has one entry per
// column of Table.DataColumns, in that order, holding the text PostgreSQL
// prints for the value under DataSessionSettings. A nil entry is SQL NULL; an
// empty string is the empty string.
type Row struct {
	Values []*string
}

// DataColumns returns the columns whose values make up a row, in position
// order: every column except the generated ones, which cannot be written, and
// the ones in IgnoredDataColumns, which must not be read.
func (t *Table) DataColumns() []*Column {
	columns := make([]*Column, 0, len(t.Columns))
	for _, column := range t.columnsByPosition() {
		if column.IsGenerated || slices.Contains(t.IgnoredDataColumns, column.Name) {
			continue
		}
		columns = append(columns, column)
	}
	return columns
}

// columnsByPosition returns the columns in position order, leaving t.Columns
// as it is.
func (t *Table) columnsByPosition() []*Column {
	columns := slices.Clone(t.Columns)
	sort.SliceStable(columns, func(a, b int) bool { return columns[a].Position < columns[b].Position })
	return columns
}

// PrimaryKeyColumns returns the names of the primary key columns in key order,
// or nil when the table has no primary key.
func (t *Table) PrimaryKeyColumns() []string {
	for _, constraint := range t.Constraints {
		if constraint.Type != ConstraintTypePrimaryKey {
			continue
		}
		columns := slices.Clone(constraint.Columns)
		sort.SliceStable(columns, func(a, b int) bool { return columns[a].Position < columns[b].Position })
		return ConstraintColumnNames(columns)
	}
	return nil
}

// DataKeyType returns the type of a column in one spelling for both states of
// a plan, so that the type of a primary key column can be compared across
// them. The two states spell a type of the managed schema differently when the
// name of the schema needs quoting: an inspected database quotes it, and the
// desired state got it as plain text when the temporary schema was renamed
// ("My Schema".status and My Schema.status; see normalizeSchemaNames in
// cmd/plan). It returns "" for a column the table does not have.
func (t *Table) DataKeyType(column string) string {
	for _, candidate := range t.Columns {
		if candidate.Name != column {
			continue
		}
		if rest, ok := strings.CutPrefix(candidate.DataType, t.Schema+"."); ok {
			return QuoteIdentifier(t.Schema) + "." + rest
		}
		return candidate.DataType
	}
	return ""
}

// The settings that rows depend on, each written once with the value it is
// pinned to. The lists below are made of these slices.

// dataTextSettings decide both how a value is printed as text and how that
// text is read back.
var dataTextSettings = []string{
	"client_encoding = 'UTF8'",
	"lc_monetary = 'C'",
}

// outputSettings decide how PostgreSQL prints a value as text: the value of a
// column, and a constant in the text of a default, a constraint, a partition
// bound, an index or a view. Text printed under these settings reads back as
// the same value under any other: a time carries its zone, a date starts with
// the year, an interval has a sign wherever one is needed, a binary string is
// in hex and a floating point number has all its digits.
var outputSettings = []string{
	"TimeZone = 'UTC'",
	"DateStyle = 'ISO, MDY'",
	"IntervalStyle = 'postgres'",
	"bytea_output = 'hex'",
	"extra_float_digits = 3",
}

// dataOutputSettings decide how the rows of a table are printed. row_security
// is among them because it decides which rows there are to print, or to
// change.
var dataOutputSettings = append([]string{"row_security = off"}, outputSettings...)

// InspectionSettings pins outputSettings for the sessions that inspect a
// schema. A database, a role, PGOPTIONS or PGTZ can give the target another
// time zone or output style than the plan database has, and the definitions
// PostgreSQL prints for the same objects would then differ in every constant
// of a time, a date, an interval, a binary string or a floating point number.
//
// Only inspection is pinned. The session that loads the schema files into the
// plan database and the sessions that run a migration keep their settings,
// which decide what a literal without a zone, or a cast in a USING clause,
// means in that database.
var InspectionSettings = setStatements("SET", outputSettings)

// dataInputSettings decide how text is read and not how a value is printed:
// whether an xml value is a document or content, and whether NULL in an array
// literal is a NULL element or the string.
var dataInputSettings = []string{
	"xmloption = content",
	"array_nulls = on",
}

// standardConformingStrings turns standard_conforming_strings on where the
// server has it; %t says whether for the transaction only. PostgreSQL 19
// accepts no other value, and a later version may drop the setting, where a
// plain SET would fail. Under off, a backslash in an ordinary string literal
// is an escape, and '\\' is one backslash and not two. It belongs with
// dataInputSettings.
const standardConformingStrings = `SELECT pg_catalog.set_config('standard_conforming_strings', 'on', %t) ` +
	`WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_settings WHERE name = 'standard_conforming_strings')`

// DataSessionSettings pins the settings that change how a value is printed as
// text, so that rows read from the plan database and from the target database
// are comparable whatever either one is configured to. row_security is off, as
// in pg_dump, so that a role subject to row-level security fails instead of
// reading part of a table.
//
// Two kinds of value are still not comparable as text. The OID-alias types
// (regclass, regtype, regproc and the like) print a name that depends on
// search_path, on quote_all_identifiers and on the schema the object is in,
// which differs in the plan database; a table with such a column is rejected
// before its rows are compared. A type with a user-defined cast to text is
// read through that cast.
//
// Run it inside a transaction: SET LOCAL lasts until the transaction ends.
var DataSessionSettings = setStatements("SET LOCAL", dataTextSettings, dataOutputSettings)

// DataLoadSettings pins, for the session that loads the schema files into the
// plan database, the settings that decide how the text of a row is read back:
// '12,50' is a different amount of money under another lc_monetary, and
// '{a,NULL}' a different array under array_nulls = off. With them a row that
// dump wrote is the same row in any plan database.
//
// It is the shorter list on purpose. The session runs every statement of the
// schema files, and a table that is not listed under [data] must come out as
// it does without [data]. So nothing is pinned that an ordinary statement
// depends on under a default configuration: under a pinned TimeZone or
// DateStyle the literal of a column default or of a CHECK constraint would
// mean something else than it does in the target database, and the plan would
// change it; under row_security = off a statement that touches a table whose
// policies apply to the plan user would fail. Nor do rows need those: text
// printed under dataOutputSettings reads back the same under any setting of
// them.
//
// A literal the pins do not cover, such as a timestamptz without a zone or
// the date '01/02/2024', is therefore read by the plan database's own
// settings, in an INSERT like in the CREATE TABLE next to it.
var DataLoadSettings = setStatements("SET", dataTextSettings, dataInputSettings) +
	";\n" + fmt.Sprintf(standardConformingStrings, false)

// DataWriteSettings pins every setting for the transaction that changes the
// rows of the target database: those of DataLoadSettings, under which the
// text of the plan is read as it was in the plan database, and those of
// DataSessionSettings. Of the latter row_security = off is the one that
// matters: an UPDATE or DELETE would otherwise skip the rows that a policy
// hides, without a word. The others are pinned so that the transaction reads
// the rows it checks as plan read them.
//
// Run it inside a transaction: SET LOCAL lasts until the transaction ends.
var DataWriteSettings = setStatements("SET LOCAL", dataTextSettings, dataOutputSettings, dataInputSettings) +
	";\n" + fmt.Sprintf(standardConformingStrings, true)

// setStatements returns one statement for each setting, separated by ";".
func setStatements(set string, settings ...[]string) string {
	var statements []string
	for _, setting := range slices.Concat(settings...) {
		statements = append(statements, set+" "+setting)
	}
	return strings.Join(statements, ";\n")
}

// RowQuery returns the SELECT that reads the data columns of a table as text,
// ordered by primary key. The table must have a primary key. ONLY keeps
// inherited rows with their own table, whose keys can overlap the parent's.
//
// The cast names pg_catalog.text, because a type called text earlier on the
// search_path would otherwise be the one cast to.
//
// The key columns are qualified with the table name, so that they order by
// their own type. A bare name in ORDER BY resolves to the output column of
// that name first, which here is the text of the value: 10 would sort before
// 2, in an order that depends on the collation of the database.
func RowQuery(table *Table) string {
	var columns []string
	for _, column := range table.DataColumns() {
		columns = append(columns, column.Name)
	}
	return rowQuery(table.Schema, table.Name, columns, table.PrimaryKeyColumns())
}

func rowQuery(schema, table string, columns, key []string) string {
	selects := make([]string, len(columns))
	for i, column := range columns {
		selects[i] = QuoteIdentifier(column) + "::pg_catalog.text"
	}
	orderBy := make([]string, len(key))
	for i, name := range key {
		orderBy[i] = QuoteIdentifier(table) + "." + QuoteIdentifier(name)
	}
	return fmt.Sprintf("SELECT %s FROM ONLY %s.%s ORDER BY %s",
		strings.Join(selects, ", "),
		QuoteIdentifier(schema), QuoteIdentifier(table),
		strings.Join(orderBy, ", "))
}
