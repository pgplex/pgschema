package diff

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pgplex/pgschema/ir"
)

// generateCreateTypesSQL generates CREATE TYPE statements. A type listed in
// replaced (by graph key) is an existing one whose definition changed and has
// no ALTER: the drop phase dropped the old definition, and the new one is
// created here in the slot a new type of that definition gets. The step's
// source is the typeDiff, so the plan ties the drop and the create together.
func generateCreateTypesSQL(types []*ir.Type, replaced map[string]*typeDiff, targetSchema string, collector *diffCollector) {
	// Sort types topologically to handle dependencies (e.g., composite types referencing enum types)
	sortedTypes := topologicallySortTypes(types)

	for _, typeObj := range sortedTypes {
		var source DiffSource = typeObj
		if diff, ok := replaced[typeGraphKey(typeObj.Schema, typeObj.Name)]; ok {
			source = diff
		}
		sql := generateTypeSQL(typeObj, targetSchema, collector.qualifySchema)

		// Determine DiffType based on type kind

		// Create context for this statement
		var diffType DiffType
		if typeObj.Kind == ir.TypeKindDomain {
			diffType = DiffTypeDomain
		} else {
			diffType = DiffTypeType
		}

		context := &diffContext{
			Type:                diffType,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s", typeObj.Schema, typeObj.Name),
			Source:              source,
			CanRunInTransaction: true,
		}

		statements := []SQLStatement{{SQL: sql, CanRunInTransaction: true}}

		// CREATE DOMAIN does not accept NOT VALID: a constraint that is not
		// validated is added right after the domain, in the same step
		// (issue #789).
		if typeObj.Kind == ir.TypeKindDomain {
			domainName := qualifyEntityNameMode(typeObj.Schema, typeObj.Name, targetSchema, collector.qualifySchema)
			for _, constraint := range typeObj.Constraints {
				if constraint.NotValid {
					statements = append(statements, SQLStatement{SQL: alterDomainAddConstraintSQL(domainName, constraint), CanRunInTransaction: true})
				}
			}
		}

		collector.collectStatements(context, statements)

		// A replaced type was dropped first, which discards its comment
		// along with its ACL: re-emit the desired comment right after the
		// recreation, so a collation change does not erase the domain's
		// documentation (issue #731).
		if _, ok := replaced[typeGraphKey(typeObj.Schema, typeObj.Name)]; ok && typeObj.Comment != "" {
			// Pass the replacement's source, not typeObj: the CREATE step
			// above is sourced from the typeDiff, and plan counts create
			// steps sharing a source as one addition. Sourcing the
			// comment from typeObj would count the recreated domain twice.
			generateTypeComment(typeObj, source, targetSchema, diffType, DiffOperationCreate, collector)
		}
	}
}

// generateTypeComment generates a COMMENT ON DOMAIN (for domains) or COMMENT
// ON TYPE statement. The caller supplies the step's source: for a recreated
// type that is the replacement's typeDiff, so the comment counts with the
// CREATE as one addition rather than a second one.
func generateTypeComment(typeObj *ir.Type, source DiffSource, targetSchema string, diffType DiffType, operation DiffOperation, collector *diffCollector) {
	typeName := qualifyEntityNameMode(typeObj.Schema, typeObj.Name, targetSchema, collector.qualifySchema)

	keyword := "TYPE"
	if typeObj.Kind == ir.TypeKindDomain {
		keyword = "DOMAIN"
	}

	var sql string
	if typeObj.Comment == "" {
		sql = fmt.Sprintf("COMMENT ON %s %s IS NULL;", keyword, typeName)
	} else {
		sql = fmt.Sprintf("COMMENT ON %s %s IS %s;", keyword, typeName, quoteString(typeObj.Comment))
	}

	collector.collect(&diffContext{
		Type:                diffType,
		Operation:           operation,
		Path:                fmt.Sprintf("%s.%s", typeObj.Schema, typeObj.Name),
		Source:              source,
		CanRunInTransaction: true,
	}, sql)
}

// generateModifyEnumsSQL generates ALTER TYPE ... ADD VALUE statements
func generateModifyEnumsSQL(diffs []*typeDiff, targetSchema string, collector *diffCollector) {
	for _, diff := range diffs {
		if diff.Old.Kind != ir.TypeKindEnum || diff.New.Kind != ir.TypeKindEnum {
			continue
		}
		for _, stmt := range generateAlterTypeEnumStatements(diff.Old, diff.New, targetSchema) {
			context := &diffContext{
				Type:                DiffTypeType,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
				Source:              diff,
				CanRunInTransaction: true,
				// A new enum label cannot be used until ADD VALUE commits
				RequiresCommitAfter: true,
			}
			collector.collect(context, stmt)
		}
	}
}

// generateDropCompositeAttributesSQL generates the ALTER TYPE ... DROP
// ATTRIBUTE statements of the modified composite types (issue #625). It runs
// in the drop phase, after the dropped views (one that reads the attribute
// blocks the drop) and before the dropped types (the attribute may be the
// last use of one). PostgreSQL refuses the drop while a kept view still reads
// the attribute; as for a replaced range, its error is the honest outcome,
// and the user changes that view in the same file to proceed.
func generateDropCompositeAttributesSQL(diffs []*typeDiff, targetSchema string, collector *diffCollector) {
	for _, diff := range diffs {
		if diff.Old.Kind != ir.TypeKindComposite || diff.New.Kind != ir.TypeKindComposite {
			continue
		}
		for _, stmt := range generateDropCompositeAttributeStatements(diff.Old, diff.New, targetSchema, collector.qualifySchema) {
			collectCompositeAlter(diff, stmt, collector)
		}
	}
}

type compositeAttributeStage int

const (
	afterEarlyTypes compositeAttributeStage = iota
	afterFirstTables
	afterFunctionTypes
	afterSecondTables
	afterTableTypes
	afterThirdTables
)

// planCompositeAttributeStages schedules each attribute after its type exists.
// PostgreSQL appends new attributes, so moving a row-typed addition keeps it
// behind preceding additions and moves any that follow it along with it.
// The second result gives the earliest table batch that can store each
// composite whose attribute type changes after the first or second batch.
func planCompositeAttributeStages(diffs []*typeDiff, earliest func(*ir.Type, *ir.TypeColumn) compositeAttributeStage) (map[*ir.TypeColumn]compositeAttributeStage, map[string]int) {
	stages := make(map[*ir.TypeColumn]compositeAttributeStage)
	storageBatches := make(map[string]int)
	for _, diff := range diffs {
		if diff.Old.Kind != ir.TypeKindComposite || diff.New.Kind != ir.TypeKindComposite {
			continue
		}
		oldAttrs := make(map[string]string, len(diff.Old.Columns))
		for _, attr := range diff.Old.Columns {
			oldAttrs[attr.Name] = attr.DataType
		}
		typeKey := typeGraphKey(diff.New.Schema, diff.New.Name)
		lastAddition := afterEarlyTypes
		rowTypeAdded := false
		for _, attr := range diff.New.Columns {
			stage := earliest(diff.New, attr)
			if oldType, exists := oldAttrs[attr.Name]; !exists {
				rowTypeAdded = rowTypeAdded || stage == afterFirstTables || stage == afterSecondTables || stage == afterThirdTables
				lastAddition = max(stage, lastAddition)
				if rowTypeAdded {
					stage = lastAddition
				}
			} else if oldType != attr.DataType {
				// PostgreSQL rejects a type change once a table column
				// stores the composite.
				switch stage {
				case afterFirstTables:
					storageBatches[typeKey] = max(storageBatches[typeKey], 1)
				case afterSecondTables:
					storageBatches[typeKey] = 2
				}
			}
			stages[attr] = stage
		}
	}
	return stages, storageBatches
}

// generateModifyCompositesSQL generates the ALTER TYPE ... ADD ATTRIBUTE and
// ALTER ATTRIBUTE ... TYPE statements of the modified composite types for the
// attributes include accepts. The create phase calls it after the batches
// that create their prerequisite types and table row types (#625, #705).
// PostgreSQL refuses ALTER
// ATTRIBUTE ... TYPE while a table column uses the composite; as for a
// replaced range, its error is the honest outcome, and the user changes that
// column in the same file to proceed.
func generateModifyCompositesSQL(diffs []*typeDiff, targetSchema string, collector *diffCollector, include func(*ir.Type, *ir.TypeColumn) bool) {
	for _, diff := range diffs {
		if diff.Old.Kind != ir.TypeKindComposite || diff.New.Kind != ir.TypeKindComposite {
			continue
		}
		for _, stmt := range generateAlterCompositeStatements(diff.Old, diff.New, targetSchema, collector.qualifySchema, include) {
			collectCompositeAlter(diff, stmt, collector)
		}
	}
}

func collectCompositeAlter(diff *typeDiff, stmt string, collector *diffCollector) {
	collector.collect(&diffContext{
		Type:                DiffTypeType,
		Operation:           DiffOperationAlter,
		Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
		Source:              diff,
		CanRunInTransaction: true,
	}, stmt)
}

// generateModifyDomainsSQL generates ALTER DOMAIN statements
func generateModifyDomainsSQL(diffs []*typeDiff, targetSchema string, collector *diffCollector) {
	for _, diff := range diffs {
		if diff.Old.Kind != ir.TypeKindDomain || diff.New.Kind != ir.TypeKindDomain {
			continue
		}
		for _, stmt := range generateAlterDomainStatements(diff.Old, diff.New, targetSchema) {
			context := &diffContext{
				Type:                DiffTypeDomain,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
				Source:              diff,
				CanRunInTransaction: true,
			}
			collector.collect(context, stmt)
		}
	}
}

// generateDropTypesSQL generates DROP TYPE statements, dependents first: a
// domain over an enum, a composite with a range attribute or a range over a
// domain must go before the type it is built on (RESTRICT refuses otherwise).
func generateDropTypesSQL(types []*ir.Type, targetSchema string, collector *diffCollector) {
	sortedTypes := make([]*ir.Type, len(types))
	copy(sortedTypes, types)
	sort.Slice(sortedTypes, func(i, j int) bool {
		return sortedTypes[i].Name < sortedTypes[j].Name
	})
	sortedTypes = reverseSlice(topologicallySortTypes(sortedTypes))

	for _, typeObj := range sortedTypes {
		generateDropTypeSQL(typeObj, typeObj, targetSchema, collector)
	}
}

// generateDropTypeSQL emits the DROP for one type. source is the plan step's
// source: the type itself, or the typeDiff when the drop is the first half of
// a replacement.
func generateDropTypeSQL(typeObj *ir.Type, source DiffSource, targetSchema string, collector *diffCollector) {
	typeName := qualifyEntityName(typeObj.Schema, typeObj.Name, targetSchema)

	var sql string
	if typeObj.Kind == ir.TypeKindDomain {
		sql = fmt.Sprintf("DROP DOMAIN IF EXISTS %s RESTRICT;", typeName)
	} else {
		sql = fmt.Sprintf("DROP TYPE IF EXISTS %s RESTRICT;", typeName)
	}

	var diffType DiffType
	if typeObj.Kind == ir.TypeKindDomain {
		diffType = DiffTypeDomain
	} else {
		diffType = DiffTypeType
	}

	collector.collect(&diffContext{
		Type:                diffType,
		Operation:           DiffOperationDrop,
		Path:                fmt.Sprintf("%s.%s", typeObj.Schema, typeObj.Name),
		Source:              source,
		CanRunInTransaction: true,
	}, sql)
}

// generateAlterTypeEnumStatements generates ALTER TYPE ADD VALUE statements for enum changes
func generateAlterTypeEnumStatements(oldType, newType *ir.Type, targetSchema string) []string {
	var statements []string

	// Create a map of old enum values for quick lookup
	oldValues := make(map[string]int)
	for i, value := range oldType.EnumValues {
		oldValues[value] = i
	}

	// Find new values and their positions
	typeName := qualifyEntityName(newType.Schema, newType.Name, targetSchema)

	for i, newValue := range newType.EnumValues {
		if _, exists := oldValues[newValue]; !exists {
			// This is a new value, generate ALTER TYPE ADD VALUE statement
			var stmt string
			if i == 0 {
				// Add at the beginning
				stmt = fmt.Sprintf("ALTER TYPE %s ADD VALUE %s BEFORE %s;", typeName, quoteString(newValue), quoteString(newType.EnumValues[1]))
			} else if i == len(newType.EnumValues)-1 {
				// Add at the end
				stmt = fmt.Sprintf("ALTER TYPE %s ADD VALUE %s AFTER %s;", typeName, quoteString(newValue), quoteString(newType.EnumValues[i-1]))
			} else {
				// Add in the middle
				stmt = fmt.Sprintf("ALTER TYPE %s ADD VALUE %s AFTER %s;", typeName, quoteString(newValue), quoteString(newType.EnumValues[i-1]))
			}
			statements = append(statements, stmt)
		}
	}

	return statements
}

// generateDropCompositeAttributeStatements generates a DROP ATTRIBUTE for
// each attribute of oldType that newType no longer has. Attributes are
// matched by name, like table columns.
func generateDropCompositeAttributeStatements(oldType, newType *ir.Type, targetSchema string, qualifySchema bool) []string {
	var statements []string
	typeName := qualifyEntityNameMode(newType.Schema, newType.Name, targetSchema, qualifySchema)

	kept := make(map[string]bool, len(newType.Columns))
	for _, attr := range newType.Columns {
		kept[attr.Name] = true
	}
	for _, attr := range oldType.Columns {
		if !kept[attr.Name] {
			statements = append(statements, fmt.Sprintf("ALTER TYPE %s DROP ATTRIBUTE %s;", typeName, ir.QuoteIdentifier(attr.Name)))
		}
	}
	return statements
}

// generateAlterCompositeStatements generates, for the attributes of newType
// that include accepts (every one when include is nil), an ADD ATTRIBUTE for
// a new one and an ALTER ATTRIBUTE ... TYPE for one whose data type changed,
// in the order the new definition lists them. Attributes are matched by
// name, like table columns; ADD ATTRIBUTE always appends, so, as with table
// columns, the position of an attribute inserted in the middle of the
// definition is not reproduced.
func generateAlterCompositeStatements(oldType, newType *ir.Type, targetSchema string, qualifySchema bool, include func(*ir.Type, *ir.TypeColumn) bool) []string {
	var statements []string
	typeName := qualifyEntityNameMode(newType.Schema, newType.Name, targetSchema, qualifySchema)

	oldAttrs := make(map[string]*ir.TypeColumn, len(oldType.Columns))
	for _, attr := range oldType.Columns {
		oldAttrs[attr.Name] = attr
	}

	for _, attr := range newType.Columns {
		if include != nil && !include(newType, attr) {
			continue
		}
		dataType := stripSchemaPrefixMode(attr.DataType, targetSchema, qualifySchema)
		oldAttr, exists := oldAttrs[attr.Name]
		switch {
		case !exists:
			statements = append(statements, fmt.Sprintf("ALTER TYPE %s ADD ATTRIBUTE %s %s;", typeName, ir.QuoteIdentifier(attr.Name), dataType))
		case oldAttr.DataType != attr.DataType:
			statements = append(statements, fmt.Sprintf("ALTER TYPE %s ALTER ATTRIBUTE %s TYPE %s;", typeName, ir.QuoteIdentifier(attr.Name), dataType))
		}
	}

	return statements
}

// generateAlterDomainStatements generates ALTER DOMAIN statements for domain changes
func generateAlterDomainStatements(oldDomain, newDomain *ir.Type, targetSchema string) []string {
	var statements []string
	domainName := qualifyEntityName(newDomain.Schema, newDomain.Name, targetSchema)

	// A collation change has no ALTER DOMAIN form: the domain is dropped
	// and recreated (see replacedTypes), which carries the whole new
	// definition, so no ALTER statements apply (issue #731).
	if oldDomain.Collation != newDomain.Collation {
		return nil
	}

	// Check if default value changed
	if oldDomain.Default != newDomain.Default {
		if newDomain.Default == "" {
			statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s DROP DEFAULT;", domainName))
		} else {
			statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s SET DEFAULT %s;", domainName, newDomain.Default))
		}
	}

	// Check if NOT NULL changed
	if oldDomain.NotNull != newDomain.NotNull {
		if newDomain.NotNull {
			statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s SET NOT NULL;", domainName))
		} else {
			statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s DROP NOT NULL;", domainName))
		}
	}

	// Check constraints changes
	// Create maps for easier comparison
	oldConstraints := make(map[string]*ir.DomainConstraint)
	for _, c := range oldDomain.Constraints {
		key := c.Name
		if key == "" {
			key = c.Definition
		}
		oldConstraints[key] = c
	}

	newConstraints := make(map[string]*ir.DomainConstraint)
	for _, c := range newDomain.Constraints {
		key := c.Name
		if key == "" {
			key = c.Definition
		}
		newConstraints[key] = c
	}

	// Drop removed constraints
	for key, oldConstraint := range oldConstraints {
		if newConstraint, exists := newConstraints[key]; !exists {
			// Constraint was removed
			if oldConstraint.Name != "" {
				statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s DROP CONSTRAINT %s;", domainName, ir.QuoteIdentifier(oldConstraint.Name)))
			}
			// Note: unnamed constraints cannot be dropped individually
		} else if oldConstraint.Name != "" && domainConstraintNeedsRecreate(oldConstraint, newConstraint) {
			// Constraint exists but definition or validity changed - need to drop and recreate
			statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s DROP CONSTRAINT %s;", domainName, ir.QuoteIdentifier(oldConstraint.Name)))
		}
	}

	// Add new constraints, and validate the ones that are now valid
	for key, newConstraint := range newConstraints {
		oldConstraint, exists := oldConstraints[key]
		switch {
		case !exists || domainConstraintNeedsRecreate(oldConstraint, newConstraint):
			// Either new constraint or definition or validity changed
			statements = append(statements, alterDomainAddConstraintSQL(domainName, newConstraint))
		case oldConstraint.NotValid && !newConstraint.NotValid && newConstraint.Name != "":
			// Same definition, no longer NOT VALID: validate it in place
			// rather than dropping and adding it again
			statements = append(statements, fmt.Sprintf("ALTER DOMAIN %s VALIDATE CONSTRAINT %s;", domainName, ir.QuoteIdentifier(newConstraint.Name)))
		}
	}

	return statements
}

// domainConstraintNeedsRecreate reports whether an existing domain constraint
// must be dropped and added again to reach the desired one: its definition
// changed, or it is validated and the desired one is NOT VALID, which no
// ALTER DOMAIN can undo. Table CHECK constraints are recreated alike.
func domainConstraintNeedsRecreate(oldConstraint, newConstraint *ir.DomainConstraint) bool {
	return oldConstraint.Definition != newConstraint.Definition || (!oldConstraint.NotValid && newConstraint.NotValid)
}

// alterDomainAddConstraintSQL generates the ALTER DOMAIN ... ADD statement of
// a domain constraint, with NOT VALID when the constraint is not validated.
func alterDomainAddConstraintSQL(domainName string, constraint *ir.DomainConstraint) string {
	constraintDef := constraint.Definition
	if constraint.NotValid {
		constraintDef += " NOT VALID"
	}
	if constraint.Name == "" {
		return fmt.Sprintf("ALTER DOMAIN %s ADD %s;", domainName, constraintDef)
	}
	return fmt.Sprintf("ALTER DOMAIN %s ADD CONSTRAINT %s %s;", domainName, ir.QuoteIdentifier(constraint.Name), constraintDef)
}

// generateTypeSQL generates CREATE TYPE statement
func generateTypeSQL(typeObj *ir.Type, targetSchema string, qualifySchema bool) string {
	// Only include type name without schema if it's in the target schema (unless
	// forced qualification is on).
	typeName := qualifyEntityNameMode(typeObj.Schema, typeObj.Name, targetSchema, qualifySchema)

	switch typeObj.Kind {
	case ir.TypeKindEnum:
		if len(typeObj.EnumValues) == 0 {
			return fmt.Sprintf("CREATE TYPE %s AS ENUM ();", typeName)
		}

		// Use multi-line format for better readability
		var lines []string
		lines = append(lines, fmt.Sprintf("CREATE TYPE %s AS ENUM (", typeName))
		for i, value := range typeObj.EnumValues {
			if i == len(typeObj.EnumValues)-1 {
				// Last value, no comma
				lines = append(lines, fmt.Sprintf("    %s", quoteString(value)))
			} else {
				// Not last value, add comma
				lines = append(lines, fmt.Sprintf("    %s,", quoteString(value)))
			}
		}
		lines = append(lines, ");")
		return strings.Join(lines, "\n")
	case ir.TypeKindComposite:
		var attributes []string
		for _, attr := range typeObj.Columns {
			// Strip schema prefix from data type if it matches the target schema
			dataType := stripSchemaPrefixMode(attr.DataType, targetSchema, qualifySchema)
			attributes = append(attributes, fmt.Sprintf("%s %s", ir.QuoteIdentifier(attr.Name), dataType))
		}
		return fmt.Sprintf("CREATE TYPE %s AS (%s);", typeName, strings.Join(attributes, ", "))
	case ir.TypeKindDomain:
		// Keep the base type consistent with composite attribute types: preserve a
		// cross-schema (or target-schema) prefix under forced qualification, strip the
		// target-schema prefix otherwise. Note: same-schema user-defined base types are
		// stored bare by the inspector, so this cannot *add* a prefix to them.
		baseType := stripSchemaPrefixMode(typeObj.BaseType, targetSchema, qualifySchema)

		// COLLATE follows the base type, as in CREATE DOMAIN ... COLLATE.
		// The inspector leaves it empty when the domain uses its base type's
		// default collation (issue #731).
		if typeObj.Collation != "" {
			baseType += " COLLATE " + stripSchemaPrefixMode(typeObj.Collation, targetSchema, qualifySchema)
		}

		// NOT VALID constraints are not part of CREATE DOMAIN: the caller
		// adds them with ALTER DOMAIN once the domain exists (issue #789).
		var inlineConstraints []*ir.DomainConstraint
		for _, constraint := range typeObj.Constraints {
			if !constraint.NotValid {
				inlineConstraints = append(inlineConstraints, constraint)
			}
		}

		// Use multi-line format for better readability if there are constraints
		hasConstraints := len(inlineConstraints) > 0 || typeObj.NotNull || typeObj.Default != ""

		if !hasConstraints {
			return fmt.Sprintf("CREATE DOMAIN %s AS %s;", typeName, baseType)
		}

		// Multi-line format
		lines := []string{fmt.Sprintf("CREATE DOMAIN %s AS %s", typeName, baseType)}

		if typeObj.Default != "" {
			lines = append(lines, fmt.Sprintf("  DEFAULT %s", typeObj.Default))
		}
		if typeObj.NotNull {
			lines = append(lines, "  NOT NULL")
		}

		// Add domain constraints (CHECK constraints)
		// Normalize VALUE to uppercase for consistency
		for _, constraint := range inlineConstraints {
			constraintDef := constraint.Definition
			if constraint.Name != "" {
				lines = append(lines, fmt.Sprintf("  CONSTRAINT %s %s", ir.QuoteIdentifier(constraint.Name), constraintDef))
			} else {
				lines = append(lines, fmt.Sprintf("  %s", constraintDef))
			}
		}

		return strings.Join(lines, "\n") + ";"
	case ir.TypeKindRange:
		// Options in pg_dump's order, each only when it carries information:
		// the inspector leaves the opclass and collation empty when they are
		// the subtype's defaults, and the multirange name is printed only when
		// it is not the one PostgreSQL would pick.
		subtype := stripSchemaPrefixMode(typeObj.Subtype, targetSchema, qualifySchema)
		lines := []string{fmt.Sprintf("    subtype = %s", subtype)}
		if multirange := stripSchemaPrefixMode(typeObj.MultirangeTypeName, targetSchema, qualifySchema); multirange != "" &&
			(findLastUnquotedDot(multirange) != -1 || unquoteIdent(multirange) != defaultMultirangeTypeName(typeObj.Name)) {
			lines = append(lines, fmt.Sprintf("    multirange_type_name = %s", multirange))
		}
		// An operator class or collation defined in the target schema loses
		// its prefix like a column collation does, so the dump applies to
		// another schema; pg_catalog and cross-schema references stay.
		if typeObj.SubtypeOpclass != "" {
			lines = append(lines, fmt.Sprintf("    subtype_opclass = %s", stripSchemaPrefixMode(typeObj.SubtypeOpclass, targetSchema, qualifySchema)))
		}
		if typeObj.Collation != "" {
			lines = append(lines, fmt.Sprintf("    collation = %s", stripSchemaPrefixMode(typeObj.Collation, targetSchema, qualifySchema)))
		}
		if typeObj.Canonical != "" {
			lines = append(lines, fmt.Sprintf("    canonical = %s", typeObj.Canonical))
		}
		if typeObj.SubtypeDiff != "" {
			lines = append(lines, fmt.Sprintf("    subtype_diff = %s", typeObj.SubtypeDiff))
		}
		return fmt.Sprintf("CREATE TYPE %s AS RANGE (\n%s\n);", typeName, strings.Join(lines, ",\n"))
	default:
		return fmt.Sprintf("CREATE TYPE %s;", typeName)
	}
}

// defaultMultirangeTypeName is a port of makeMultirangeTypeName in
// src/backend/catalog/pg_type.c: the name PostgreSQL gives the multirange of
// a range type when CREATE TYPE names none. "range" inside the name becomes
// "multirange" at its first occurrence; otherwise "_multirange" is appended.
// The result is clipped to the identifier limit like any generated name.
func defaultMultirangeTypeName(rangeName string) string {
	// Clip to a byte budget without cutting a multi-byte character, as the
	// server's truncate_identifier does.
	clip := func(s string, limit int) string {
		for len(s) > limit {
			_, size := utf8.DecodeLastRuneInString(s)
			s = s[:len(s)-size]
		}
		return s
	}
	const suffix = "_multirange"
	var name string
	if idx := strings.Index(rangeName, "range"); idx != -1 {
		name = rangeName[:idx] + "multi" + rangeName[idx:]
	} else {
		// The server reserves room for the suffix (NAMEDATALEN - 12 bytes
		// of the range name) so it is never the part that gets cut.
		name = clip(rangeName, maxIdentifierBytes-len(suffix)) + suffix
	}
	return clip(name, maxIdentifierBytes)
}

// replacedTypes returns the modified types whose definition has no ALTER
// (today: ranges), keyed by graph key. PostgreSQL offers no ALTER TYPE for a
// range's definition, so a changed subtype, opclass, collation, function or
// multirange name means replacement: the drop phase drops the old definition
// in dependency order with the other dropped types and functions (so it
// precedes an old subtype_diff or subtype that goes away too), and the create
// phase creates the new one in the slot a new type of that definition gets
// (after a new function or type it needs, before the tables that use it).
// The DROP uses RESTRICT: when a retained column still uses the type,
// PostgreSQL's own dependency error is the honest outcome, and the user
// changes or drops that column in the same file to proceed.
func replacedTypes(diffs []*typeDiff) map[string]*typeDiff {
	replaced := make(map[string]*typeDiff)
	for _, diff := range diffs {
		if diff.Old.Kind == ir.TypeKindRange && diff.New.Kind == ir.TypeKindRange {
			replaced[typeGraphKey(diff.New.Schema, diff.New.Name)] = diff
		}
		// PostgreSQL has no ALTER DOMAIN ... COLLATE, so a collation change
		// is a drop and recreate, like a range change (issue #731).
		if diff.Old.Kind == ir.TypeKindDomain && diff.New.Kind == ir.TypeKindDomain &&
			diff.Old.Collation != diff.New.Collation {
			replaced[typeGraphKey(diff.New.Schema, diff.New.Name)] = diff
		}
	}
	return replaced
}

// typesEqual compares two types for equality
func typesEqual(old, new *ir.Type) bool {
	if old.Schema != new.Schema {
		return false
	}
	if old.Name != new.Name {
		return false
	}
	if old.Kind != new.Kind {
		return false
	}

	switch old.Kind {
	case ir.TypeKindEnum:
		// For ENUM types, compare values
		if len(old.EnumValues) != len(new.EnumValues) {
			return false
		}
		for i, value := range old.EnumValues {
			if value != new.EnumValues[i] {
				return false
			}
		}

	case ir.TypeKindComposite:
		// Attributes are matched by name, like table columns: ADD ATTRIBUTE
		// can only append, so a different order alone is not a change the
		// migration could reproduce (see generateAlterCompositeStatements).
		if len(old.Columns) != len(new.Columns) {
			return false
		}
		oldCols := make(map[string]string, len(old.Columns))
		for _, col := range old.Columns {
			oldCols[col.Name] = col.DataType
		}
		for _, col := range new.Columns {
			dataType, exists := oldCols[col.Name]
			if !exists || dataType != col.DataType {
				return false
			}
		}

	case ir.TypeKindDomain:
		// For domain types, compare base type and constraints
		if old.BaseType != new.BaseType {
			return false
		}
		if old.Collation != new.Collation {
			return false
		}
		if old.NotNull != new.NotNull {
			return false
		}
		if old.Default != new.Default {
			return false
		}
		if len(old.Constraints) != len(new.Constraints) {
			return false
		}
		for i, constraint := range old.Constraints {
			newConstraint := new.Constraints[i]
			if constraint.Name != newConstraint.Name || constraint.Definition != newConstraint.Definition || constraint.NotValid != newConstraint.NotValid {
				return false
			}
		}

	case ir.TypeKindRange:
		// Both sides come from inspection, so the multirange name is always
		// populated and compares directly; a renamed multirange is a change.
		if old.Subtype != new.Subtype ||
			old.SubtypeOpclass != new.SubtypeOpclass ||
			old.Collation != new.Collation ||
			old.Canonical != new.Canonical ||
			old.SubtypeDiff != new.SubtypeDiff ||
			old.MultirangeTypeName != new.MultirangeTypeName {
			return false
		}
	}

	return true
}
