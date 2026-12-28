package diff

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

func (cd *ColumnDiff) collectSQL(table *ir.Table, targetSchema string, collector *diffCollector) {
	for _, stmt := range cd.generateColumnSQL(table.Schema, table.Name, targetSchema) {
		collector.collect(&diffContext{
			Type:                DiffTypeTableColumn,
			Operation:           DiffOperationAlter,
			Path:                fmt.Sprintf("%s.%s.%s", table.Schema, table.Name, cd.New.Name),
			Source:              cd,
			CanRunInTransaction: true,
		}, stmt)
	}
}

// generateColumnSQL generates SQL statements for column modifications
func (cd *ColumnDiff) generateColumnSQL(tableSchema, tableName string, targetSchema string) []string {
	var statements []string
	qualifiedTableName := getTableNameWithSchema(tableSchema, tableName, targetSchema)
	if cd.Inherited {
		return cd.generateInheritedColumnSQL(qualifiedTableName)
	}

	// Handle data type changes - normalize types by stripping target schema prefix.
	// Base type names (without modifiers) drive cast-compatibility decisions,
	// while the full type strings (with numeric precision/scale, varchar length)
	// drive change detection and the emitted TYPE clause - otherwise a
	// numeric(18,6) -> numeric(20,6) change would be invisible here.
	oldBaseType := stripSchemaPrefix(cd.Old.DataType, targetSchema)
	newBaseType := stripSchemaPrefix(cd.New.DataType, targetSchema)
	newType := stripSchemaPrefix(comparableColumnType(cd.New), targetSchema)

	// Check if there's a type change AND the column has a default value
	// When a USING clause is needed, we must: DROP DEFAULT -> ALTER TYPE -> SET DEFAULT
	// because PostgreSQL can't automatically cast default values during type changes with USING
	// A collation change has no ALTER form of its own; it rides on ALTER COLUMN
	// TYPE, where an omitted COLLATE resets to the type's default (issue #593).
	newCollation := stripSchemaPrefix(cd.New.Collation, targetSchema)
	hasTypeChange := columnTypeChanged(cd.Old, cd.New, targetSchema)
	newTypeClause := newType
	if newCollation != "" {
		newTypeClause += " COLLATE " + newCollation
	}
	oldDefault := cd.Old.DefaultValue
	newDefault := cd.New.DefaultValue
	hasOldDefault := oldDefault != nil && *oldDefault != ""
	needsUsing := hasTypeChange && needsUsingClause(oldBaseType, newBaseType)

	// A STORED generated column turning into a plain column keeps its current
	// values and simply stops being recomputed (issue #591). Emit it first so
	// the remaining clauses (type, default, NOT NULL) act on a plain column.
	// VIRTUAL -> plain and the other transitions without an ALTER form are
	// handled by re-creating the column instead (see generatedColumnNeedsRecreate).
	if cd.Old.IsGenerated && !cd.New.IsGenerated {
		sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP EXPRESSION;",
			qualifiedTableName, ir.QuoteIdentifier(cd.New.Name))
		statements = append(statements, sql)
	}

	// If type is changing with USING clause and there's an existing default, drop the default first
	if needsUsing && hasOldDefault {
		sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT;",
			qualifiedTableName, ir.QuoteIdentifier(cd.New.Name))
		statements = append(statements, sql)
	}

	// Handle data type changes
	if hasTypeChange {
		// Check if we need a USING clause for the type conversion
		// This is required when converting from text-like types to custom types (like ENUMs)
		// because PostgreSQL cannot implicitly cast these types
		if needsUsing {
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s USING %s::%s;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name), newTypeClause, ir.QuoteIdentifier(cd.New.Name), newType)
			statements = append(statements, sql)
		} else {
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name), newTypeClause)
			statements = append(statements, sql)
		}
	}

	// Handle generation expression changes (issue #591). SET EXPRESSION AS
	// (PostgreSQL 17+) recomputes STORED values in place; on older servers the
	// column is re-created instead and never reaches this point.
	if cd.Old.IsGenerated && cd.New.IsGenerated && generatedExpr(cd.Old) != generatedExpr(cd.New) {
		sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET EXPRESSION AS (%s);",
			qualifiedTableName, ir.QuoteIdentifier(cd.New.Name), generatedExpr(cd.New))
		statements = append(statements, sql)
	}

	// Handle nullable changes
	if cd.Old.IsNullable != cd.New.IsNullable {
		if cd.New.IsNullable {
			// DROP NOT NULL
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name))
			statements = append(statements, sql)
		} else {
			// ADD NOT NULL - generate canonical SQL only
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name))
			statements = append(statements, sql)
		}
	} else if !cd.New.IsNullable && cd.Old.InvalidNotNullConstraint != "" {
		// Both sides are NOT NULL, but the current constraint was added NOT VALID
		// (PG18+) and never validated, e.g. an interrupted online apply. Finish
		// the job so existing rows are actually checked (issue #564).
		sql := fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;",
			qualifiedTableName, ir.QuoteIdentifier(cd.Old.InvalidNotNullConstraint))
		statements = append(statements, sql)
	}

	// Handle default value changes
	// When USING clause was needed, we dropped the default above, so re-add it if there's a new default
	// When USING clause was NOT needed, handle default changes normally
	if needsUsing && hasOldDefault {
		// Default was dropped above; add new default if specified
		if newDefault != nil && *newDefault != "" {
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name), *newDefault)
			statements = append(statements, sql)
		}
	} else {
		// Normal default value change handling (no USING clause involved)
		// We only drop default values when they are not sequences
		// Sequences are automatically handled by the DROP CASCADE statement
		if oldDefault != nil && newDefault == nil && !strings.HasPrefix(*oldDefault, "nextval(") {
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name))
			statements = append(statements, sql)
		}
		if (oldDefault == nil && newDefault != nil) || (oldDefault != nil && newDefault != nil && *oldDefault != *newDefault) {
			sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s;",
				qualifiedTableName, ir.QuoteIdentifier(cd.New.Name), *newDefault)
			statements = append(statements, sql)
		}
	}

	// Handle identity column changes
	if cd.Old.Identity != nil && (cd.New.Identity == nil || cd.Old.Identity.Generation != cd.New.Identity.Generation) {
		sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP IDENTITY;",
			qualifiedTableName, ir.QuoteIdentifier(cd.New.Name))
		statements = append(statements, sql)
	}
	if cd.New.Identity != nil && (cd.Old.Identity == nil || cd.Old.Identity.Generation != cd.New.Identity.Generation) {
		sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s ADD %s;",
			qualifiedTableName, ir.QuoteIdentifier(cd.New.Name), FormatIdentityClause(cd.New))
		statements = append(statements, sql)
	}

	return statements
}

// generateInheritedColumnSQL generates the modifications a child table may
// make to a column it inherits: its DEFAULT, with ALTER TABLE ONLY so it
// stays on the child, and its NOT NULL (see inherit.go). The remaining
// differences of such a column are the parent's to change, and recurse from
// there.
func (cd *ColumnDiff) generateInheritedColumnSQL(qualifiedTableName string) []string {
	var statements []string
	tableName := "ONLY " + qualifiedTableName
	column := ir.QuoteIdentifier(cd.New.Name)
	// A child may give an inherited generated column its own expression;
	// SET EXPRESSION AS (PostgreSQL 17+) changes it in place, with ONLY so
	// the child's own children keep theirs.
	if cd.Old.IsGenerated && cd.New.IsGenerated && generatedExpr(cd.Old) != generatedExpr(cd.New) {
		statements = append(statements, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET EXPRESSION AS (%s);", tableName, column, generatedExpr(cd.New)))
	}
	if cd.Old.IsNullable != cd.New.IsNullable {
		if cd.New.IsNullable {
			statements = append(statements, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL;", qualifiedTableName, column))
		} else {
			statements = append(statements, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL;", qualifiedTableName, column))
		}
	} else if !cd.New.IsNullable && cd.Old.InvalidNotNullConstraint != "" {
		// Finish a NOT NULL constraint left NOT VALID by an interrupted online
		// apply (PostgreSQL 18+, issue #564), as the ordinary column path does
		statements = append(statements, fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;", qualifiedTableName, ir.QuoteIdentifier(cd.Old.InvalidNotNullConstraint)))
	}
	oldDefault, newDefault := columnDefault(cd.Old), columnDefault(cd.New)
	switch {
	case newDefault != "" && newDefault != oldDefault:
		statements = append(statements, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s;", tableName, column, newDefault))
	case newDefault == "" && oldDefault != "":
		statements = append(statements, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT;", tableName, column))
	}
	return statements
}

// inheritedColumnChanged reports whether the parts of an inherited column a
// child controls differ: DEFAULT, NOT NULL (including one still awaiting
// validation, issue #564), the generation expression and the comment.
func inheritedColumnChanged(old, new *ir.Column) bool {
	return old.IsNullable != new.IsNullable ||
		(!new.IsNullable && old.InvalidNotNullConstraint != "") ||
		columnDefault(old) != columnDefault(new) ||
		generatedExpr(old) != generatedExpr(new) ||
		old.Comment != new.Comment
}

// needsUsingClause determines if a type conversion requires a USING clause.
//
// PostgreSQL rejects bare ALTER COLUMN TYPE when no implicit cast exists between
// the old and new types (SQLSTATE 42804). When the base type names differ, we
// always emit USING col::newtype — a redundant USING is harmless when an implicit
// cast exists, but a missing one breaks the migration. When only modifiers change
// (e.g. numeric(18,6) → numeric(20,6)), no USING is needed.
func needsUsingClause(oldType, newType string) bool {
	oldNorm := normalizeBaseTypeName(oldType)
	newNorm := normalizeBaseTypeName(newType)
	if oldNorm == newNorm {
		// Assignment coercion rejects a bit string of a different length, so
		// widening bit(n) needs an explicit cast, which zero-pads (issue #699).
		// Narrowing is left without one: the cast would silently drop bits.
		return oldNorm == "bit" && typeModifierLength(newType) > typeModifierLength(oldType)
	}
	return true
}

// typeModifierLength returns n from a type like "bit(n)", or 0 if absent.
func typeModifierLength(typeName string) int {
	open := strings.Index(typeName, "(")
	if open == -1 {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSuffix(typeName[open+1:], ")"))
	return n
}

func normalizeBaseTypeName(typeName string) string {
	t := typeName
	if open := strings.Index(t, "("); open != -1 {
		if close := strings.Index(t[open:], ")"); close != -1 {
			t = t[:open] + t[open+close+1:]
		} else {
			t = t[:open]
		}
	}
	t = strings.TrimPrefix(t, "pg_catalog.")
	if !strings.Contains(t, "\"") {
		t = strings.ToLower(t)
	}
	return t
}

// columnTypeChanged reports whether moving from old to new emits ALTER COLUMN
// ... TYPE: a different type (including precision/scale/length modifiers) or
// collation. Any such ALTER fails while a view reads the column (issue #707).
func columnTypeChanged(old, new *ir.Column, targetSchema string) bool {
	return stripSchemaPrefix(comparableColumnType(old), targetSchema) != stripSchemaPrefix(comparableColumnType(new), targetSchema) ||
		stripSchemaPrefix(old.Collation, targetSchema) != stripSchemaPrefix(new.Collation, targetSchema)
}

// comparableColumnType returns the column's data type including any
// precision/scale/length modifiers, for use in type-change detection and
// the emitted ALTER ... TYPE clause. Unlike formatColumnDataType it does
// not expand SERIAL: serial is integer + sequence-default sugar, and
// serial<->integer/identity transitions are handled by the sequence and
// identity machinery rather than a TYPE change.
func comparableColumnType(column *ir.Column) string {
	if isSerialColumn(column) {
		return column.DataType
	}
	return formatColumnDataType(column)
}

// columnsEqual compares two columns for equality
// targetSchema is used to normalize type names before comparison
func columnsEqual(old, new *ir.Column, targetSchema string) bool {
	if old.Name != new.Name {
		return false
	}
	// Normalize types by stripping target schema prefix before comparison.
	// Use comparableColumnType so type modifiers (numeric precision/scale,
	// varchar length) are included - DataType alone is just "numeric" for
	// both numeric(18,6) and numeric(20,6).
	oldType := stripSchemaPrefix(comparableColumnType(old), targetSchema)
	newType := stripSchemaPrefix(comparableColumnType(new), targetSchema)
	if oldType != newType {
		return false
	}
	if stripSchemaPrefix(old.Collation, targetSchema) != stripSchemaPrefix(new.Collation, targetSchema) {
		return false
	}
	if old.IsNullable != new.IsNullable {
		return false
	}
	// A NOT NULL constraint that is still NOT VALID must be validated to reach
	// the desired NOT NULL state (issue #564).
	if !new.IsNullable && old.InvalidNotNullConstraint != "" {
		return false
	}

	// Compare default values (already normalized by ir.normalizeColumn)
	if (old.DefaultValue == nil) != (new.DefaultValue == nil) {
		return false
	}
	if old.DefaultValue != nil && new.DefaultValue != nil && *old.DefaultValue != *new.DefaultValue {
		return false
	}

	// Compare max length
	if (old.MaxLength == nil) != (new.MaxLength == nil) {
		return false
	}
	if old.MaxLength != nil && new.MaxLength != nil && *old.MaxLength != *new.MaxLength {
		return false
	}

	// Compare identity columns
	if (old.Identity == nil) != (new.Identity == nil) {
		return false
	}
	if old.Identity != nil && new.Identity != nil {
		if old.Identity.Generation != new.Identity.Generation {
			return false
		}
	}

	// Compare comments
	if old.Comment != new.Comment {
		return false
	}

	// Compare the generation clause (issue #591)
	if generatedColumnChanged(old, new) {
		return false
	}

	return true
}

// generatedExpr returns the generation expression of a column, or "" when the
// column is not generated.
func generatedExpr(c *ir.Column) string {
	if !c.IsGenerated || c.GeneratedExpr == nil {
		return ""
	}
	return *c.GeneratedExpr
}

// generatedColumnChanged reports whether the generation clause differs between
// two versions of a column: plain vs generated, STORED vs VIRTUAL, or the
// expression itself. Both expressions come from pg_get_expr on the same
// inspector, so they compare textually (issue #591).
func generatedColumnChanged(old, new *ir.Column) bool {
	if old.IsGenerated != new.IsGenerated {
		return true
	}
	if !new.IsGenerated {
		return false
	}
	return old.GeneratedKind != new.GeneratedKind || generatedExpr(old) != generatedExpr(new)
}

// generatedColumnNeedsRecreate reports whether a generation-clause change can
// only be applied by dropping and re-adding the column. PostgreSQL has no ALTER
// form for turning a plain column into a generated one, for switching between
// STORED and VIRTUAL, or for dropping the expression of a VIRTUAL column, and
// ALTER COLUMN ... SET EXPRESSION AS only exists on PostgreSQL 17+. A generated
// column holds no data of its own, so recreating it loses nothing; the indexes
// and constraints that DROP COLUMN takes with it are re-created by diffTables.
// targetMajorVersion 0 means unknown and is treated as a current server.
func generatedColumnNeedsRecreate(old, new *ir.Column, targetMajorVersion int) bool {
	if !generatedColumnChanged(old, new) {
		return false
	}
	switch {
	case !old.IsGenerated:
		// plain -> generated
		return true
	case !new.IsGenerated:
		// generated -> plain: DROP EXPRESSION only works on STORED columns.
		// A VIRTUAL column has no stored values to keep (which is why
		// PostgreSQL refuses DROP EXPRESSION for it), so the re-created
		// plain column starts out NULL; the plan shows it as dropped + added.
		return old.GeneratedKind == "v"
	case old.GeneratedKind != new.GeneratedKind:
		return true
	default:
		// expression change: SET EXPRESSION AS needs PostgreSQL 17+
		return targetMajorVersion != 0 && targetMajorVersion < 17
	}
}
