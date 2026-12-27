package plan

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pgplex/pgschema/internal/color"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/fingerprint"
	"github.com/pgplex/pgschema/internal/version"
	"github.com/pgplex/pgschema/ir"
)

// DirectiveType represents the different types of directives
type DirectiveType string

const (
	DirectiveTypeWait DirectiveType = "wait"
)

// String returns the string representation of DirectiveType
func (dt DirectiveType) String() string {
	return string(dt)
}

// Directive represents a special directive for execution (wait, assert, etc.)
type Directive struct {
	Type    DirectiveType `json:"type"`    // DirectiveTypeWait, etc.
	Message string        `json:"message"` // Auto-generated descriptive message
}

// Step represents a single execution step with SQL and optional directive
type Step struct {
	SQL       string     `json:"sql"`
	Directive *Directive `json:"directive,omitempty"`
	// Metadata for summary generation
	Type      string `json:"type,omitempty"`      // e.g., "table", "index"
	Operation string `json:"operation,omitempty"` // e.g., "create", "alter", "drop"
	Path      string `json:"path,omitempty"`      // e.g., "public.users"
	// Row is set on a row change (type "table.data"), and only there. The
	// summary lists a row from it alone, so that a plan read back from JSON
	// shows the same rows as the plan that was written.
	Row *diff.RowChange `json:"row,omitempty"`
}

// isRowChange reports whether the step changes a row. The type of the step
// and its row details say so together: FromJSON rejects a plan file in which
// a step has one without the other.
func (s Step) isRowChange() bool {
	return s.Type == diff.DiffTypeTableData.String() && s.Row != nil
}

// ExecutionGroup represents a group of steps that should be executed together
type ExecutionGroup struct {
	Steps []Step `json:"steps"`
}

// Plan represents the migration plan between two DDL states
type Plan struct {
	// Version information
	Version         string `json:"version"`
	PgschemaVersion string `json:"pgschema_version"`

	// When the plan was created
	CreatedAt time.Time `json:"created_at"`

	// Source database fingerprint when plan was created
	SourceFingerprint *fingerprint.SchemaFingerprint `json:"source_fingerprint,omitempty"`

	// Groups is the ordered list of execution groups
	Groups []ExecutionGroup `json:"groups"`

	// SourceDiffs stores original diff information for summary calculation
	// This field is only serialized in debug mode
	SourceDiffs []diff.Diff `json:"source_diffs,omitempty"`
}

// PlanSummary provides counts of changes by type
type PlanSummary struct {
	Total   int                    `json:"total"`
	Add     int                    `json:"add"`
	Change  int                    `json:"change"`
	Destroy int                    `json:"destroy"`
	ByType  map[string]TypeSummary `json:"by_type"`
	// Rows counts the row changes. They are not part of the totals above,
	// which count objects: the table of a changed row is a modified table.
	Rows TypeSummary `json:"rows"`
}

// TypeSummary provides counts for a specific object type
type TypeSummary struct {
	Add     int `json:"add"`
	Change  int `json:"change"`
	Destroy int `json:"destroy"`
}

// Type represents the database object types in dependency order
type Type string

const (
	TypeSchema                  Type = "schemas"
	TypeType                    Type = "types"
	TypeFunction                Type = "functions"
	TypeProcedure               Type = "procedures"
	TypeAggregate               Type = "aggregates"
	TypeSequence                Type = "sequences"
	TypeTable                   Type = "tables"
	TypeView                    Type = "views"
	TypeMaterializedView        Type = "materialized views"
	TypeIndex                   Type = "indexes"
	TypeTrigger                 Type = "triggers"
	TypePolicy                  Type = "policies"
	TypeColumn                  Type = "columns"
	TypeRLS                     Type = "rls"
	TypeDefaultPrivilege        Type = "default privileges"
	TypePrivilege               Type = "privileges"
	TypeColumnPrivilege         Type = "column privileges"
	TypeRevokedDefaultPrivilege Type = "revoked default privileges"
)

// SQLFormat represents the different output formats for SQL generation
type SQLFormat string

const (
	// SQLFormatRaw outputs just the raw SQL statements without additional formatting
	SQLFormatRaw SQLFormat = "raw"
	// Human-readable format with comments
	SQLFormatHuman SQLFormat = "human"
)

// getObjectOrder returns the dependency order for database objects
func getObjectOrder() []Type {
	return []Type{
		TypeSchema,
		TypeDefaultPrivilege,
		TypeType,
		TypeFunction,
		TypeProcedure,
		TypeAggregate,
		TypeSequence,
		TypeTable,
		TypeView,
		TypeMaterializedView,
		TypeIndex,
		TypeTrigger,
		TypePolicy,
		TypeColumn,
		TypeRLS,
		TypePrivilege,
		TypeColumnPrivilege,
		TypeRevokedDefaultPrivilege,
	}
}

// ========== PUBLIC METHODS ==========

// groupDiffs groups diffs into execution groups with configurable online operations.
// targetMajorVersion gates version-specific rewrites (0 if unknown); currentIR is
// the target database's current state (nil-safe), used by rewrites to avoid
// constraint name collisions.
func groupDiffs(diffs []diff.Diff, targetMajorVersion int, currentIR *ir.IR) []ExecutionGroup {
	if len(diffs) == 0 {
		return nil
	}

	var groups []ExecutionGroup
	var transactionalSteps []Step

	// Track newly created tables/materialized views to avoid concurrent rewrites for their indexes.
	// Single-pass: diffs are topologically sorted, so creates come before dependent index operations.
	// We build these maps incrementally as we process each diff.
	newlyCreatedTables := make(map[string]bool)
	newlyCreatedMaterializedViews := make(map[string]bool)

	// Convert diffs to steps
	for _, d := range diffs {
		// Track creates as we encounter them (before processing dependent operations)
		if d.Type == diff.DiffTypeTable && d.Operation == diff.DiffOperationCreate {
			newlyCreatedTables[d.Path] = true
		}
		if d.Type == diff.DiffTypeMaterializedView && d.Operation == diff.DiffOperationCreate {
			newlyCreatedMaterializedViews[d.Path] = true
		}
		// Try to generate rewrites if online operations are enabled
		rewriteSteps := generateRewrite(d, newlyCreatedTables, newlyCreatedMaterializedViews, targetMajorVersion, currentIR)

		if len(rewriteSteps) > 0 {
			// For operations with rewrites, create one step per rewrite statement
			for _, rewriteStep := range rewriteSteps {
				step := Step{
					SQL:       rewriteStep.SQL,
					Type:      d.Type.String(),
					Operation: d.Operation.String(),
					Path:      d.Path,
					Directive: rewriteStep.Directive,
				}

				// Check if this step needs isolation: it has a directive, cannot
				// run in a transaction, or must run in its own transaction (e.g.
				// VALIDATE CONSTRAINT after ADD ... NOT VALID - batching them into
				// one transaction would hold ADD's strong lock through the
				// validation scan, defeating the online rewrite)
				needsIsolation := step.Directive != nil || !rewriteStep.CanRunInTransaction || rewriteStep.RequiresIsolation

				if needsIsolation {
					// Flush any pending transactional steps
					if len(transactionalSteps) > 0 {
						groups = append(groups, ExecutionGroup{Steps: transactionalSteps})
						transactionalSteps = nil
					}

					// Add this step in its own group
					groups = append(groups, ExecutionGroup{Steps: []Step{step}})
				} else {
					// Accumulate transactional steps
					transactionalSteps = append(transactionalSteps, step)
				}
			}
		} else {
			// For operations without rewrites, create one step per canonical statement
			for _, stmt := range d.Statements {
				step := Step{
					SQL:       stmt.SQL,
					Type:      d.Type.String(),
					Operation: d.Operation.String(),
					Path:      d.Path,
					Row:       diff.RowChangeOf(d),
				}
				// Canonical statements don't have directives
				transactionalSteps = append(transactionalSteps, step)

				// Close the group so the statement commits before anything that
				// follows (e.g. ADD VALUE before a default using the new label)
				if stmt.RequiresCommitAfter {
					groups = append(groups, ExecutionGroup{Steps: transactionalSteps})
					transactionalSteps = nil
				}
			}
		}
	}

	// Flush remaining transactional steps
	if len(transactionalSteps) > 0 {
		groups = append(groups, ExecutionGroup{Steps: transactionalSteps})
	}

	return groups
}

// NewPlan creates a new plan from a list of diffs with online operations enabled.
// targetMajorVersion is the target database's PostgreSQL major version (0 if
// unknown); it gates version-specific rewrites such as the PG18 native
// NOT NULL ... NOT VALID pattern. currentIR is the target database's current
// state (nil-safe), used by rewrites to avoid constraint name collisions.
func NewPlan(diffs []diff.Diff, targetMajorVersion int, currentIR *ir.IR) *Plan {
	// Use environment variable for timestamp if provided, otherwise use current time
	createdAt := time.Now().Truncate(time.Second)
	if testTime := os.Getenv("PGSCHEMA_TEST_TIME"); testTime != "" {
		if parsedTime, err := time.Parse(time.RFC3339, testTime); err == nil {
			createdAt = parsedTime
		}
	}

	plan := &Plan{
		Version:         version.PlanFormat(),
		PgschemaVersion: version.App(),
		CreatedAt:       createdAt,
		Groups:          groupDiffs(diffs, targetMajorVersion, currentIR),
		SourceDiffs:     diffs,
	}

	return plan
}

// NewPlanWithFingerprint creates a new plan from diffs and includes source fingerprint
func NewPlanWithFingerprint(diffs []diff.Diff, sourceFingerprint *fingerprint.SchemaFingerprint, targetMajorVersion int, currentIR *ir.IR) *Plan {
	plan := NewPlan(diffs, targetMajorVersion, currentIR)
	plan.SourceFingerprint = sourceFingerprint
	return plan
}

// HasAnyChanges checks if the plan contains any changes by examining the groups
func (p *Plan) HasAnyChanges() bool {
	for _, g := range p.Groups {
		if len(g.Steps) > 0 {
			return true
		}
	}
	return false
}

// HumanColored returns a human-readable summary of the plan with color support
func (p *Plan) HumanColored(enableColor bool) string {
	c := color.New(enableColor)
	var summary strings.Builder

	// Calculate summary from diffs
	summaryData := p.calculateSummaryFromSteps()

	if summaryData.Total == 0 {
		summary.WriteString("No changes detected.\n")
		return summary.String()
	}

	// Write header with overall summary (colored like Terraform)
	summary.WriteString(c.FormatPlanHeader(summaryData.Add, summaryData.Change, summaryData.Destroy) + "\n\n")

	// Write summary by type with colors
	summary.WriteString(c.Bold("Summary by type:") + "\n")
	for _, objType := range getObjectOrder() {
		objTypeStr := string(objType)
		if typeSummary, exists := summaryData.ByType[objTypeStr]; exists && (typeSummary.Add > 0 || typeSummary.Change > 0 || typeSummary.Destroy > 0) {
			line := c.FormatSummaryLine(objTypeStr, typeSummary.Add, typeSummary.Change, typeSummary.Destroy)
			summary.WriteString(line + "\n")
		}
	}
	if rows := summaryData.Rows; rows.Add > 0 || rows.Change > 0 || rows.Destroy > 0 {
		summary.WriteString(c.FormatSummaryLine("rows", rows.Add, rows.Change, rows.Destroy) + "\n")
	}
	summary.WriteString("\n")

	// Detailed changes by type with symbols
	for _, objType := range getObjectOrder() {
		objTypeStr := string(objType)
		if typeSummary, exists := summaryData.ByType[objTypeStr]; exists && (typeSummary.Add > 0 || typeSummary.Change > 0 || typeSummary.Destroy > 0) {
			// Capitalize first letter for display
			displayName := strings.ToUpper(objTypeStr[:1]) + objTypeStr[1:]
			p.writeDetailedChangesFromSteps(&summary, displayName, objTypeStr, c)
		}
	}

	// Add DDL section if there are changes
	if summaryData.Total > 0 {
		summary.WriteString(c.Bold("SQL to be executed:") + "\n")
		summary.WriteString(strings.Repeat("-", 50) + "\n\n")
		migrationSQL := p.ToSQL(SQLFormatHuman)
		if migrationSQL != "" {
			summary.WriteString(migrationSQL)
			if !strings.HasSuffix(migrationSQL, "\n") {
				summary.WriteString("\n")
			}
		} else {
			summary.WriteString("-- No SQL statements generated\n")
		}
	}

	return summary.String()
}

// ToSQL returns the SQL statements with formatting based on the specified format
func (p *Plan) ToSQL(format SQLFormat) string {
	// Build SQL output from groups
	var sqlOutput strings.Builder

	for groupIdx, group := range p.Groups {
		// Add transaction group comment for human-readable format
		if format == SQLFormatHuman && len(p.Groups) > 1 {
			sqlOutput.WriteString(fmt.Sprintf("-- Transaction Group #%d\n", groupIdx+1))
		}

		for stepIdx, step := range group.Steps {
			if step.Directive != nil {
				// Handle directive statements
				sqlOutput.WriteString(fmt.Sprintf("-- pgschema:%s\n", step.Directive.Type.String()))
				sqlOutput.WriteString(step.SQL)
				sqlOutput.WriteString("\n")
			} else {
				// Handle regular SQL statements
				sqlOutput.WriteString(step.SQL)
				sqlOutput.WriteString("\n")
			}

			// Add blank line between steps except for the last one in the last group
			if stepIdx < len(group.Steps)-1 || groupIdx < len(p.Groups)-1 {
				sqlOutput.WriteString("\n")
			}
		}
	}

	return sqlOutput.String()
}

// ToJSON returns the plan as structured JSON with only changed statements
func (p *Plan) ToJSON() (string, error) {
	return p.ToJSONWithDebug(false)
}

// ToJSONWithDebug returns the plan as structured JSON with optional source field inclusion
func (p *Plan) ToJSONWithDebug(includeSource bool) (string, error) {
	var buf strings.Builder
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	// Create a copy of the plan to control SourceDiffs serialization
	planCopy := *p
	if !includeSource {
		// Clear SourceDiffs in normal mode to keep JSON clean
		planCopy.SourceDiffs = nil
	}

	if err := encoder.Encode(&planCopy); err != nil {
		return "", fmt.Errorf("failed to marshal plan to JSON: %w", err)
	}

	// Remove the trailing newline that encoder.Encode adds
	result := buf.String()
	if len(result) > 0 && result[len(result)-1] == '\n' {
		result = result[:len(result)-1]
	}

	return result, nil
}

// FromJSON creates a Plan from JSON data
func FromJSON(jsonData []byte) (*Plan, error) {
	var plan Plan
	if err := json.Unmarshal(jsonData, &plan); err != nil {
		return nil, fmt.Errorf("failed to unmarshal plan JSON: %w", err)
	}
	for g, group := range plan.Groups {
		for i, step := range group.Steps {
			if err := checkRowDetails(step); err != nil {
				return nil, fmt.Errorf("plan file: step %d of group %d (%q) %w; generate the plan again with this version of pgschema", i+1, g+1, step.Path, err)
			}
		}
	}
	return &plan, nil
}

// checkRowDetails holds a step of a plan file to what the summary takes for
// granted: a step is a row change by its type and by its row details at once
// (see Step.isRowChange), and its row details name a table and an operation
// that the summary has a line for. Otherwise the plan would change a row that
// it does not show, or show a row under a step that changes none.
//
// That the row details say what the statement does is not checked: a plan
// file is written by plan, and the SQL section shows every statement in full.
func checkRowDetails(step Step) error {
	if step.Type != diff.DiffTypeTableData.String() {
		if step.Row != nil {
			return fmt.Errorf("has row details but is not a row change")
		}
		return nil
	}
	if step.Row == nil {
		return fmt.Errorf("changes a row but has no row details")
	}
	switch step.Operation {
	case "create", "alter", "drop":
	default:
		return fmt.Errorf("changes a row with operation %q, which is not create, alter or drop", step.Operation)
	}
	// The key may be empty: the empty string is a key value like any other.
	if step.Row.Table == "" {
		return fmt.Errorf("changes a row but names no table")
	}
	return nil
}

// ========== PRIVATE METHODS ==========

// sameChangeKey identifies create steps that together add one object: same
// type and path, emitted from the same source object (e.g. CREATE SEQUENCE
// plus a deferred ALTER SEQUENCE ... OWNED BY). Such steps are counted as a
// single addition. Alter and drop steps, and steps without a source (plans
// loaded from JSON), get no key and are counted individually as before.
// Keying on the source keeps distinct objects that share a path, such as
// overloaded functions, counted separately.
func sameChangeKey(objType, path, operation string, source diff.DiffSource) string {
	if source == nil || operation != "create" {
		return ""
	}
	return fmt.Sprintf("%s.%s.%s.%p", objType, path, operation, source)
}

// calculateSummaryFromSteps calculates summary statistics from the plan diffs
func (p *Plan) calculateSummaryFromSteps() PlanSummary {
	summary := PlanSummary{
		ByType: make(map[string]TypeSummary),
	}

	// For tables, we need to group by table path to avoid counting duplicates
	// For other object types, count each operation individually

	// Track table operations by table path
	tableOperations := make(map[string]string) // table_path -> operation

	// Track tables that have sub-resource changes (these should be counted as modified)
	tablesWithSubResources := make(map[string]bool) // table_path -> true

	// Track view operations by view path (regular views only)
	viewOperations := make(map[string]string) // view_path -> operation

	// Track views that have sub-resource changes (these should be counted as modified)
	viewsWithSubResources := make(map[string]bool) // view_path -> true

	// Track views that have "recreate" operations (DROP that will be followed by CREATE)
	// These should be counted as modifications, not adds
	viewsRecreating := make(map[string]bool) // view_path -> true

	// Track materialized view operations by path
	materializedViewOperations := make(map[string]string) // materialized_view_path -> operation

	// Track materialized views that have sub-resource changes
	materializedViewsWithSubResources := make(map[string]bool) // materialized_view_path -> true

	// Track materialized views that have "recreate" operations (DROP that will be followed by CREATE)
	// These should be counted as modifications, not adds
	materializedViewsRecreating := make(map[string]bool) // materialized_view_path -> true

	// Track non-table/non-view/non-materialized-view operations. A single
	// object change may span several steps (e.g. CREATE SEQUENCE plus a
	// deferred ALTER SEQUENCE ... OWNED BY); count those once.
	nonTableOperations := make(map[string][]string) // objType -> []operations
	seenNonTableOperations := make(map[string]bool) // sameChangeKey -> true

	// Use source diffs for summary calculation if available,
	// otherwise use steps metadata (for plans loaded from JSON)
	var dataToProcess []struct {
		Type      string
		Operation string
		Path      string
		Source    diff.DiffSource
	}

	if len(p.SourceDiffs) > 0 {
		// Use SourceDiffs (for freshly generated plans)
		for _, srcDiff := range p.SourceDiffs {
			dataToProcess = append(dataToProcess, struct {
				Type      string
				Operation string
				Path      string
				Source    diff.DiffSource
			}{
				Type:      srcDiff.Type.String(),
				Operation: srcDiff.Operation.String(),
				Path:      srcDiff.Path,
				Source:    srcDiff.Source,
			})
		}
	} else {
		// Use Steps metadata (for plans loaded from JSON)
		for _, group := range p.Groups {
			for _, step := range group.Steps {
				if step.Type != "" && step.Operation != "" && step.Path != "" {
					dataToProcess = append(dataToProcess, struct {
						Type      string
						Operation string
						Path      string
						Source    diff.DiffSource
					}{
						Type:      step.Type,
						Operation: step.Operation,
						Path:      step.Path,
					})
				}
			}
		}
	}

	// Single-pass: process all steps, determining parent type from step.Type prefix
	// Sub-resource types encode their parent: "table.index", "view.index", "materialized_view.index"
	for _, step := range dataToProcess {
		// Row changes are counted below, from the steps: the path of one
		// cannot be split into its table and its key.
		if step.Type == diff.DiffTypeTableData.String() {
			continue
		}

		// Normalize object type to match the expected format (add 's' for plural)
		stepObjTypeStr := step.Type
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "tables" {
			// For tables, track unique table paths and their primary operation
			tableOperations[step.Path] = step.Operation
		} else if stepObjTypeStr == "views" {
			// For views, track unique view paths and their primary operation
			// If this is a "recreate" operation, mark it so subsequent "create" is treated as modify
			if step.Operation == "recreate" {
				viewsRecreating[step.Path] = true
			}
			viewOperations[step.Path] = step.Operation
		} else if stepObjTypeStr == "materialized_views" {
			// For materialized views, track unique paths and their primary operation
			// If this is a "recreate" operation, mark it so subsequent "create" is treated as modify
			if step.Operation == "recreate" {
				materializedViewsRecreating[step.Path] = true
			}
			materializedViewOperations[step.Path] = step.Operation
		} else if isSubResource(step.Type) {
			// For sub-resources, determine parent type from step.Type prefix
			// Types are: "table.index", "table.column", "view.comment", "materialized_view.index", etc.
			parentPath := extractTablePathFromSubResource(step.Path, step.Type)
			if parentPath != "" {
				if strings.HasPrefix(step.Type, "materialized_view.") {
					// Parent is a materialized view
					materializedViewsWithSubResources[parentPath] = true
				} else if strings.HasPrefix(step.Type, "view.") {
					// Parent is a view
					viewsWithSubResources[parentPath] = true
				} else {
					// Parent is a table (table.index, table.column, table.constraint, etc.)
					tablesWithSubResources[parentPath] = true
				}
			}
		} else {
			// For non-table/non-view objects, track each operation once per source object
			key := sameChangeKey(stepObjTypeStr, step.Path, step.Operation, step.Source)
			if key != "" && seenNonTableOperations[key] {
				continue
			}
			if key != "" {
				seenNonTableOperations[key] = true
			}
			nonTableOperations[stepObjTypeStr] = append(nonTableOperations[stepObjTypeStr], step.Operation)
		}
	}

	// Row changes are counted on their own, and make their table a modified one.
	for _, step := range p.rowSteps() {
		tablesWithSubResources[rowTablePath(step.Row)] = true
		switch step.Operation {
		case "create":
			summary.Rows.Add++
		case "alter":
			summary.Rows.Change++
		case "drop":
			summary.Rows.Destroy++
		}
	}

	// Count table operations (one per unique table)
	// Include both direct table operations and tables with sub-resource changes
	allAffectedTables := make(map[string]string)

	// First, add direct table operations
	for tablePath, operation := range tableOperations {
		allAffectedTables[tablePath] = operation
	}

	// Then, add tables that only have sub-resource changes (count as "alter")
	for tablePath := range tablesWithSubResources {
		if _, alreadyCounted := allAffectedTables[tablePath]; !alreadyCounted {
			allAffectedTables[tablePath] = "alter" // Sub-resource changes = table modification
		}
	}

	if len(allAffectedTables) > 0 {
		stats := summary.ByType["tables"]
		for _, operation := range allAffectedTables {
			switch operation {
			case "create":
				stats.Add++
				summary.Add++
			case "alter":
				stats.Change++
				summary.Change++
			case "drop":
				stats.Destroy++
				summary.Destroy++
			}
		}
		summary.ByType["tables"] = stats
	}

	// Count view operations (one per unique view)
	// Include both direct view operations and views with sub-resource changes
	allAffectedViews := make(map[string]string)

	// First, add direct view operations
	for viewPath, operation := range viewOperations {
		allAffectedViews[viewPath] = operation
	}

	// Then, add views that only have sub-resource changes (count as "alter")
	for viewPath := range viewsWithSubResources {
		if _, alreadyCounted := allAffectedViews[viewPath]; !alreadyCounted {
			allAffectedViews[viewPath] = "alter" // Sub-resource changes = view modification
		}
	}

	if len(allAffectedViews) > 0 {
		stats := summary.ByType["views"]
		for viewPath, operation := range allAffectedViews {
			// If this path had a "recreate" operation, treat any subsequent "create" as a modify
			// because the object existed before and is being recreated due to dependencies
			if viewsRecreating[viewPath] && operation == "create" {
				operation = "alter"
			}
			switch operation {
			case "create":
				stats.Add++
				summary.Add++
			case "alter", "recreate":
				// Both "alter" and "recreate" count as modifications
				stats.Change++
				summary.Change++
			case "drop":
				stats.Destroy++
				summary.Destroy++
			}
		}
		summary.ByType["views"] = stats
	}

	// Count materialized view operations (one per unique materialized view)
	// Include both direct materialized view operations and materialized views with sub-resource changes
	allAffectedMaterializedViews := make(map[string]string)

	// First, add direct materialized view operations
	for mvPath, operation := range materializedViewOperations {
		allAffectedMaterializedViews[mvPath] = operation
	}

	// Then, add materialized views that only have sub-resource changes (count as "alter")
	for mvPath := range materializedViewsWithSubResources {
		if _, alreadyCounted := allAffectedMaterializedViews[mvPath]; !alreadyCounted {
			allAffectedMaterializedViews[mvPath] = "alter" // Sub-resource changes = materialized view modification
		}
	}

	if len(allAffectedMaterializedViews) > 0 {
		stats := summary.ByType["materialized views"]
		for mvPath, operation := range allAffectedMaterializedViews {
			// If this path had a "recreate" operation, treat any subsequent "create" as a modify
			// because the object existed before and is being recreated due to dependencies
			if materializedViewsRecreating[mvPath] && operation == "create" {
				operation = "alter"
			}
			switch operation {
			case "create":
				stats.Add++
				summary.Add++
			case "alter", "recreate":
				// Both "alter" and "recreate" count as modifications
				stats.Change++
				summary.Change++
			case "drop":
				stats.Destroy++
				summary.Destroy++
			}
		}
		summary.ByType["materialized views"] = stats
	}

	// Count non-table/non-view/non-materialized-view operations (each operation counted individually)
	for objType, operations := range nonTableOperations {
		// Normalize object type to match the Type constants (replace underscores with spaces)
		normalizedObjType := strings.ReplaceAll(objType, "_", " ")
		stats := summary.ByType[normalizedObjType]
		for _, operation := range operations {
			switch operation {
			case "create":
				stats.Add++
				summary.Add++
			case "alter":
				stats.Change++
				summary.Change++
			case "drop":
				stats.Destroy++
				summary.Destroy++
			}
		}
		summary.ByType[normalizedObjType] = stats
	}

	summary.Total = summary.Add + summary.Change + summary.Destroy
	return summary
}

// writeDetailedChangesFromSteps writes detailed changes from plan diffs
func (p *Plan) writeDetailedChangesFromSteps(summary *strings.Builder, displayName, objType string, c *color.Color) {
	fmt.Fprintf(summary, "%s:\n", c.Bold(displayName))

	if objType == "tables" {
		// For tables, group all changes by table path to avoid duplicates
		p.writeTableChanges(summary, c)
	} else if objType == "views" {
		// For views, group all changes by view path to avoid duplicates
		p.writeViewChanges(summary, c)
	} else if objType == "materialized views" {
		// For materialized views, group all changes by path to avoid duplicates
		p.writeMaterializedViewChanges(summary, c)
	} else {
		// For non-table/non-view objects, use the original logic
		p.writeNonTableChanges(summary, objType, c)
	}

	summary.WriteString("\n")
}

// writeTableChanges handles table-specific output with proper grouping
func (p *Plan) writeTableChanges(summary *strings.Builder, c *color.Color) {
	// Group all changes by table path and track operations
	tableOperations := make(map[string]string) // table_path -> operation
	type subResource struct {
		operation string
		path      string
		subType   string
		source    diff.DiffSource
		// row is set for a row change, which has no path to be sorted by: it
		// is listed after the schema changes of its table, by its key.
		row *diff.RowChange
	}
	subResources := make(map[string][]subResource)

	// Track all seen operations globally to avoid duplicates across groups
	seenOperations := make(map[string]bool) // "path.operation.subType" -> true

	// Use source diffs for summary calculation
	for _, step := range p.SourceDiffs {
		// Row changes are listed below, from the steps
		if step.Type == diff.DiffTypeTableData {
			continue
		}

		// Normalize object type
		stepObjTypeStr := step.Type.String()
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "tables" {
			// This is a table-level change, record the operation
			tableOperations[step.Path] = step.Operation.String()
		} else if isSubResource(step.Type.String()) && strings.HasPrefix(step.Type.String(), "table.") {
			// This is a table sub-resource change (skip view sub-resources)
			tablePath := extractTablePathFromSubResource(step.Path, step.Type.String())
			if tablePath != "" {
				// Deduplicate all operations based on (type, operation, path) triplet
				operationKey := step.Path + "." + step.Operation.String() + "." + step.Type.String()
				if !seenOperations[operationKey] {
					seenOperations[operationKey] = true
					subResources[tablePath] = append(subResources[tablePath], subResource{
						operation: step.Operation.String(),
						path:      step.Path,
						subType:   step.Type.String(),
						source:    step.Source,
					})
				}
			}
		}
	}

	// Row changes are listed from the steps, which hold all that the lines of
	// a row show: a plan read back from JSON has no source diffs, and lists
	// the same rows. The name of their table comes from there as well, since
	// it cannot be told from a path when it holds a dot.
	rowSteps := p.rowSteps()
	tableNames := make(map[string]string) // table_path -> name, for the tables of row changes
	for _, step := range rowSteps {
		tablePath := rowTablePath(step.Row)
		tableNames[tablePath] = step.Row.Table
		subResources[tablePath] = append(subResources[tablePath], subResource{
			operation: step.Operation,
			subType:   step.Type,
			row:       step.Row,
		})
	}
	// Without source diffs, whether the plan creates the table of a row is
	// in the steps too.
	if len(p.SourceDiffs) == 0 && len(rowSteps) > 0 {
		for _, group := range p.Groups {
			for _, step := range group.Steps {
				if _, hasRows := tableNames[step.Path]; hasRows && step.Type == diff.DiffTypeTable.String() {
					tableOperations[step.Path] = step.Operation
				}
			}
		}
	}

	// Get all unique table paths (from both direct table changes and sub-resources)
	allTables := make(map[string]bool)
	for tablePath := range tableOperations {
		allTables[tablePath] = true
	}
	for tablePath := range subResources {
		allTables[tablePath] = true
	}

	// Sort table paths for consistent output
	var sortedTables []string
	for tablePath := range allTables {
		sortedTables = append(sortedTables, tablePath)
	}
	sort.Strings(sortedTables)

	// Display each table once with all its changes
	for _, tablePath := range sortedTables {
		var symbol string
		if operation, hasDirectChange := tableOperations[tablePath]; hasDirectChange {
			// Table has direct changes, use the operation to determine symbol
			switch operation {
			case "create":
				symbol = c.PlanSymbol("add")
			case "alter":
				symbol = c.PlanSymbol("change")
			case "drop":
				symbol = c.PlanSymbol("destroy")
			default:
				symbol = c.PlanSymbol("change")
			}
		} else {
			// Table has no direct changes, only sub-resource changes
			// Sub-resource changes to existing tables should always be considered modifications
			symbol = c.PlanSymbol("change")
		}

		tableName, named := tableNames[tablePath]
		if !named {
			tableName = getLastPathComponent(tablePath)
		}
		fmt.Fprintf(summary, "  %s %s\n", symbol, tableName)

		// Show sub-resources for this table
		if subResourceList, exists := subResources[tablePath]; exists {
			// Sort sub-resources by type then path, and the rows after them by
			// key: the row statements run after the schema changes.
			sort.Slice(subResourceList, func(i, j int) bool {
				a, b := subResourceList[i], subResourceList[j]
				if (a.row != nil) != (b.row != nil) {
					return a.row == nil
				}
				if a.row != nil {
					return a.row.Key < b.row.Key
				}
				if a.subType != b.subType {
					return a.subType < b.subType
				}
				return a.path < b.path
			})

			for _, subRes := range subResourceList {
				if subRes.row != nil {
					writeRowChange(summary, c, subRes.operation, subRes.row)
					continue
				}

				// Extract object name from source
				objectName := getObjectNameFromSource(subRes.source)

				if subRes.subType == diff.DiffTypeTableIndex.String() && subRes.operation == diff.DiffOperationAttach.String() {
					fmt.Fprintf(summary, "    %s %s (index attachment)\n", c.PlanSymbol("change"), objectName)
					continue
				}

				// Partition detach/attach: both are a modification of the table
				if subRes.subType == diff.DiffTypeTablePartition.String() {
					fmt.Fprintf(summary, "    %s %s (%s partition)\n", c.PlanSymbol("change"), objectName, subRes.operation)
					continue
				}

				// Inheritance parent changes: likewise a modification of the table
				if subRes.subType == diff.DiffTypeTableInherit.String() {
					fmt.Fprintf(summary, "    %s %s (%s)\n", c.PlanSymbol("change"), objectName, strings.ReplaceAll(subRes.operation, "_", " "))
					continue
				}

				// Handle online index replacement display
				if subRes.subType == diff.DiffTypeTableIndex.String() && subRes.operation == diff.DiffOperationAlter.String() {
					subSymbol := c.PlanSymbol("change")
					displaySubType := strings.TrimPrefix(subRes.subType, "table.")
					fmt.Fprintf(summary, "    %s %s (%s - %s)\n", subSymbol, objectName, displaySubType, indexAlterLabel(subRes.source))
					continue
				}

				var subSymbol string
				switch subRes.operation {
				case "create":
					subSymbol = c.PlanSymbol("add")
				case "alter":
					subSymbol = c.PlanSymbol("change")
				case "drop":
					subSymbol = c.PlanSymbol("destroy")
				default:
					subSymbol = c.PlanSymbol("change")
				}
				// Clean up sub-resource type for display (remove "table." prefix)
				displaySubType := strings.TrimPrefix(subRes.subType, "table.")
				fmt.Fprintf(summary, "    %s %s (%s)\n", subSymbol, objectName, displaySubType)
			}
		}
	}
}

// rowSteps returns the steps of the plan that change a row, in plan order.
func (p *Plan) rowSteps() []Step {
	var steps []Step
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.isRowChange() {
				steps = append(steps, step)
			}
		}
	}
	return steps
}

// rowTablePath returns the path of the table of a row change, as the path of
// a table change spells it: schema.table.
func rowTablePath(row *diff.RowChange) string {
	return row.Schema + "." + row.Table
}

// writeRowChange lists one row change under its table: the row by its key,
// and under a modified row one line for each column that its UPDATE sets,
// with the value the database has and the value that is written.
//
// A key, a column name and a value are data, and the old value is whatever
// the database holds. They are printed with their control characters written
// out (see visible), so that none of them can add lines to the listing or
// send the terminal an escape sequence. The SQL section has the statements
// as they run.
func writeRowChange(summary *strings.Builder, c *color.Color, operation string, row *diff.RowChange) {
	symbol := c.PlanSymbol("change")
	switch operation {
	case "create":
		symbol = c.PlanSymbol("add")
	case "drop":
		symbol = c.PlanSymbol("destroy")
	}
	fmt.Fprintf(summary, "    %s %s (row)\n", symbol, strings.Join(visible(row.Key), ""))
	for _, change := range row.Changes {
		column := strings.Join(visible(change.Column), "")
		written := shownValue(change.New)
		switch {
		case change.Old == nil:
			// No value was read from the database: the plan adds the column,
			// or its values were generated.
			fmt.Fprintf(summary, "        %s: %s\n", column, written)
		case *change.Old == change.New:
			// The plan writes the column for every row, as after a change of
			// its type, and this row reads as it did.
			fmt.Fprintf(summary, "        %s: %s (written again, same value)\n", column, written)
		default:
			line := fmt.Sprintf("        %s: %s → %s", column, shownValue(*change.Old), written)
			if shownValue(*change.Old) == written {
				// The two differ where they are no longer shown.
				line += " (differs past what is shown)"
			}
			summary.WriteString(line + "\n")
		}
	}
}

// maxValueLength is the most characters of a value that a row change shows.
const maxValueLength = 80

// shownValue returns the literal of a value as a row change shows it: with
// its control characters written out, and cut to maxValueLength characters
// when it is longer, the last of them an ellipsis. The cut counts the
// characters that are printed. It never falls inside a character that is
// written out, nor between a character and the marks that combine with it,
// so it can leave fewer characters than fit. The statement of the row has the
// whole value.
func shownValue(literal string) string {
	pieces := visible(literal)
	length := 0
	for _, piece := range pieces {
		length += utf8.RuneCountInString(piece)
	}
	if length <= maxValueLength {
		return strings.Join(pieces, "")
	}
	kept, length := 0, 0
	for kept < len(pieces) && length+utf8.RuneCountInString(pieces[kept]) <= maxValueLength-1 {
		length += utf8.RuneCountInString(pieces[kept])
		kept++
	}
	for kept > 0 && kept < len(pieces) && isCombiningMark(pieces[kept]) {
		kept--
	}
	return strings.Join(pieces[:kept], "") + "…"
}

// isCombiningMark reports whether a piece of visible is a mark that is drawn
// together with the character before it, such as a combining accent.
func isCombiningMark(piece string) bool {
	r, _ := utf8.DecodeRuneInString(piece)
	return unicode.Is(unicode.M, r)
}

// visible returns text as the listing prints it, one piece for each character
// of the text. A character that would change how the lines around it are
// read is written out instead:
//
//   - a line break, a carriage return and a tab as \n, \r and \t;
//   - the other C0 control characters and DEL as \x1b, and so is a byte that
//     is not UTF-8, which a terminal may take for a control character;
//   - the C1 control characters, the line and paragraph separators and the
//     characters that change the direction of text as \u202e.
//
// A backslash is left as it is. In the literal of a value that keeps the
// written-out form apart from the text it stands for: a value that holds a
// backslash is an escape string, E'...', with the backslash doubled. A key
// or a column name that holds the two characters \n prints like one that
// holds a line break.
func visible(text string) []string {
	pieces := make([]string, 0, len(text))
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			pieces = append(pieces, fmt.Sprintf(`\x%02x`, text[i]))
		case r == '\n':
			pieces = append(pieces, `\n`)
		case r == '\r':
			pieces = append(pieces, `\r`)
		case r == '\t':
			pieces = append(pieces, `\t`)
		case r < 0x20 || r == 0x7f:
			pieces = append(pieces, fmt.Sprintf(`\x%02x`, r))
		case r >= 0x80 && r <= 0x9f, r == 0x2028, r == 0x2029, isBidiControl(r):
			pieces = append(pieces, fmt.Sprintf(`\u%04x`, r))
		default:
			pieces = append(pieces, text[i:i+size])
		}
		i += size
	}
	return pieces
}

// isBidiControl reports whether a character changes the direction that the
// text after it is drawn in, which can make a line read as something else
// than it holds.
func isBidiControl(r rune) bool {
	return r == 0x061c || r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}

// writeViewChanges handles view-specific output with proper grouping
func (p *Plan) writeViewChanges(summary *strings.Builder, c *color.Color) {
	// Group all changes by view path and track operations
	viewOperations := make(map[string]string) // view_path -> operation
	subResources := make(map[string][]struct {
		operation string
		path      string
		subType   string
	})

	// Track all seen operations globally to avoid duplicates across groups
	seenOperations := make(map[string]bool) // "path.operation.subType" -> true

	// Track views that have "recreate" operations
	viewsRecreating := make(map[string]bool)

	// Use source diffs for summary calculation
	for _, step := range p.SourceDiffs {
		// Normalize object type
		stepObjTypeStr := step.Type.String()
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "views" {
			// This is a view-level change, record the operation
			// Track recreate operations so subsequent create is treated as modify
			if step.Operation.String() == "recreate" {
				viewsRecreating[step.Path] = true
			}
			viewOperations[step.Path] = step.Operation.String()
		} else if isSubResource(step.Type.String()) && strings.HasPrefix(step.Type.String(), "view.") {
			// This is a view sub-resource change
			viewPath := extractTablePathFromSubResource(step.Path, step.Type.String())
			if viewPath != "" {
				// Deduplicate all operations based on (type, operation, path) triplet
				operationKey := step.Path + "." + step.Operation.String() + "." + step.Type.String()
				if !seenOperations[operationKey] {
					seenOperations[operationKey] = true
					subResources[viewPath] = append(subResources[viewPath], struct {
						operation string
						path      string
						subType   string
					}{
						operation: step.Operation.String(),
						path:      step.Path,
						subType:   step.Type.String(),
					})
				}
			}
		}
	}

	// Get all unique view paths (from both direct view changes and sub-resources)
	allViews := make(map[string]bool)
	for viewPath := range viewOperations {
		allViews[viewPath] = true
	}
	for viewPath := range subResources {
		allViews[viewPath] = true
	}

	// Sort view paths for consistent output
	var sortedViews []string
	for viewPath := range allViews {
		sortedViews = append(sortedViews, viewPath)
	}
	sort.Strings(sortedViews)

	// Display each view once with all its changes
	for _, viewPath := range sortedViews {
		var symbol string
		if operation, hasDirectChange := viewOperations[viewPath]; hasDirectChange {
			// If this path had a "recreate" and now shows "create", treat as modify
			if viewsRecreating[viewPath] && operation == "create" {
				operation = "alter"
			}
			// View has direct changes, use the operation to determine symbol
			switch operation {
			case "create":
				symbol = c.PlanSymbol("add")
			case "alter", "recreate":
				// Both "alter" and "recreate" are modifications
				symbol = c.PlanSymbol("change")
			case "drop":
				symbol = c.PlanSymbol("destroy")
			default:
				symbol = c.PlanSymbol("change")
			}
		} else {
			// View has no direct changes, only sub-resource changes
			// Sub-resource changes to existing views should always be considered modifications
			symbol = c.PlanSymbol("change")
		}

		fmt.Fprintf(summary, "  %s %s\n", symbol, getLastPathComponent(viewPath))

		// Show sub-resources for this view
		if subResourceList, exists := subResources[viewPath]; exists {
			// Sort sub-resources by type then path
			sort.Slice(subResourceList, func(i, j int) bool {
				if subResourceList[i].subType != subResourceList[j].subType {
					return subResourceList[i].subType < subResourceList[j].subType
				}
				return subResourceList[i].path < subResourceList[j].path
			})

			for _, subRes := range subResourceList {
				var subSymbol string
				switch subRes.operation {
				case "create":
					subSymbol = c.PlanSymbol("add")
				case "alter":
					subSymbol = c.PlanSymbol("change")
				case "drop":
					subSymbol = c.PlanSymbol("destroy")
				default:
					subSymbol = c.PlanSymbol("change")
				}
				// Clean up sub-resource type for display (remove "view." prefix)
				displaySubType := strings.TrimPrefix(subRes.subType, "view.")
				fmt.Fprintf(summary, "    %s %s (%s)\n", subSymbol, getLastPathComponent(subRes.path), displaySubType)
			}
		}
	}
}

// writeMaterializedViewChanges handles materialized view-specific output with proper grouping
func (p *Plan) writeMaterializedViewChanges(summary *strings.Builder, c *color.Color) {
	// Group all changes by materialized view path and track operations
	mvOperations := make(map[string]string) // mv_path -> operation
	subResources := make(map[string][]struct {
		operation string
		path      string
		subType   string
		source    diff.DiffSource
	})

	// Track all seen operations globally to avoid duplicates across groups
	seenOperations := make(map[string]bool) // "path.operation.subType" -> true

	// Track materialized views that have "recreate" operations
	mvsRecreating := make(map[string]bool)

	// Use source diffs for summary calculation
	for _, step := range p.SourceDiffs {
		// Normalize object type
		stepObjTypeStr := step.Type.String()
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "materialized_views" {
			// Track recreate operations so subsequent create is treated as modify
			if step.Operation.String() == "recreate" {
				mvsRecreating[step.Path] = true
			}
			// This is a materialized view-level change, record the operation
			mvOperations[step.Path] = step.Operation.String()
		} else if isSubResource(step.Type.String()) && strings.HasPrefix(step.Type.String(), "materialized_view.") {
			// This is a materialized view sub-resource change
			mvPath := extractTablePathFromSubResource(step.Path, step.Type.String())
			if mvPath != "" {
				// Deduplicate all operations based on (type, operation, path) triplet
				operationKey := step.Path + "." + step.Operation.String() + "." + step.Type.String()
				if !seenOperations[operationKey] {
					seenOperations[operationKey] = true
					subResources[mvPath] = append(subResources[mvPath], struct {
						operation string
						path      string
						subType   string
						source    diff.DiffSource
					}{
						operation: step.Operation.String(),
						path:      step.Path,
						subType:   step.Type.String(),
						source:    step.Source,
					})
				}
			}
		}
	}

	// Get all unique materialized view paths (from both direct changes and sub-resources)
	allMVs := make(map[string]bool)
	for mvPath := range mvOperations {
		allMVs[mvPath] = true
	}
	for mvPath := range subResources {
		allMVs[mvPath] = true
	}

	// Sort materialized view paths for consistent output
	var sortedMVs []string
	for mvPath := range allMVs {
		sortedMVs = append(sortedMVs, mvPath)
	}
	sort.Strings(sortedMVs)

	// Display each materialized view once with all its changes
	for _, mvPath := range sortedMVs {
		var symbol string
		if operation, hasDirectChange := mvOperations[mvPath]; hasDirectChange {
			// If this path had a "recreate" and now shows "create", treat as modify
			if mvsRecreating[mvPath] && operation == "create" {
				operation = "alter"
			}
			// Materialized view has direct changes, use the operation to determine symbol
			switch operation {
			case "create":
				symbol = c.PlanSymbol("add")
			case "alter", "recreate":
				// Both "alter" and "recreate" are modifications
				symbol = c.PlanSymbol("change")
			case "drop":
				symbol = c.PlanSymbol("destroy")
			default:
				symbol = c.PlanSymbol("change")
			}
		} else {
			// Materialized view has no direct changes, only sub-resource changes
			// Sub-resource changes to existing materialized views should always be considered modifications
			symbol = c.PlanSymbol("change")
		}

		fmt.Fprintf(summary, "  %s %s\n", symbol, getLastPathComponent(mvPath))

		// Show sub-resources for this materialized view
		if subResourceList, exists := subResources[mvPath]; exists {
			// Sort sub-resources by type then path
			sort.Slice(subResourceList, func(i, j int) bool {
				if subResourceList[i].subType != subResourceList[j].subType {
					return subResourceList[i].subType < subResourceList[j].subType
				}
				return subResourceList[i].path < subResourceList[j].path
			})

			for _, subRes := range subResourceList {
				// Handle online index replacement display
				if subRes.subType == diff.DiffTypeMaterializedViewIndex.String() && subRes.operation == diff.DiffOperationAlter.String() {
					subSymbol := c.PlanSymbol("change")
					displaySubType := strings.TrimPrefix(subRes.subType, "materialized_view.")
					fmt.Fprintf(summary, "    %s %s (%s - %s)\n", subSymbol, getLastPathComponent(subRes.path), displaySubType, indexAlterLabel(subRes.source))
					continue
				}

				var subSymbol string
				switch subRes.operation {
				case "create":
					subSymbol = c.PlanSymbol("add")
				case "alter":
					subSymbol = c.PlanSymbol("change")
				case "drop":
					subSymbol = c.PlanSymbol("destroy")
				default:
					subSymbol = c.PlanSymbol("change")
				}
				// Clean up sub-resource type for display (remove "materialized_view." prefix)
				displaySubType := strings.TrimPrefix(subRes.subType, "materialized_view.")
				fmt.Fprintf(summary, "    %s %s (%s)\n", subSymbol, getLastPathComponent(subRes.path), displaySubType)
			}
		}
	}
}

// writeNonTableChanges handles non-table objects with the original logic
func (p *Plan) writeNonTableChanges(summary *strings.Builder, objType string, c *color.Color) {
	// Collect changes for this object type
	var changes []struct {
		operation string
		path      string
	}

	// List a change once even when it spans several steps for the same object
	seen := make(map[string]bool)

	// Use source diffs for summary calculation
	for _, step := range p.SourceDiffs {
		// Normalize object type
		stepObjTypeStr := step.Type.String()
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}
		// Normalize underscores to spaces to match Type constants
		stepObjTypeStr = strings.ReplaceAll(stepObjTypeStr, "_", " ")

		if stepObjTypeStr == objType {
			key := sameChangeKey(stepObjTypeStr, step.Path, step.Operation.String(), step.Source)
			if key != "" && seen[key] {
				continue
			}
			if key != "" {
				seen[key] = true
			}
			changes = append(changes, struct {
				operation string
				path      string
			}{
				operation: step.Operation.String(),
				path:      step.Path,
			})
		}
	}

	// Sort changes by path for consistent output
	sort.Slice(changes, func(i, j int) bool {
		return changes[i].path < changes[j].path
	})

	// Write changes with appropriate symbols
	for _, change := range changes {
		var symbol string
		switch change.operation {
		case "create":
			symbol = c.PlanSymbol("add")
		case "alter":
			symbol = c.PlanSymbol("change")
		case "drop":
			symbol = c.PlanSymbol("destroy")
		default:
			symbol = c.PlanSymbol("change")
		}

		fmt.Fprintf(summary, "  %s %s\n", symbol, nonTableDisplayName(change.path))
	}
}

// revokedDefaultPathPrefix starts the path of a revoked default privilege:
// "revoked_default.<OBJECT_TYPE>.<object>".
const revokedDefaultPathPrefix = "revoked_default."

// nonTableDisplayName returns the name the summary lists for a non-table change.
// Most paths end in the name to show, so the last component is enough. A revoked
// default privilege path ends in the object itself, and a routine's signature
// can contain dots of its own ("nc_core(nm public.name)"), so its name is
// everything after the object type.
func nonTableDisplayName(path string) string {
	if rest, ok := strings.CutPrefix(path, revokedDefaultPathPrefix); ok {
		if _, name, ok := strings.Cut(rest, "."); ok && name != "" {
			return name
		}
	}
	return getLastPathComponent(path)
}

// isSubResource checks if the given type is a sub-resource of tables, views, or materialized views
func isSubResource(objType string) bool {
	return (strings.HasPrefix(objType, "table.") && objType != "table") ||
		(strings.HasPrefix(objType, "view.") && objType != "view") ||
		(strings.HasPrefix(objType, "materialized_view.") && objType != "materialized_view")
}

// getLastPathComponent extracts the last component from a dot-separated path
func getLastPathComponent(path string) string {
	parts := strings.Split(path, ".")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return path
}

// getObjectNameFromSource extracts the object name from the source object.
// This preserves object names that contain dots (e.g., "public.idx_users")
// indexAlterLabel describes an index alteration in the plan summary. An
// online rewrite normally builds the index again concurrently; when the diff
// adopted a finished candidate, no build runs and the summary says so. (#672)
func indexAlterLabel(source diff.DiffSource) string {
	if indexDiff, ok := source.(*diff.IndexDiff); ok && indexDiff.ReusedCandidate != "" {
		return "adopt finished candidate"
	}
	return "concurrent rebuild"
}

func getObjectNameFromSource(source diff.DiffSource) string {
	if source == nil {
		return ""
	}
	return source.GetObjectName()
}

// extractTablePathFromSubResource extracts the parent table, view, or materialized view path from a sub-resource path
func extractTablePathFromSubResource(subResourcePath, subResourceType string) string {
	if strings.HasPrefix(subResourceType, "table.") {
		// For sub-resources, the path format depends on the sub-resource type:
		// - "schema.table.resource_name" -> "schema.table" (indexes, policies, columns)
		// - "schema.table" -> "schema.table" (RLS, table comments)
		parts := strings.Split(subResourcePath, ".")

		// Special handling for RLS and table-level changes
		if subResourceType == "table.rls" || subResourceType == "table.comment" {
			// For RLS and table comments, the path is already the table path
			return subResourcePath
		}

		if len(parts) >= 2 {
			// For other sub-resources, return the first two parts as table path
			if len(parts) >= 3 {
				return parts[0] + "." + parts[1]
			}
			// If only 2 parts, it's likely "schema.table" already
			return subResourcePath
		}
	} else if strings.HasPrefix(subResourceType, "view.") {
		// For view sub-resources, the path format is similar:
		// - "schema.view.resource_name" -> "schema.view" (indexes, comments)
		// - "schema.view" -> "schema.view" (view-level comments)
		parts := strings.Split(subResourcePath, ".")

		// Special handling for view-level changes
		if subResourceType == "view.comment" {
			// For view comments, the path is already the view path
			return subResourcePath
		}

		if len(parts) >= 2 {
			// For other sub-resources, return the first two parts as view path
			if len(parts) >= 3 {
				return parts[0] + "." + parts[1]
			}
			// If only 2 parts, it's likely "schema.view" already
			return subResourcePath
		}
	} else if strings.HasPrefix(subResourceType, "materialized_view.") {
		// For materialized view sub-resources, the path format is similar:
		// - "schema.mv.resource_name" -> "schema.mv" (indexes, comments)
		// - "schema.mv" -> "schema.mv" (materialized view-level comments)
		parts := strings.Split(subResourcePath, ".")

		// Special handling for materialized view-level changes
		if subResourceType == "materialized_view.comment" {
			// For materialized view comments, the path is already the materialized view path
			return subResourcePath
		}

		if len(parts) >= 2 {
			// For other sub-resources, return the first two parts as materialized view path
			if len(parts) >= 3 {
				return parts[0] + "." + parts[1]
			}
			// If only 2 parts, it's likely "schema.materialized_view" already
			return subResourcePath
		}
	}
	return ""
}
