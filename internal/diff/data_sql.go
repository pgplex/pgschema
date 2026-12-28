package diff

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// rowSQL renders one statement per row of a managed table. columns and pkIdx
// refer to the desired table. oldColIdx locates the same keys in current rows
// even when the schema files declare the columns in a different order.
type rowSQL struct {
	name      string // quoted and qualified table name
	columns   []*ir.Column
	pkIdx     []int
	oldColIdx map[string]int
}

func (s rowSQL) insert(row *ir.Row) string {
	names := make([]string, len(s.columns))
	values := make([]string, len(s.columns))
	overriding := ""
	for i, col := range s.columns {
		names[i] = ir.QuoteIdentifier(col.Name)
		values[i] = FormatDataLiteral(col, row.Values[i])
		if col.Identity != nil && col.Identity.Generation == "ALWAYS" {
			overriding = " OVERRIDING SYSTEM VALUE"
		}
	}
	return fmt.Sprintf("INSERT INTO %s (%s)%s VALUES (%s);", s.name, strings.Join(names, ", "), overriding, strings.Join(values, ", "))
}

func (s rowSQL) update(before, after *ir.Row, changed []int) string {
	sets := make([]string, len(changed))
	for i, idx := range changed {
		col := s.columns[idx]
		sets[i] = ir.QuoteIdentifier(col.Name) + " = " + FormatDataLiteral(col, after.Values[idx])
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s;", s.name, strings.Join(sets, ", "), s.predicate(before))
}

func (s rowSQL) delete(before *ir.Row) string {
	return fmt.Sprintf("DELETE FROM %s WHERE %s;", s.name, s.predicate(before))
}

func (s rowSQL) predicate(before *ir.Row) string {
	where := make([]string, len(s.pkIdx))
	for i, idx := range s.pkIdx {
		col := s.columns[idx]
		value := before.Values[s.oldColIdx[col.Name]]
		where[i] = ir.QuoteIdentifier(col.Name) + " = " + FormatDataLiteral(col, value)
	}
	return strings.Join(where, " AND ")
}

var plainNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)

// FormatDataLiteral renders the text of a value, as it was read under
// ir.DataSessionSettings, as a SQL literal for the column. NULL is NULL.
// Numbers and booleans are written bare. Everything else is a string that
// PostgreSQL reads as the type of the column: the same text it printed for
// the value, which says the same under any TimeZone, DateStyle or
// IntervalStyle (see ir.DataSessionSettings).
//
// A string that holds a backslash is written as an escape string, E'...',
// which reads the same whether standard_conforming_strings is on or off.
func FormatDataLiteral(col *ir.Column, v *string) string {
	if v == nil {
		return "NULL"
	}
	// The types are spelled as the inspector spells them: numeric(10,2) with
	// its modifier, and an array, a domain or an enum under another name.
	base, _, _ := strings.Cut(col.DataType, "(")
	switch base {
	case "smallint", "integer", "bigint", "numeric":
		// NaN and the infinities of numeric are strings.
		if plainNumber.MatchString(*v) {
			return *v
		}
	case "real", "double precision":
		// So are those of the floating-point types, and negative zero: a
		// bare -0 is the integer 0 with a minus sign in front of it.
		if plainNumber.MatchString(*v) && *v != "-0" {
			return *v
		}
	case "boolean":
		// A cast to text gives true and false, the output function t and f.
		switch *v {
		case "t", "true":
			return "true"
		case "f", "false":
			return "false"
		}
	}
	if strings.Contains(*v, `\`) {
		return "E'" + strings.NewReplacer(`\`, `\\`, "'", "''").Replace(*v) + "'"
	}
	return quoteString(*v)
}
