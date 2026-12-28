package plan

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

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
	Path      string `json:"path,omitempty"`      // e.g., "public.users"; names are joined with diff.Path
	// Continuation marks a step that carries on a change an earlier step
	// began: a further statement of the same change, or the deferred
	// ALTER SEQUENCE ... OWNED BY of a new sequence. The listing and the
	// counts take the change from the step that began it.
	Continuation bool `json:"continuation,omitempty"`
	// Label is what the listing says about the change in place of the usual
	// words, e.g. "adopt finished candidate" for an index.
	Label string `json:"label,omitempty"`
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

	// SourceDiffs stores the diffs the plan was built from. It is only
	// serialized in debug mode and nothing reads it back: the listing and
	// the counts come from the steps.
	SourceDiffs []diff.Diff `json:"source_diffs,omitempty"`
}

// PlanSummary provides counts of changes by type
type PlanSummary struct {
	Total   int                    `json:"total"`
	Add     int                    `json:"add"`
	Change  int                    `json:"change"`
	Destroy int                    `json:"destroy"`
	ByType  map[string]TypeSummary `json:"by_type"`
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
	TypeRole                    Type = "roles"
	TypeMembership              Type = "memberships"
	TypeDatabase                Type = "databases"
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
		TypeRole,
		TypeMembership,
		TypeDatabase,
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

	// Creates that add one object together (see sameChangeKey)
	begun := make(map[string]bool)

	// Convert diffs to steps
	for _, d := range diffs {
		// The first step of a change lists it; the others continue it.
		continuation := d.Continuation
		if key := sameChangeKey(d); key != "" {
			continuation = continuation || begun[key]
			begun[key] = true
		}
		label := changeLabel(d)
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

					Continuation: continuation,
					Label:        label,
				}
				continuation, label = true, ""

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

					Continuation: continuation,
					Label:        label,
				}
				continuation, label = true, ""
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
	return &plan, nil
}

// ========== PRIVATE METHODS ==========

// sameChangeKey identifies creates that together add one object: same type
// and path, emitted from the same source object (e.g. CREATE SEQUENCE plus a
// deferred ALTER SEQUENCE ... OWNED BY). They are listed and counted as a
// single addition. Alters and drops get no key. Keying on the source keeps
// distinct objects that share a path, such as overloaded functions, apart.
func sameChangeKey(d diff.Diff) string {
	if d.Source == nil || d.Operation != diff.DiffOperationCreate {
		return ""
	}
	return fmt.Sprintf("%s.%s.%p", d.Type, d.Path, d.Source)
}

// labelAdoptCandidate is the label of an index change that adopts the index
// an earlier, interrupted run left behind instead of building it again. (#672)
const labelAdoptCandidate = "adopt finished candidate"

// changeLabel returns the label of the change a diff makes, if it has one.
func changeLabel(d diff.Diff) string {
	if indexDiff, ok := d.Source.(*diff.IndexDiff); ok && d.Operation == diff.DiffOperationAlter && indexDiff.ReusedCandidate != "" {
		return labelAdoptCandidate
	}
	return ""
}

// indexAlterLabel describes an index alteration in the listing. An online
// rewrite normally builds the index again concurrently, unless the change
// carries a label of its own.
func indexAlterLabel(label string) string {
	if label != "" {
		return label
	}
	return "concurrent rebuild"
}

// change is one change the plan makes, as the listing and the counts see it.
type change struct {
	Type      string
	Operation string
	Path      string
	Label     string
}

// changes returns the changes of the plan in order. They are read from the
// steps, which are all a plan loaded from its JSON file has, so a loaded plan
// lists what the fresh plan listed.
func (p *Plan) changes() []change {
	var changes []change
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Continuation || step.Type == "" || step.Operation == "" || step.Path == "" {
				continue
			}
			changes = append(changes, change{
				Type:      step.Type,
				Operation: step.Operation,
				Path:      step.Path,
				Label:     step.Label,
			})
		}
	}
	return changes
}

// calculateSummaryFromSteps calculates summary statistics from the plan's changes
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

	// Track non-table/non-view/non-materialized-view operations
	nonTableOperations := make(map[string][]string) // objType -> []operations

	dataToProcess := p.changes()

	// Single-pass: process all steps, determining parent type from step.Type prefix
	// Sub-resource types encode their parent: "table.index", "view.index", "materialized_view.index"
	for _, step := range dataToProcess {
		// The owner of a non-table object: a change of that object
		if parent, ok := ownerStepParent(step.Type); ok {
			nonTableOperations[parent] = append(nonTableOperations[parent], "alter")
			continue
		}

		// Normalize object type to match the expected format (add 's' for plural)
		stepObjTypeStr := summaryTypeOf(step.Type)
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
			// For non-table/non-view objects, count each change
			nonTableOperations[stepObjTypeStr] = append(nonTableOperations[stepObjTypeStr], step.Operation)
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
	subResources := make(map[string][]struct {
		operation string
		path      string
		subType   string
		label     string
	})

	// Track all seen operations globally to avoid duplicates across groups
	seenOperations := make(map[string]bool) // "path.operation.subType" -> true

	for _, step := range p.changes() {
		// Normalize object type
		stepObjTypeStr := step.Type
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "tables" {
			// This is a table-level change, record the operation
			tableOperations[step.Path] = step.Operation
		} else if isSubResource(step.Type) && strings.HasPrefix(step.Type, "table.") {
			// This is a table sub-resource change (skip view sub-resources)
			tablePath := extractTablePathFromSubResource(step.Path, step.Type)
			if tablePath != "" {
				// Deduplicate all operations based on (type, operation, path) triplet
				operationKey := step.Path + "." + step.Operation + "." + step.Type
				if !seenOperations[operationKey] {
					seenOperations[operationKey] = true
					subResources[tablePath] = append(subResources[tablePath], struct {
						operation string
						path      string
						subType   string
						label     string
					}{
						operation: step.Operation,
						path:      step.Path,
						subType:   step.Type,
						label:     step.Label,
					})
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
	sortPaths(sortedTables)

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

		fmt.Fprintf(summary, "  %s %s\n", symbol, getLastPathComponent(tablePath))

		// Show sub-resources for this table
		if subResourceList, exists := subResources[tablePath]; exists {
			// Sort sub-resources by type then path
			sort.Slice(subResourceList, func(i, j int) bool {
				if subResourceList[i].subType != subResourceList[j].subType {
					return subResourceList[i].subType < subResourceList[j].subType
				}
				return pathSortKey(subResourceList[i].path) < pathSortKey(subResourceList[j].path)
			})

			for _, subRes := range subResourceList {
				objectName := getLastPathComponent(subRes.path)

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
					fmt.Fprintf(summary, "    %s %s (%s - %s)\n", subSymbol, objectName, displaySubType, indexAlterLabel(subRes.label))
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

	for _, step := range p.changes() {
		// Normalize object type
		stepObjTypeStr := step.Type
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "views" {
			// This is a view-level change, record the operation
			// Track recreate operations so subsequent create is treated as modify
			if step.Operation == "recreate" {
				viewsRecreating[step.Path] = true
			}
			viewOperations[step.Path] = step.Operation
		} else if isSubResource(step.Type) && strings.HasPrefix(step.Type, "view.") {
			// This is a view sub-resource change
			viewPath := extractTablePathFromSubResource(step.Path, step.Type)
			if viewPath != "" {
				// Deduplicate all operations based on (type, operation, path) triplet
				operationKey := step.Path + "." + step.Operation + "." + step.Type
				if !seenOperations[operationKey] {
					seenOperations[operationKey] = true
					subResources[viewPath] = append(subResources[viewPath], struct {
						operation string
						path      string
						subType   string
					}{
						operation: step.Operation,
						path:      step.Path,
						subType:   step.Type,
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
	sortPaths(sortedViews)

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
				return pathSortKey(subResourceList[i].path) < pathSortKey(subResourceList[j].path)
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
		label     string
	})

	// Track all seen operations globally to avoid duplicates across groups
	seenOperations := make(map[string]bool) // "path.operation.subType" -> true

	// Track materialized views that have "recreate" operations
	mvsRecreating := make(map[string]bool)

	for _, step := range p.changes() {
		// Normalize object type
		stepObjTypeStr := step.Type
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}

		if stepObjTypeStr == "materialized_views" {
			// Track recreate operations so subsequent create is treated as modify
			if step.Operation == "recreate" {
				mvsRecreating[step.Path] = true
			}
			// This is a materialized view-level change, record the operation
			mvOperations[step.Path] = step.Operation
		} else if isSubResource(step.Type) && strings.HasPrefix(step.Type, "materialized_view.") {
			// This is a materialized view sub-resource change
			mvPath := extractTablePathFromSubResource(step.Path, step.Type)
			if mvPath != "" {
				// Deduplicate all operations based on (type, operation, path) triplet
				operationKey := step.Path + "." + step.Operation + "." + step.Type
				if !seenOperations[operationKey] {
					seenOperations[operationKey] = true
					subResources[mvPath] = append(subResources[mvPath], struct {
						operation string
						path      string
						subType   string
						label     string
					}{
						operation: step.Operation,
						path:      step.Path,
						subType:   step.Type,
						label:     step.Label,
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
	sortPaths(sortedMVs)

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
				return pathSortKey(subResourceList[i].path) < pathSortKey(subResourceList[j].path)
			})

			for _, subRes := range subResourceList {
				// Handle online index replacement display
				if subRes.subType == diff.DiffTypeMaterializedViewIndex.String() && subRes.operation == diff.DiffOperationAlter.String() {
					subSymbol := c.PlanSymbol("change")
					displaySubType := strings.TrimPrefix(subRes.subType, "materialized_view.")
					fmt.Fprintf(summary, "    %s %s (%s - %s)\n", subSymbol, getLastPathComponent(subRes.path), displaySubType, indexAlterLabel(subRes.label))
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

	for _, step := range p.changes() {
		// Normalize object type
		stepObjTypeStr := summaryTypeOf(step.Type)
		if !strings.HasSuffix(stepObjTypeStr, "s") {
			stepObjTypeStr += "s"
		}
		// Normalize underscores to spaces to match Type constants
		stepObjTypeStr = strings.ReplaceAll(stepObjTypeStr, "_", " ")

		// An ownership change is listed as a change of its object
		if parent, ok := ownerStepParent(step.Type); ok {
			if parent == objType {
				changes = append(changes, struct {
					operation string
					path      string
				}{operation: "alter", path: step.Path})
			}
			continue
		}

		if stepObjTypeStr == objType {
			changes = append(changes, struct {
				operation string
				path      string
			}{
				operation: step.Operation,
				path:      step.Path,
			})
		}
	}

	// Sort changes by path for consistent output
	sort.Slice(changes, func(i, j int) bool {
		return pathSortKey(changes[i].path) < pathSortKey(changes[j].path)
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

		name := nonTableDisplayName(change.path)
		if objType == string(TypeMembership) {
			name = membershipDisplayName(change.path)
		}
		fmt.Fprintf(summary, "  %s %s\n", symbol, name)
	}
}

// membershipStepType is the step type of a role membership. Its summary type
// is not its own name in the plural, as it is for the other types.
const membershipStepType = "role.membership"

// summaryTypeOf returns the name a step type is counted and listed under,
// before it is made plural.
func summaryTypeOf(stepType string) string {
	if stepType == membershipStepType {
		return "membership"
	}
	return stepType
}

// membershipDisplayName returns how the summary lists a membership, whose
// path is the role and then its member: "app_login in app_runtime".
func membershipDisplayName(path string) string {
	names := diff.SplitPath(path)
	if len(names) != 2 {
		return path
	}
	return names[1] + " in " + names[0]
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

// ownerStepSuffix ends the type of an ownership step ("function.owner").
const ownerStepSuffix = ".owner"

// ownerStepParent returns the summary type an ownership step belongs to
// ("functions" for "function.owner"). Ownership of a table, view or
// materialized view is a sub-resource of it and reports false here.
func ownerStepParent(stepType string) (string, bool) {
	parent, ok := strings.CutSuffix(stepType, ownerStepSuffix)
	if !ok || isSubResource(stepType) {
		return "", false
	}
	return strings.ReplaceAll(parent, "_", " ") + "s", true
}

// isSubResource checks if the given type is a sub-resource of tables, views, or materialized views
func isSubResource(objType string) bool {
	return (strings.HasPrefix(objType, "table.") && objType != "table") ||
		(strings.HasPrefix(objType, "view.") && objType != "view") ||
		(strings.HasPrefix(objType, "materialized_view.") && objType != "materialized_view")
}

// pathSortKey is what the listing orders paths by: the names joined without
// the quotes, so a name that has to be quoted sorts by its own letters.
func pathSortKey(path string) string {
	return strings.Join(diff.SplitPath(path), ".")
}

// sortPaths sorts paths in the order of the listing.
func sortPaths(paths []string) {
	sort.SliceStable(paths, func(i, j int) bool {
		return pathSortKey(paths[i]) < pathSortKey(paths[j])
	})
}

// getLastPathComponent returns the last name of a path: the name of the
// object the path leads to.
func getLastPathComponent(path string) string {
	names := diff.SplitPath(path)
	return names[len(names)-1]
}

// extractTablePathFromSubResource returns the path of the table, view or
// materialized view that a sub-resource belongs to.
func extractTablePathFromSubResource(subResourcePath, subResourceType string) string {
	if !isSubResource(subResourceType) {
		return ""
	}
	switch subResourceType {
	case "table.rls", "table.comment", "view.comment", "materialized_view.comment",
		"table.owner", "view.owner", "materialized_view.owner":
		// The path is the path of the table or view itself
		return subResourcePath
	}
	// schema.table.name belongs to schema.table; a shorter path is the
	// table or view itself
	names := diff.SplitPath(subResourcePath)
	switch {
	case len(names) >= 3:
		return diff.Path(names[0], names[1])
	case len(names) == 2:
		return subResourcePath
	}
	return ""
}
