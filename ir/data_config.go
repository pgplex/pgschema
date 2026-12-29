package ir

import (
	"fmt"
	"strings"
)

// DataConfig is the [data] table of pgschema.toml.
type DataConfig struct {
	// Tables lists the tables whose rows pgschema manages, as unqualified names
	// or glob patterns. They follow the rules of the [ignore] patterns: "*" is
	// a wildcard and a leading "!" excludes.
	Tables []string `toml:"tables,omitempty"`

	// IgnoreColumns lists the columns pgschema never reads or writes. "column"
	// applies to every listed table, "table.column" to that table only. Both
	// parts are exact names, not patterns.
	IgnoreColumns []string `toml:"ignore_columns,omitempty"`
}

// IsDataTable reports whether pgschema manages the rows of the table.
func (c *DataConfig) IsDataTable(table string) bool {
	if c == nil {
		return false
	}
	return matchPatterns(table, c.Tables)
}

// IgnoresColumn reports whether the column of a listed table is left alone.
// It does not check that the table is listed.
func (c *DataConfig) IgnoresColumn(table, column string) bool {
	if c == nil {
		return false
	}
	for _, entry := range c.IgnoreColumns {
		if ignoreColumnsEntryNames(entry, table, column) {
			return true
		}
	}
	return false
}

// ignoreColumnsEntryNames reports whether one ignore_columns entry names the
// column of the table. Nothing in an entry is a pattern.
func ignoreColumnsEntryNames(entry, table, column string) bool {
	entryTable, entryColumn, qualified := strings.Cut(entry, ".")
	if !qualified {
		return entry == column
	}
	return entryTable == table && entryColumn == column
}

// ExactTables returns the tables entries that name one table: those with no
// wildcard and no leading "!".
func (c *DataConfig) ExactTables() []string {
	if c == nil {
		return nil
	}
	var tables []string
	for _, entry := range c.Tables {
		if strings.HasPrefix(entry, "!") || strings.Contains(entry, "*") {
			continue
		}
		tables = append(tables, entry)
	}
	return tables
}

// Validate checks the syntax of the entries. It does not look at any database.
func (c *DataConfig) Validate() error {
	if c == nil {
		return nil
	}
	for _, entry := range c.Tables {
		if entry == "" {
			return fmt.Errorf("[data] tables: entry %q is empty", entry)
		}
		name := strings.TrimPrefix(entry, "!")
		if hasOuterSpace(entry) || hasOuterSpace(name) {
			return fmt.Errorf("[data] tables: entry %q has leading or trailing whitespace", entry)
		}
		if name == "" {
			return fmt.Errorf("[data] tables: entry %q has no table name after \"!\"", entry)
		}
		if strings.Contains(name, ".") {
			return fmt.Errorf("[data] tables: entry %q must be an unqualified table name, without a schema", entry)
		}
		// The patterns are matched with filepath.Match, where these are special
		// too, and a malformed pattern such as "ref_[a" would match nothing.
		if strings.ContainsAny(name, `?[]\`) {
			return fmt.Errorf("[data] tables: entry %q contains one of ? [ ] \\, but \"*\" is the only wildcard", entry)
		}
	}
	for _, entry := range c.IgnoreColumns {
		if entry == "" {
			return fmt.Errorf("[data] ignore_columns: entry %q is empty", entry)
		}
		table, column, qualified := strings.Cut(entry, ".")
		if !qualified {
			if hasOuterSpace(entry) {
				return fmt.Errorf("[data] ignore_columns: entry %q has leading or trailing whitespace", entry)
			}
			continue
		}
		if hasOuterSpace(table) || hasOuterSpace(column) {
			return fmt.Errorf("[data] ignore_columns: entry %q has whitespace around the table or column name", entry)
		}
		if table == "" || column == "" || strings.Contains(column, ".") {
			return fmt.Errorf("[data] ignore_columns: entry %q must be \"column\" or \"table.column\"", entry)
		}
	}
	return nil
}

// hasOuterSpace reports whether s starts or ends with whitespace.
func hasOuterSpace(s string) bool {
	return strings.TrimSpace(s) != s
}
