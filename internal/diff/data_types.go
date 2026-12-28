package diff

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// dataTypes is the user-defined types of the two states, by schema and name
// ("public.mood"). The rows of a column of such a type depend on them: on what
// the plan does to the type, and on the default of a domain.
type dataTypes struct {
	old, new map[string]*ir.Type
}

// find returns the type that a column or attribute of a table or type in
// schema names, or nil when it is not a type of that schema. The two states
// spell the schema differently when its name needs quoting (see
// ir.Table.DataKeyType), and both spellings are understood.
func (t dataTypes) find(types map[string]*ir.Type, schema, dataType string) *ir.Type {
	return types[schema+"."+unquoteIdent(stripSchemaPrefix(dataType, schema))]
}

// isNumeric follows domains of the managed schema to their base type.
// Domain base types may include modifiers, such as numeric(6,2).
func (t dataTypes) isNumeric(schema, dataType string) bool {
	seen := make(map[*ir.Type]bool)
	for strings.Contains(dataType, ".") && !strings.HasPrefix(dataType, "pg_catalog.") {
		domain := t.find(t.new, schema, dataType)
		if domain == nil || domain.Kind != ir.TypeKindDomain || seen[domain] {
			return false
		}
		seen[domain] = true
		dataType = domain.BaseType
	}
	return normalizeBaseTypeName(dataType) == "numeric"
}

// anyComposite reports whether visit holds for one of the composite types that
// a value of dataType holds and that both states have: the type itself, the
// element of an array, and what a composite, a domain or a range of the
// schema is made of, to any depth. visit gets the type as the database has it
// and as the schema files do.
func (t dataTypes) anyComposite(schema, dataType string, visit func(before, after *ir.Type) bool) bool {
	return t.walkComposite(schema, dataType, make(map[*ir.Type]bool), visit)
}

func (t dataTypes) walkComposite(schema, dataType string, seen map[*ir.Type]bool, visit func(before, after *ir.Type) bool) bool {
	dataType = strings.TrimSuffix(dataType, "[]")
	after := t.find(t.new, schema, dataType)
	if after == nil || seen[after] {
		return false
	}
	seen[after] = true
	switch after.Kind {
	case ir.TypeKindComposite:
		before := t.find(t.old, schema, dataType)
		if before != nil && before.Kind == ir.TypeKindComposite && visit(before, after) {
			return true
		}
		for _, attribute := range after.Columns {
			if t.walkComposite(schema, attribute.DataType, seen, visit) {
				return true
			}
		}
	case ir.TypeKindDomain:
		return t.walkComposite(schema, after.BaseType, seen, visit)
	case ir.TypeKindRange:
		return t.walkComposite(schema, after.Subtype, seen, visit)
	}
	return false
}

// rewrites reports whether the plan changes how the values of a type read, so
// that a row holding one is no longer what was read from the database:
// (1,2) is (1,2,) once its composite type has a third attribute.
//
// Only what the plan has a statement for counts, and of the changes to a type
// that is still in use, that is a composite type gaining, losing or retyping
// an attribute. An enum only gains labels, and a label keeps its text. A
// domain changes its default, its constraints or NOT NULL, none of which
// changes a value. A range is dropped and created again, which PostgreSQL
// refuses while a column uses it. Where the two states differ in another way
// (the base type of a domain, the kind of the type) the plan leaves the type,
// and the rows, as they are. Attributes that end up in another order than the
// schema files have them are an error: see attributeOrderError.
func (t dataTypes) rewrites(schema, dataType string) bool {
	return t.anyComposite(schema, dataType, func(before, after *ir.Type) bool {
		return !typesEqual(before, after)
	})
}

// attributeOrderError fails for a listed table with a data column that holds
// a composite type whose attributes the database will have in another order
// than the schema files once the plan has run.
//
// A composite value is written by position, as in (1,9,2), while the plan
// matches the attributes of a type by name: it drops those the files no
// longer have and adds the new ones, which PostgreSQL puts last (see
// generateAlterCompositeStatements). An attribute added in the middle,
// renamed, or moved leaves the database with another order than the files,
// and from then on the text of a row means one thing in the files and another
// in the database, in the rows this plan writes and in every row it leaves
// alone. The same text on both sides hides it, so no later plan would notice.
func (t dataTypes) attributeOrderError(table *ir.Table) error {
	for _, column := range table.DataColumns() {
		var err error
		t.anyComposite(table.Schema, column.DataType, func(before, after *ir.Type) bool {
			inFiles := make([]string, len(after.Columns))
			added := make(map[string]bool, len(after.Columns))
			for i, attribute := range after.Columns {
				inFiles[i] = attribute.Name
				added[attribute.Name] = true
			}
			// The attributes that stay, in the order they have, then the
			// new ones in the order of the files.
			var inDatabase []string
			for _, attribute := range before.Columns {
				if added[attribute.Name] {
					inDatabase = append(inDatabase, attribute.Name)
					delete(added, attribute.Name)
				}
			}
			for _, name := range inFiles {
				if added[name] {
					inDatabase = append(inDatabase, name)
				}
			}
			if slices.Equal(inFiles, inDatabase) {
				return false
			}
			err = fmt.Errorf("table %q: column %q holds values of composite type %q, whose attributes are (%s) %s and (%s) %s once this plan has run: a plan adds an attribute at the end and never moves one. A composite value is written by position, so the rows of the schema files would mean something else in the database. Declare the attributes in the order the database has them, with new ones last, or change the type in a migration of its own",
				table.Name, column.Name, after.Name, strings.Join(inFiles, ", "), desiredDataState, strings.Join(inDatabase, ", "), currentDataState)
			return true
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// addedAsNull reports whether a column the plan adds is known to be NULL in
// the rows the table has: it has no default, and neither has its domain. A
// domain created over another one has the default of that one as its own.
//
// It is not known where the default cannot be told from the IR. A type of
// another schema is not there, and may be a domain with a default. An
// INHERITS child takes a column of its parent with the default the parent
// gives it, whatever default the child ends up with.
//
// Known limitation: a domain of the managed schema that an extension owns is
// not in the IR either, and is taken to have no default.
//
// An identity column is numbered as well, but it is NOT NULL: no row wants
// NULL there, and every row is written without asking here.
func (t dataTypes) addedAsNull(table *ir.Table, column *ir.Column) bool {
	if column.DefaultValue != nil && *column.DefaultValue != "" {
		return false
	}
	if len(table.Inherits) > 0 {
		return false
	}
	if domain := t.find(t.new, table.Schema, column.DataType); domain != nil {
		return domain.Default == ""
	}
	// A type of pg_catalog is spelled without a schema, and has no dot.
	ofThisSchema := stripSchemaPrefix(column.DataType, table.Schema) != column.DataType
	return ofThisSchema || !strings.Contains(column.DataType, ".")
}
