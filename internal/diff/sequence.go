package diff

import (
	"fmt"
	"math"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// Default values for PostgreSQL sequences by data type
const (
	defaultSequenceMinValue int64 = 1
	defaultSequenceMaxValue int64 = math.MaxInt64 // bigint max
	smallintMaxValue        int64 = math.MaxInt16 // smallint max
	integerMaxValue         int64 = math.MaxInt32 // integer max
)

// generateCreateSequencesSQL generates CREATE SEQUENCE statements. Sequences in
// deferredOwners are created without their OWNED BY clause because the owning
// column does not exist yet; see generateSequenceOwnedBySQL.
func generateCreateSequencesSQL(sequences []*ir.Sequence, deferredOwners []*ir.Sequence, targetSchema string, collector *diffCollector) {
	deferOwner := make(map[*ir.Sequence]bool, len(deferredOwners))
	for _, seq := range deferredOwners {
		deferOwner[seq] = true
	}
	for _, seq := range sequences {
		sql := generateSequenceSQL(seq, targetSchema, collector.qualifySchema, !deferOwner[seq])

		// Create context for this statement
		context := &diffContext{
			Type:                DiffTypeSequence,
			Operation:           DiffOperationCreate,
			Path:                Path(seq.Schema, seq.Name),
			Source:              seq,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)

		// Emit COMMENT ON SEQUENCE if present
		if seq.Comment != "" {
			generateSequenceComment(seq, targetSchema, DiffOperationCreate, collector)
		}
	}
}

// generateSequenceOwnerSQL gives a sequence this migration created to the owner
// of the table it is about to be attached to. PostgreSQL refuses OWNED BY
// between a sequence and a table of different owners.
func generateSequenceOwnerSQL(seq *ir.Sequence, owner, targetSchema string, collector *diffCollector) {
	seqName := qualifyEntityNameMode(seq.Schema, seq.Name, targetSchema, collector.qualifySchema)
	context := &diffContext{
		Type:                DiffTypeSequence,
		Operation:           DiffOperationCreate,
		Path:                Path(seq.Schema, seq.Name),
		Source:              seq,
		CanRunInTransaction: true,
	}
	collector.collect(context, fmt.Sprintf("ALTER SEQUENCE %s OWNER TO %s;", seqName, ir.QuoteIdentifier(owner)))
}

// generateSequenceOwnedBySQL emits ALTER SEQUENCE ... OWNED BY for a sequence
// whose ownership must be set apart from its CREATE: either the sequence was
// created before its owning column existed (operation create), or an existing
// sequence's owner changed, including being released with OWNED BY NONE
// (operation alter).
func generateSequenceOwnedBySQL(seq *ir.Sequence, targetSchema string, operation DiffOperation, collector *diffCollector) {
	seqName := qualifyEntityNameMode(seq.Schema, seq.Name, targetSchema, collector.qualifySchema)
	owner := "NONE"
	if seq.OwnedByTable != "" && seq.OwnedByColumn != "" {
		ownerTable := ir.QualifyEntityNameWithQuotesMode(seq.Schema, seq.OwnedByTable, targetSchema, collector.qualifySchema)
		owner = fmt.Sprintf("%s.%s", ownerTable, ir.QuoteIdentifier(seq.OwnedByColumn))
	}
	sql := fmt.Sprintf("ALTER SEQUENCE %s OWNED BY %s;", seqName, owner)
	context := &diffContext{
		Type:                DiffTypeSequence,
		Operation:           operation,
		Path:                Path(seq.Schema, seq.Name),
		Source:              seq,
		CanRunInTransaction: true,
	}
	collector.collect(context, sql)
}

// generateSequenceComment emits a COMMENT ON SEQUENCE statement
func generateSequenceComment(seq *ir.Sequence, targetSchema string, operation DiffOperation, collector *diffCollector) {
	seqName := qualifyEntityNameMode(seq.Schema, seq.Name, targetSchema, collector.qualifySchema)
	var sql string
	if seq.Comment == "" {
		sql = fmt.Sprintf("COMMENT ON SEQUENCE %s IS NULL;", seqName)
	} else {
		sql = fmt.Sprintf("COMMENT ON SEQUENCE %s IS %s;", seqName, quoteString(seq.Comment))
	}
	context := &diffContext{
		Type:                DiffTypeSequence,
		Operation:           operation,
		Path:                Path(seq.Schema, seq.Name),
		Source:              seq,
		CanRunInTransaction: true,
	}
	collector.collect(context, sql)
}

// generateDropSequencesSQL generates DROP SEQUENCE statements
func generateDropSequencesSQL(sequences []*ir.Sequence, targetSchema string, collector *diffCollector) {
	// Process sequences in reverse order (already sorted)
	for _, seq := range sequences {
		seqName := qualifyEntityName(seq.Schema, seq.Name, targetSchema)
		sql := fmt.Sprintf("DROP SEQUENCE IF EXISTS %s CASCADE;", seqName)

		// Create context for this statement
		context := &diffContext{
			Type:                DiffTypeSequence,
			Operation:           DiffOperationDrop,
			Path:                Path(seq.Schema, seq.Name),
			Source:              seq,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)
	}
}

// generateModifySequencesSQL generates ALTER SEQUENCE statements
func generateModifySequencesSQL(diffs []*sequenceDiff, targetSchema string, collector *diffCollector) {
	for _, diff := range diffs {
		statements := diff.generateAlterSequenceStatements(targetSchema)
		for _, stmt := range statements {

			// Create context for this statement
			context := &diffContext{
				Type:                DiffTypeSequence,
				Operation:           DiffOperationAlter,
				Path:                Path(diff.New.Schema, diff.New.Name),
				Source:              diff,
				CanRunInTransaction: true,
			}

			collector.collect(context, stmt)
		}

		// Emit COMMENT ON SEQUENCE if comment changed
		if diff.Old.Comment != diff.New.Comment {
			generateSequenceComment(diff.New, targetSchema, DiffOperationAlter, collector)
		}
	}
}

// generateSequenceSQL generates CREATE SEQUENCE statement. includeOwner controls
// whether the OWNED BY clause is emitted inline.
func generateSequenceSQL(seq *ir.Sequence, targetSchema string, qualifySchema bool, includeOwner bool) string {
	var parts []string

	seqName := qualifyEntityNameMode(seq.Schema, seq.Name, targetSchema, qualifySchema)
	parts = append(parts, fmt.Sprintf("CREATE SEQUENCE IF NOT EXISTS %s", seqName))

	// Add data type if specified (even if it's bigint, since user explicitly specified it)
	if seq.DataType != "" {
		parts = append(parts, fmt.Sprintf("AS %s", seq.DataType))
	}

	// Add sequence parameters if they differ from defaults
	// Always include START WITH if it's not 1, but also include it if we have an explicit start value
	if seq.StartValue != 1 {
		parts = append(parts, fmt.Sprintf("START WITH %d", seq.StartValue))
	}

	if seq.Increment != 1 {
		parts = append(parts, fmt.Sprintf("INCREMENT BY %d", seq.Increment))
	}

	if seq.MinValue != nil && *seq.MinValue != 1 {
		parts = append(parts, fmt.Sprintf("MINVALUE %d", *seq.MinValue))
	}

	if seq.MaxValue != nil && *seq.MaxValue != defaultSequenceMaxValue {
		parts = append(parts, fmt.Sprintf("MAXVALUE %d", *seq.MaxValue))
	}

	// Add cache if it differs from default (1)
	if seq.Cache != nil && *seq.Cache != 1 {
		parts = append(parts, fmt.Sprintf("CACHE %d", *seq.Cache))
	}

	if seq.CycleOption {
		parts = append(parts, "CYCLE")
	}

	// Add sequence owner
	if includeOwner && seq.OwnedByTable != "" && seq.OwnedByColumn != "" {
		ownerTable := ir.QualifyEntityNameWithQuotesMode(seq.Schema, seq.OwnedByTable, targetSchema, qualifySchema)
		parts = append(parts, fmt.Sprintf("OWNED BY %s.%s", ownerTable, ir.QuoteIdentifier(seq.OwnedByColumn)))
	}

	// Join with proper formatting
	if len(parts) > 1 {
		return parts[0] + " " + strings.Join(parts[1:], " ") + ";"
	}
	return parts[0] + ";"
}

// generateAlterSequenceStatements generates ALTER SEQUENCE statements for modifications
func (d *sequenceDiff) generateAlterSequenceStatements(targetSchema string) []string {
	var statements []string

	seqName := qualifyEntityName(d.New.Schema, d.New.Name, targetSchema)

	// Check for changes in sequence parameters
	var alterParts []string

	oldMin, oldMax := sequenceBounds(d.Old)
	newMin, newMax := sequenceBounds(d.New)

	if oldType, newType := sequenceDataType(d.Old), sequenceDataType(d.New); oldType != newType {
		alterParts = append(alterParts, fmt.Sprintf("AS %s", newType))

		// PostgreSQL moves a bound that is at the old type's limit to the new type's
		// limit, so compare against the moved value.
		oldTypeMin, oldTypeMax := sequenceTypeLimits(oldType)
		newTypeMin, newTypeMax := sequenceTypeLimits(newType)
		if oldMin == oldTypeMin {
			oldMin = newTypeMin
		}
		if oldMax == oldTypeMax {
			oldMax = newTypeMax
		}
	}

	if d.Old.Increment != d.New.Increment {
		alterParts = append(alterParts, fmt.Sprintf("INCREMENT BY %d", d.New.Increment))
	}

	if oldMin != newMin {
		alterParts = append(alterParts, fmt.Sprintf("MINVALUE %d", newMin))
	}

	if oldMax != newMax {
		alterParts = append(alterParts, fmt.Sprintf("MAXVALUE %d", newMax))
	}

	if d.Old.StartValue != d.New.StartValue {
		// Not RESTART: that moves the current value and leaves the start value unchanged.
		alterParts = append(alterParts, fmt.Sprintf("START WITH %d", d.New.StartValue))
	}

	// Handle Cache changes
	oldCache := int64(1)
	if d.Old.Cache != nil {
		oldCache = *d.Old.Cache
	}
	newCache := int64(1)
	if d.New.Cache != nil {
		newCache = *d.New.Cache
	}
	if oldCache != newCache {
		alterParts = append(alterParts, fmt.Sprintf("CACHE %d", newCache))
	}

	if d.Old.CycleOption != d.New.CycleOption {
		if d.New.CycleOption {
			alterParts = append(alterParts, "CYCLE")
		} else {
			alterParts = append(alterParts, "NO CYCLE")
		}
	}

	if len(alterParts) > 0 {
		statements = append(statements, fmt.Sprintf("ALTER SEQUENCE %s %s;", seqName, strings.Join(alterParts, " ")))
	}

	// Ownership changes are emitted separately via generateSequenceOwnedBySQL,
	// after any column they point at has been added.

	return statements
}

// sequenceDataType returns the sequence's type, bigint when none is recorded.
func sequenceDataType(seq *ir.Sequence) string {
	if seq.DataType == "" {
		return "bigint"
	}
	return seq.DataType
}

// sequenceTypeLimits returns the smallest and largest value of a sequence type.
func sequenceTypeLimits(dataType string) (int64, int64) {
	switch dataType {
	case "smallint":
		return math.MinInt16, math.MaxInt16
	case "integer":
		return math.MinInt32, math.MaxInt32
	default:
		return math.MinInt64, math.MaxInt64
	}
}

// sequenceBounds returns the sequence's MINVALUE and MAXVALUE. The inspector leaves
// them unset when they are 1 and the type's largest value.
func sequenceBounds(seq *ir.Sequence) (int64, int64) {
	minValue := defaultSequenceMinValue
	if seq.MinValue != nil {
		minValue = *seq.MinValue
	}
	_, maxValue := sequenceTypeLimits(sequenceDataType(seq))
	if seq.MaxValue != nil {
		maxValue = *seq.MaxValue
	}
	return minValue, maxValue
}

// sequencesEqual checks if two sequences are structurally equal
func sequencesEqual(old, new *ir.Sequence) bool {
	if old.Schema != new.Schema {
		return false
	}
	if old.Name != new.Name {
		return false
	}

	if sequenceDataType(old) != sequenceDataType(new) {
		return false
	}

	if old.StartValue != new.StartValue {
		return false
	}
	if old.Increment != new.Increment {
		return false
	}

	oldMin, oldMax := sequenceBounds(old)
	newMin, newMax := sequenceBounds(new)
	if oldMin != newMin || oldMax != newMax {
		return false
	}

	// Handle Cache comparison with defaults
	oldCache := int64(1)
	if old.Cache != nil {
		oldCache = *old.Cache
	}
	newCache := int64(1)
	if new.Cache != nil {
		newCache = *new.Cache
	}
	if oldCache != newCache {
		return false
	}

	if old.CycleOption != new.CycleOption {
		return false
	}
	if old.OwnedByTable != new.OwnedByTable || old.OwnedByColumn != new.OwnedByColumn {
		return false
	}

	return true
}
