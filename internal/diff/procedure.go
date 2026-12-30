package diff

import (
	"fmt"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// generateCreateProceduresSQL generates CREATE PROCEDURE statements
func generateCreateProceduresSQL(procedures []*ir.Procedure, targetSchema string, collector *diffCollector) {
	// Sort procedures by name for consistent ordering
	sortedProcedures := make([]*ir.Procedure, len(procedures))
	copy(sortedProcedures, procedures)
	sort.Slice(sortedProcedures, func(i, j int) bool {
		return sortedProcedures[i].Name < sortedProcedures[j].Name
	})

	for _, procedure := range sortedProcedures {
		sql := generateProcedureSQL(procedure, targetSchema, collector.qualifySchema, collector.shadowedTypes)

		// Create context for this statement
		context := &diffContext{
			Type:                DiffTypeProcedure,
			Operation:           DiffOperationCreate,
			Path:                Path(procedure.Schema, procedure.Name),
			Source:              procedure,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)

		// Generate COMMENT ON PROCEDURE if the procedure has a comment
		if procedure.Comment != "" {
			generateProcedureComment(procedure, targetSchema, DiffTypeProcedure, DiffOperationCreate, collector)
		}
	}
}

func (d *procedureDiff) requiresRecreate() bool {
	return !parametersEqual(d.Old.Parameters, d.New.Parameters)
}

func procedurePrivilegeObjectName(proc *ir.Procedure) string {
	return proc.Name + "(" + proc.IdentityArguments + ")"
}

// generateModifyProceduresSQL generates changes to existing procedures.
func generateModifyProceduresSQL(diffs []*procedureDiff, targetSchema string, collector *diffCollector) {
	for _, diff := range diffs {
		oldProc := diff.Old
		newProc := diff.New

		alterContext := &diffContext{
			Type:                DiffTypeProcedure,
			Operation:           DiffOperationAlter,
			Path:                Path(newProc.Schema, newProc.Name),
			Source:              diff,
			CanRunInTransaction: true,
		}

		if proceduresEqualExceptComment(oldProc, newProc) {
			generateProcedureComment(newProc, targetSchema, DiffTypeProcedure, DiffOperationAlter, collector)
			continue
		}

		createSQL := generateProcedureSQL(newProc, targetSchema, collector.qualifySchema, collector.shadowedTypes)
		// Preserve the owner and EXECUTE privileges when changing the body or
		// settings. Dropping a SECURITY DEFINER procedure can restore PUBLIC access.
		if !diff.requiresRecreate() {
			collector.collect(alterContext, createSQL)
			if oldProc.Comment != newProc.Comment {
				generateProcedureComment(newProc, targetSchema, DiffTypeProcedure, DiffOperationAlter, collector)
			}
			continue
		}

		dropSQL := generateDropProcedureSQL(oldProc, targetSchema, collector.shadowedFunctions)
		collector.collectStatements(alterContext, []SQLStatement{
			{SQL: dropSQL, CanRunInTransaction: true},
			{SQL: createSQL, CanRunInTransaction: true},
		})

		// DROP PROCEDURE discards the comment, so re-emit it whenever the new
		// procedure has one, even if it is unchanged (issue #677).
		if newProc.Comment != "" {
			generateProcedureComment(newProc, targetSchema, DiffTypeProcedure, DiffOperationAlter, collector)
		}
	}
}

// generateDropProceduresSQL generates DROP PROCEDURE statements
func generateDropProceduresSQL(procedures []*ir.Procedure, targetSchema string, collector *diffCollector) {
	// Sort procedures by name for consistent ordering
	sortedProcedures := make([]*ir.Procedure, len(procedures))
	copy(sortedProcedures, procedures)
	sort.Slice(sortedProcedures, func(i, j int) bool {
		return sortedProcedures[i].Name < sortedProcedures[j].Name
	})

	for _, procedure := range sortedProcedures {
		sql := generateDropProcedureSQL(procedure, targetSchema, collector.shadowedFunctions)

		// Create context for this statement
		context := &diffContext{
			Type:                DiffTypeProcedure,
			Operation:           DiffOperationDrop,
			Path:                Path(procedure.Schema, procedure.Name),
			Source:              procedure,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)
	}
}

// formatParameterString formats a single parameter with mode, name, type, and optional default value
// includeDefault controls whether DEFAULT clauses are included in the output
func formatParameterString(param *ir.Parameter, includeDefault bool, targetSchema string, qualifySchema bool, shadowedTypes map[string]bool) string {
	var part string
	// Always include mode for clarity (IN is default but we make it explicit)
	if param.Mode != "" {
		part = param.Mode + " "
	} else {
		part = "IN "
	}
	// Add parameter name and type
	// Strip schema prefix from data type if it matches the target schema
	dataType := stripTypeSchemaPrefix(param.DataType, targetSchema, qualifySchema, shadowedTypes)
	if param.Name != "" {
		part += param.Name + " " + dataType
	} else {
		part += dataType
	}
	// Add DEFAULT value if present and requested
	if includeDefault && param.DefaultValue != nil {
		part += " DEFAULT " + *param.DefaultValue
	}
	return part
}

// generateProcedureSQL generates CREATE OR REPLACE PROCEDURE SQL for a procedure
func generateProcedureSQL(procedure *ir.Procedure, targetSchema string, qualifySchema bool, shadowedTypes map[string]bool) string {
	var stmt strings.Builder

	// Build the CREATE OR REPLACE PROCEDURE header with schema qualification
	procedureName := qualifyEntityNameMode(procedure.Schema, procedure.Name, targetSchema, qualifySchema)
	stmt.WriteString(fmt.Sprintf("CREATE OR REPLACE PROCEDURE %s", procedureName))

	// Add parameters from structured Parameters array
	// Always include mode explicitly (matching pg_dump behavior)
	var paramParts []string
	for _, param := range procedure.Parameters {
		paramParts = append(paramParts, formatParameterString(param, true, targetSchema, qualifySchema, shadowedTypes))
	}
	if len(paramParts) > 0 {
		stmt.WriteString(fmt.Sprintf("(\n    %s\n)", strings.Join(paramParts, ",\n    ")))
	} else {
		stmt.WriteString("()")
	}

	// Add language
	if procedure.Language != "" {
		stmt.WriteString(fmt.Sprintf("\nLANGUAGE %s", procedure.Language))
	}

	if procedure.IsSecurityDefiner {
		stmt.WriteString("\nSECURITY DEFINER")
	}
	writeSetConfig(&stmt, procedure.SetConfig)

	writeRoutineBody(&stmt, procedure.Definition, "procedure")

	return stmt.String()
}

func proceduresEqual(old, new *ir.Procedure) bool {
	return old.Comment == new.Comment && proceduresEqualExceptComment(old, new)
}

func proceduresEqualExceptComment(old, new *ir.Procedure) bool {
	return old.Schema == new.Schema && old.Name == new.Name && old.Language == new.Language &&
		old.IsSecurityDefiner == new.IsSecurityDefiner && setConfigEqual(old.SetConfig, new.SetConfig) &&
		parametersEqual(old.Parameters, new.Parameters) &&
		routineDefinitionsEqual(old.Definition, new.Definition, old.QualifiedDefinition, new.QualifiedDefinition, old.Schema)
}

// generateDropProcedureSQL generates a DROP PROCEDURE IF EXISTS statement. As
// for functions, the name keeps its schema when a pg_catalog function shadows
// it (issue #790).
func generateDropProcedureSQL(procedure *ir.Procedure, targetSchema string, shadowedFunctions map[string]bool) string {
	procedureName := qualifyEntityNameMode(procedure.Schema, procedure.Name, targetSchema, shadowedFunctions[procedure.Name])

	// For DROP statements, we need the full parameter signature including modes and names
	paramSignature := formatProcedureParametersForDrop(procedure)
	if paramSignature != "" {
		return fmt.Sprintf("DROP PROCEDURE IF EXISTS %s(%s);", procedureName, paramSignature)
	}
	return fmt.Sprintf("DROP PROCEDURE IF EXISTS %s();", procedureName)
}

// formatProcedureParametersForDrop formats procedure parameters for DROP PROCEDURE statements
// Returns the full parameter signature including mode and name (e.g., "IN order_id integer, IN amount numeric")
// This is necessary for proper procedure identification in PostgreSQL
func formatProcedureParametersForDrop(procedure *ir.Procedure) string {
	// Use the structured Parameters array
	var paramParts []string
	for _, param := range procedure.Parameters {
		// Use helper function with includeDefault=false for DROP statements
		// Pass empty targetSchema since DROP statements use full qualified names
		paramParts = append(paramParts, formatParameterString(param, false, "", false, nil))
	}
	return strings.Join(paramParts, ", ")
}

// generateProcedureComment generates COMMENT ON PROCEDURE statement
func generateProcedureComment(
	procedure *ir.Procedure,
	targetSchema string,
	diffType DiffType,
	operation DiffOperation,
	collector *diffCollector,
) {
	procedureName := qualifyEntityNameMode(procedure.Schema, procedure.Name, targetSchema, collector.qualifySchema)
	argsList := procedure.GetArguments()

	var sql string
	if procedure.Comment == "" {
		sql = fmt.Sprintf("COMMENT ON PROCEDURE %s(%s) IS NULL;", procedureName, argsList)
	} else {
		sql = fmt.Sprintf("COMMENT ON PROCEDURE %s(%s) IS %s;", procedureName, argsList, quoteString(procedure.Comment))
	}

	context := &diffContext{
		Type:                diffType,
		Operation:           operation,
		Path:                Path(procedure.Schema, procedure.Name),
		Source:              procedure,
		CanRunInTransaction: true,
	}
	collector.collect(context, sql)
}
