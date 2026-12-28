package dump

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
)

// DataSteps follows the schema objects in both dump formats. Each step holds
// one INSERT for a whole table, with referenced tables loaded first.
func (f *DumpFormatter) DataSteps(db *ir.IR) []diff.Diff {
	schema, ok := db.GetSchema(f.targetSchema)
	if !ok {
		return nil
	}
	var tables []*ir.Table
	for _, table := range schema.Tables {
		if table.DataManaged && !table.IsExternal {
			tables = append(tables, table)
		}
	}
	var steps []diff.Diff
	for _, table := range diff.TopologicallySortTables(tables) {
		if len(table.Rows) == 0 {
			continue
		}
		steps = append(steps, diff.Diff{
			Type: diff.DiffTypeTableData, Operation: diff.DiffOperationCreate,
			Path: diff.Path(table.Schema, table.Name), Source: table,
			Statements: []diff.SQLStatement{{SQL: f.dataInsert(table), CanRunInTransaction: true}},
		})
	}
	return steps
}

func (f *DumpFormatter) dataInsert(table *ir.Table) string {
	columns := table.DataColumns()
	names := make([]string, len(columns))
	override := ""
	for i, col := range columns {
		names[i] = ir.QuoteIdentifier(col.Name)
		if col.Identity != nil && col.Identity.Generation == "ALWAYS" {
			override = " OVERRIDING SYSTEM VALUE"
		}
	}

	var out strings.Builder
	name := ir.QualifyEntityNameWithQuotesMode(table.Schema, table.Name, f.targetSchema, f.qualifySchema)
	fmt.Fprintf(&out, "INSERT INTO %s (%s)%s VALUES\n", name, strings.Join(names, ", "), override)
	for i, row := range orderedRows(table, columns) {
		if i > 0 {
			out.WriteString(",\n")
		}
		out.WriteString("    (")
		for j, column := range columns {
			if j > 0 {
				out.WriteString(", ")
			}
			literal := diff.FormatDataLiteral(column, row.Values[j])
			// Keep a row on one line. The literal formatter already escapes
			// backslashes, so only actual line breaks need escaping here.
			if strings.ContainsAny(literal, "\r\n") {
				if literal[0] == '\'' {
					out.WriteByte('E')
				}
				literal = lineBreaks.Replace(literal)
			}
			out.WriteString(literal)
		}
		out.WriteByte(')')
	}
	out.WriteByte(';')
	return out.String()
}

var lineBreaks = strings.NewReplacer("\r", `\r`, "\n", `\n`)

// The inspector reads rows in primary key order. Keep that numeric order
// for integer keys. Other keys use their text bytes so the dump does not
// depend on the database's collation or the order of labels in an enum.
func orderedRows(table *ir.Table, columns []*ir.Column) []*ir.Row {
	var indexes []int
	integerKey := true
	for _, name := range table.PrimaryKeyColumns() {
		i := slices.IndexFunc(columns, func(c *ir.Column) bool { return c.Name == name })
		indexes = append(indexes, i)
		switch columns[i].DataType {
		case "smallint", "integer", "bigint":
		default:
			integerKey = false
		}
	}
	if integerKey {
		return table.Rows
	}
	rows := slices.Clone(table.Rows)
	slices.SortFunc(rows, func(a, b *ir.Row) int {
		for _, i := range indexes {
			if cmp := strings.Compare(*a.Values[i], *b.Values[i]); cmp != 0 {
				return cmp
			}
		}
		return 0
	})
	return rows
}
