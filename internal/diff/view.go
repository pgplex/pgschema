package diff

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// generateCreateViewsSQL generates CREATE VIEW statements
// Views are assumed to be pre-sorted in topological order for dependency-aware creation
func generateCreateViewsSQL(views []*ir.View, targetSchema string, collector *diffCollector) {
	// Process views in the provided order (already topologically sorted)
	for _, view := range views {
		// If compare mode, CREATE OR REPLACE, otherwise CREATE
		sql := generateViewSQL(view, targetSchema, collector.qualifySchema)

		// Determine the diff type based on whether it's materialized
		diffType := DiffTypeView
		if view.Materialized {
			diffType = DiffTypeMaterializedView
		}

		// Create context for this statement
		context := &diffContext{
			Type:                diffType,
			Operation:           DiffOperationCreate,
			Path:                fmt.Sprintf("%s.%s", view.Schema, view.Name),
			Source:              view,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)

		// Add view comment
		if view.Comment != "" {
			viewName := qualifyEntityNameMode(view.Schema, view.Name, targetSchema, collector.qualifySchema)
			commentType := DiffTypeViewComment
			if view.Materialized {
				commentType = DiffTypeMaterializedViewComment
				sql := fmt.Sprintf("COMMENT ON MATERIALIZED VIEW %s IS %s;", viewName, quoteString(view.Comment))

				// Create context for this statement
				context := &diffContext{
					Type:                commentType,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s", view.Schema, view.Name),
					Source:              view,
					CanRunInTransaction: true,
				}

				collector.collect(context, sql)
			} else {
				sql := fmt.Sprintf("COMMENT ON VIEW %s IS %s;", viewName, quoteString(view.Comment))

				// Create context for this statement
				context := &diffContext{
					Type:                commentType,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s", view.Schema, view.Name),
					Source:              view,
					CanRunInTransaction: true,
				}

				collector.collect(context, sql)
			}
		}

		generateViewColumnCommentsSQL(nil, view, targetSchema, collector)

		// For materialized views, create indexes
		if view.Materialized && view.Indexes != nil {
			indexList := make([]*ir.Index, 0, len(view.Indexes))
			for _, index := range view.Indexes {
				indexList = append(indexList, index)
			}
			// Generate index SQL for materialized view indexes - use MaterializedView types
			generateCreateIndexesSQLWithType(indexList, targetSchema, collector, DiffTypeMaterializedViewIndex, DiffTypeMaterializedViewIndexComment)
		}

		// Create triggers on this view (e.g., INSTEAD OF triggers)
		if len(view.Triggers) > 0 {
			triggerList := make([]*ir.Trigger, 0, len(view.Triggers))
			for _, trigger := range view.Triggers {
				triggerList = append(triggerList, trigger)
			}
			generateCreateViewTriggersSQL(triggerList, targetSchema, collector)
		}
	}
}

// generateModifyViewsSQL generates CREATE OR REPLACE VIEW statements or comment changes
// preDroppedViews contains views that were already dropped in the pre-drop phase
// dependentViewsCtx contains views that depend on materialized views being recreated
// recreatedViews tracks views that were recreated as dependencies (to avoid duplicate processing)
// held lists the views created after this phase; views deferred for them are returned
func generateModifyViewsSQL(diffs []*viewDiff, targetSchema string, collector *diffCollector, preDroppedViews map[string]bool, dependentViewsCtx *dependentViewsContext, recreatedViews map[string]bool, held []*ir.View) (deferred []*ir.View) {
	// A recreated view whose new definition reads a view in held (new views
	// waiting for this phase) is only dropped here, as are its dependents
	// reading it; they are returned to be created with held once it exists,
	// in dependency order (#750).
	waitFor := append([]*ir.View{}, held...)

	// Track dependent views that have already been dropped to avoid redundant operations
	// when a view depends on multiple materialized views being recreated
	droppedDependentViews := make(map[string]bool)

	// Collect all dependent views that need to be recreated after ALL mat views are processed.
	// This is critical: if a view depends on multiple mat views being recreated, we must
	// wait until ALL mat views are recreated before recreating the dependent view.
	// Otherwise, recreating the view after the first mat view would cause the second
	// mat view's DROP to fail because the recreated view depends on it.
	var allDependentViewsToRecreate []*ir.View
	seenDependentViews := make(map[string]bool)

	// Phase 1: Drop all dependent views and drop/recreate views that require recreation
	for _, diff := range diffs {
		// Handle views that require recreation (DROP + CREATE)
		// This applies to materialized views with structural changes and
		// regular views with column changes incompatible with CREATE OR REPLACE (issue #308)
		if diff.RequiresRecreate {
			viewKey := diff.New.Schema + "." + diff.New.Name
			viewName := qualifyEntityName(diff.New.Schema, diff.New.Name, targetSchema)

			// Determine types based on whether view is materialized
			diffType := DiffTypeView
			if diff.New.Materialized {
				diffType = DiffTypeMaterializedView
			}

			// A view that also depends on another view being recreated is
			// dropped and rebuilt from the desired state with that view's
			// dependents (Phase 2), once the views it reads exist again.
			// Recreating it here too would emit its CREATE twice, the first
			// possibly before the view it reads is back (#601).
			if dependentViewsCtx.IsDependent(viewKey) {
				continue
			}

			// Get dependent views for this view
			var dependentViews []*ir.View
			if dependentViewsCtx != nil {
				dependentViews = dependentViewsCtx.GetDependents(viewKey)
			}

			// Drop dependent views first (in reverse order to handle nested dependencies).
			// We use RESTRICT (not CASCADE) to fail safely if there are transitive
			// dependencies that we haven't tracked. This prevents silently dropping
			// views that wouldn't be recreated.
			// Skip views that have already been dropped (when a view depends on multiple views).
			for i := len(dependentViews) - 1; i >= 0; i-- {
				depView := dependentViews[i]
				depViewKey := depView.Schema + "." + depView.Name

				// Skip if already dropped (view depends on multiple views being
				// recreated, or was dropped in the pre-drop phase)
				if droppedDependentViews[depViewKey] || (preDroppedViews != nil && preDroppedViews[depViewKey]) {
					continue
				}
				droppedDependentViews[depViewKey] = true

				depViewName := qualifyEntityName(depView.Schema, depView.Name, targetSchema)

				// Use the correct DROP variant based on relkind. IF EXISTS does NOT
				// suppress the error when the object exists with a different relkind,
				// so dropping a materialized view with DROP VIEW fails (issue #415).
				depDiffType := DiffTypeView
				dropDepSQL := fmt.Sprintf("DROP VIEW IF EXISTS %s RESTRICT;", depViewName)
				if depView.Materialized {
					depDiffType = DiffTypeMaterializedView
					dropDepSQL = fmt.Sprintf("DROP MATERIALIZED VIEW IF EXISTS %s RESTRICT;", depViewName)
				}

				depContext := &diffContext{
					Type:                depDiffType,
					Operation:           DiffOperationRecreate,
					Path:                fmt.Sprintf("%s.%s", depView.Schema, depView.Name),
					Source:              depView,
					CanRunInTransaction: true,
				}
				collector.collect(depContext, dropDepSQL)
			}

			// Collect dependent views for later recreation (deduplicated)
			for _, depView := range dependentViews {
				depViewKey := depView.Schema + "." + depView.Name
				if !seenDependentViews[depViewKey] {
					seenDependentViews[depViewKey] = true
					allDependentViewsToRecreate = append(allDependentViewsToRecreate, depView)
				}
			}

			if viewReferencesAnyDeferredView(diff.New, waitFor) {
				if preDroppedViews == nil || !preDroppedViews[viewKey] {
					dropSQL := fmt.Sprintf("DROP VIEW IF EXISTS %s RESTRICT;", viewName)
					if diff.New.Materialized {
						dropSQL = fmt.Sprintf("DROP MATERIALIZED VIEW %s RESTRICT;", viewName)
					}
					collector.collect(&diffContext{
						Type:                diffType,
						Operation:           DiffOperationRecreate,
						Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
						Source:              diff,
						CanRunInTransaction: true,
					}, dropSQL)
				}
				deferred = append(deferred, diff.New)
				waitFor = append(waitFor, diff.New)
				continue
			}

			// Check if already pre-dropped
			if preDroppedViews != nil && preDroppedViews[viewKey] {
				// Skip DROP, only CREATE since view was already dropped in pre-drop phase
				createSQL := generateViewSQL(diff.New, targetSchema, collector.qualifySchema)

				context := &diffContext{
					Type:                diffType,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
					Source:              diff,
					CanRunInTransaction: true,
				}
				collector.collect(context, createSQL)
			} else {
				// DROP the old view
				var dropSQL string
				if diff.New.Materialized {
					dropSQL = fmt.Sprintf("DROP MATERIALIZED VIEW %s RESTRICT;", viewName)
				} else {
					dropSQL = fmt.Sprintf("DROP VIEW IF EXISTS %s RESTRICT;", viewName)
				}
				createSQL := generateViewSQL(diff.New, targetSchema, collector.qualifySchema)

				statements := []SQLStatement{
					{
						SQL:                 dropSQL,
						CanRunInTransaction: true,
					},
					{
						SQL:                 createSQL,
						CanRunInTransaction: true,
					},
				}

				// Use DiffOperationAlter to categorize as a modification
				context := &diffContext{
					Type:                diffType,
					Operation:           DiffOperationAlter,
					Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
					Source:              diff,
					CanRunInTransaction: true,
				}
				collector.collectStatements(context, statements)
			}

			// Add view comment if present
			if diff.New.Comment != "" {
				var commentSQL string
				var commentType DiffType
				if diff.New.Materialized {
					commentSQL = fmt.Sprintf("COMMENT ON MATERIALIZED VIEW %s IS %s;", viewName, quoteString(diff.New.Comment))
					commentType = DiffTypeMaterializedViewComment
				} else {
					commentSQL = fmt.Sprintf("COMMENT ON VIEW %s IS %s;", viewName, quoteString(diff.New.Comment))
					commentType = DiffTypeViewComment
				}
				commentContext := &diffContext{
					Type:                commentType,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
					Source:              diff.New,
					CanRunInTransaction: true,
				}
				collector.collect(commentContext, commentSQL)
			}

			generateViewColumnCommentsSQL(nil, diff.New, targetSchema, collector)

			// Recreate indexes for materialized views
			if diff.New.Materialized && diff.New.Indexes != nil {
				indexList := make([]*ir.Index, 0, len(diff.New.Indexes))
				for _, index := range diff.New.Indexes {
					indexList = append(indexList, index)
				}
				generateCreateIndexesSQLWithType(indexList, targetSchema, collector, DiffTypeMaterializedViewIndex, DiffTypeMaterializedViewIndexComment)
			}

			// Dropping the view also dropped its triggers (e.g., INSTEAD OF
			// triggers), so recreate the desired-state triggers
			if len(diff.New.Triggers) > 0 {
				triggerList := make([]*ir.Trigger, 0, len(diff.New.Triggers))
				for _, trigger := range diff.New.Triggers {
					triggerList = append(triggerList, trigger)
				}
				generateCreateViewTriggersSQL(triggerList, targetSchema, collector)
			}

			continue // Skip the normal processing for this view
		}

		// Skip views that were already recreated as dependencies of a materialized view
		viewKey := diff.New.Schema + "." + diff.New.Name
		if recreatedViews != nil && recreatedViews[viewKey] {
			continue
		}

		// Skip views that were (or will be) dropped as part of a recreation
		// chain: the dependent recreation phase below rebuilds them entirely
		// from the desired-state IR (definition, options, comment, indexes,
		// triggers). Emitting metadata statements here (e.g., COMMENT ON VIEW)
		// would target a relation that does not exist at this point in the
		// plan. Recreate diffs are sorted first, so droppedDependentViews is
		// fully populated before any non-recreate diff is processed.
		if droppedDependentViews[viewKey] || (preDroppedViews != nil && preDroppedViews[viewKey]) {
			continue
		}

		// Check if only metadata changed and definition is identical
		// Both IRs come from pg_get_viewdef() at the same PostgreSQL version, so string comparison is sufficient
		definitionsEqual := diff.Old.Definition == diff.New.Definition
		optionsEqual := viewOptionsEqual(diff.Old.Options, diff.New.Options)
		columnCommentsChanged := !maps.Equal(diff.Old.ColumnComments, diff.New.ColumnComments)
		commentOnlyChange := (diff.CommentChanged || columnCommentsChanged) && definitionsEqual && optionsEqual && diff.Old.Materialized == diff.New.Materialized

		// Check if only indexes changed (for materialized views)
		hasIndexChanges := len(diff.AddedIndexes) > 0 || len(diff.DroppedIndexes) > 0 || len(diff.ModifiedIndexes) > 0
		indexOnlyChange := diff.New.Materialized && hasIndexChanges && definitionsEqual && optionsEqual && !diff.CommentChanged

		// Check if only triggers changed (for INSTEAD OF triggers on views)
		hasTriggerChanges := len(diff.AddedTriggers) > 0 || len(diff.DroppedTriggers) > 0 || len(diff.ModifiedTriggers) > 0
		triggerOnlyChange := hasTriggerChanges && definitionsEqual && optionsEqual && !diff.CommentChanged && !hasIndexChanges

		// Check if only options changed (e.g., security_invoker, security_barrier)
		optionsOnlyChange := diff.OptionsChanged && definitionsEqual && diff.Old.Materialized == diff.New.Materialized

		// Handle non-structural changes (comment-only, index-only, trigger-only, or options-only)
		if commentOnlyChange || indexOnlyChange || triggerOnlyChange || optionsOnlyChange {
			// Generate ALTER VIEW SET/RESET for option changes
			if diff.OptionsChanged {
				generateViewOptionChangesSQL(diff, targetSchema, collector)
			}

			// Only generate COMMENT ON VIEW statement if comment actually changed
			if diff.CommentChanged {
				viewName := qualifyEntityName(diff.New.Schema, diff.New.Name, targetSchema)

				// Determine the diff type and SQL based on whether it's materialized
				var sql string
				var diffType DiffType
				if diff.New.Materialized {
					diffType = DiffTypeMaterializedView
					if diff.NewComment == "" {
						sql = fmt.Sprintf("COMMENT ON MATERIALIZED VIEW %s IS NULL;", viewName)
					} else {
						sql = fmt.Sprintf("COMMENT ON MATERIALIZED VIEW %s IS %s;", viewName, quoteString(diff.NewComment))
					}
				} else {
					diffType = DiffTypeView
					if diff.NewComment == "" {
						sql = fmt.Sprintf("COMMENT ON VIEW %s IS NULL;", viewName)
					} else {
						sql = fmt.Sprintf("COMMENT ON VIEW %s IS %s;", viewName, quoteString(diff.NewComment))
					}
				}

				// Create context for this statement
				context := &diffContext{
					Type:                diffType,
					Operation:           DiffOperationAlter,
					Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
					Source:              diff,
					CanRunInTransaction: true,
				}

				collector.collect(context, sql)
			}

			// For materialized views, handle index modifications (only if indexes actually changed)
			if diff.New.Materialized && hasIndexChanges {
				generateIndexModifications(
					diff.DroppedIndexes,
					diff.AddedIndexes,
					diff.ModifiedIndexes,
					nil,
					targetSchema,
					DiffTypeMaterializedViewIndex,
					DiffTypeMaterializedViewIndexComment,
					collector,
				)
			}
		} else {
			// Create the new view (CREATE OR REPLACE works for regular views, materialized views are handled by drop/create cycle)
			sql := generateViewSQL(diff.New, targetSchema, collector.qualifySchema)

			// Determine diff type based on whether it's materialized
			diffType := DiffTypeView
			if diff.New.Materialized {
				diffType = DiffTypeMaterializedView
			}

			// Create context for this statement
			context := &diffContext{
				Type:                diffType,
				Operation:           DiffOperationAlter,
				Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
				Source:              diff,
				CanRunInTransaction: true,
			}

			collector.collect(context, sql)

			// Add view comment for recreated views
			if diff.New.Comment != "" {
				viewName := qualifyEntityName(diff.New.Schema, diff.New.Name, targetSchema)
				var commentSQL string
				var commentType DiffType

				if diff.New.Materialized {
					commentSQL = fmt.Sprintf("COMMENT ON MATERIALIZED VIEW %s IS %s;", viewName, quoteString(diff.New.Comment))
					commentType = DiffTypeMaterializedViewComment
				} else {
					commentSQL = fmt.Sprintf("COMMENT ON VIEW %s IS %s;", viewName, quoteString(diff.New.Comment))
					commentType = DiffTypeViewComment
				}

				// Create context for this statement
				context := &diffContext{
					Type:                commentType,
					Operation:           DiffOperationCreate,
					Path:                fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name),
					Source:              diff.New,
					CanRunInTransaction: true,
				}

				collector.collect(context, commentSQL)
			}

			// For materialized views that were recreated, recreate indexes
			if diff.New.Materialized && diff.New.Indexes != nil {
				indexList := make([]*ir.Index, 0, len(diff.New.Indexes))
				for _, index := range diff.New.Indexes {
					indexList = append(indexList, index)
				}
				generateCreateIndexesSQLWithType(indexList, targetSchema, collector, DiffTypeMaterializedViewIndex, DiffTypeMaterializedViewIndexComment)
			}
		}

		// Neither branch drops the view (CREATE OR REPLACE VIEW keeps existing
		// column comments), so only the changed column comments are emitted.
		generateViewColumnCommentsSQL(diff.Old, diff.New, targetSchema, collector)

		// Handle trigger changes (e.g., INSTEAD OF triggers) - applies to both branches above
		// Note: DroppedTriggers are skipped here because they are already processed in the DROP phase
		// (see generateDropTriggersFromModifiedViews in trigger.go)
		if len(diff.AddedTriggers) > 0 {
			generateCreateViewTriggersSQL(diff.AddedTriggers, targetSchema, collector)
		}
		for _, triggerDiff := range diff.ModifiedTriggers {
			// Only recreate the trigger when its definition actually changed.
			// Comment-only or enabled/disabled-only drift is applied via the
			// dedicated statements below without recreating the trigger
			// (matching the table-trigger path in table.go).
			structurallyEqual := triggersEqual(triggerDiff.Old, triggerDiff.New)
			commentChanged := triggerDiff.Old.Comment != triggerDiff.New.Comment
			enabledChanged := triggerDiff.Old.EnabledState != triggerDiff.New.EnabledState

			if !structurallyEqual {
				if triggerDiff.New.IsConstraint {
					// Constraint triggers don't support CREATE OR REPLACE, so DROP and CREATE
					viewName := getTableNameWithSchema(diff.New.Schema, diff.New.Name, targetSchema)
					dropSQL := fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;", ir.QuoteIdentifier(triggerDiff.Old.Name), viewName)
					dropContext := &diffContext{
						Type:                DiffTypeViewTrigger,
						Operation:           DiffOperationDrop,
						Path:                fmt.Sprintf("%s.%s.%s", diff.New.Schema, diff.New.Name, triggerDiff.Old.Name),
						Source:              triggerDiff.Old,
						CanRunInTransaction: true,
					}
					collector.collect(dropContext, dropSQL)

					createSQL := generateTriggerSQLWithMode(triggerDiff.New, targetSchema, collector.qualifySchema)
					createContext := &diffContext{
						Type:                DiffTypeViewTrigger,
						Operation:           DiffOperationCreate,
						Path:                fmt.Sprintf("%s.%s.%s", diff.New.Schema, diff.New.Name, triggerDiff.New.Name),
						Source:              triggerDiff.New,
						CanRunInTransaction: true,
					}
					collector.collect(createContext, createSQL)
				} else {
					sql := generateTriggerSQLWithMode(triggerDiff.New, targetSchema, collector.qualifySchema)
					context := &diffContext{
						Type:                DiffTypeViewTrigger,
						Operation:           DiffOperationAlter,
						Path:                fmt.Sprintf("%s.%s.%s", diff.New.Schema, diff.New.Name, triggerDiff.New.Name),
						Source:              triggerDiff.New,
						CanRunInTransaction: true,
					}
					collector.collect(context, sql)
				}
			}

			// Emit COMMENT ON TRIGGER for comment changes (including after a
			// constraint-trigger DROP+CREATE, which drops the existing comment).
			if commentChanged || (!structurallyEqual && triggerDiff.New.Comment != "") {
				generateTriggerComment(triggerDiff.New, diff.New.Schema, diff.New.Name, targetSchema, DiffTypeViewTrigger, collector)
			}
			// Emit ENABLE/DISABLE for enabled-state changes. Note PostgreSQL does
			// not allow disabling triggers on views, so this is effectively a
			// no-op for view triggers, but kept symmetric with the table path.
			if enabledChanged || (!structurallyEqual && triggerDiff.New.EnabledState != ir.TriggerEnabledOrigin) {
				generateTriggerEnabledState(triggerDiff.New, diff.New.Schema, diff.New.Name, targetSchema, DiffTypeViewTrigger, collector)
			}
		}
	}

	// Phase 2: Recreate all dependent views AFTER all materialized views have been processed.
	// This is critical for views that depend on multiple mat views being recreated.
	// Re-sort topologically to ensure correct order when views from different mat view
	// dependency lists have cross-dependencies (e.g., V3 from mat_B depends on V1 from mat_A).
	sortedDependentViews := topologicallySortViews(allDependentViewsToRecreate)
	for _, depView := range sortedDependentViews {
		depViewKey := depView.Schema + "." + depView.Name

		// Skip if already recreated by other means
		if recreatedViews != nil && recreatedViews[depViewKey] {
			continue
		}

		if viewReferencesAnyDeferredView(depView, waitFor) {
			deferred = append(deferred, depView)
			waitFor = append(waitFor, depView)
			if recreatedViews != nil {
				recreatedViews[depViewKey] = true
			}
			continue
		}

		createDepSQL := generateViewSQL(depView, targetSchema, collector.qualifySchema)

		// Categorize using the correct relkind so materialized dependents are
		// reported (and commented) as materialized views (issue #415).
		depDiffType := DiffTypeView
		depCommentType := DiffTypeViewComment
		commentKeyword := "VIEW"
		if depView.Materialized {
			depDiffType = DiffTypeMaterializedView
			depCommentType = DiffTypeMaterializedViewComment
			commentKeyword = "MATERIALIZED VIEW"
		}

		depContext := &diffContext{
			Type:                depDiffType,
			Operation:           DiffOperationRecreate,
			Path:                fmt.Sprintf("%s.%s", depView.Schema, depView.Name),
			Source:              depView,
			CanRunInTransaction: true,
		}
		collector.collect(depContext, createDepSQL)

		// Track this view as recreated to avoid duplicate processing
		if recreatedViews != nil {
			recreatedViews[depViewKey] = true
		}

		// Recreate view comment if present
		if depView.Comment != "" {
			depViewName := qualifyEntityName(depView.Schema, depView.Name, targetSchema)
			commentSQL := fmt.Sprintf("COMMENT ON %s %s IS %s;", commentKeyword, depViewName, quoteString(depView.Comment))
			commentContext := &diffContext{
				Type:                depCommentType,
				Operation:           DiffOperationCreate,
				Path:                fmt.Sprintf("%s.%s", depView.Schema, depView.Name),
				Source:              depView,
				CanRunInTransaction: true,
			}
			collector.collect(commentContext, commentSQL)
		}

		generateViewColumnCommentsSQL(nil, depView, targetSchema, collector)

		// Dropping a materialized view also drops its indexes, so recreate them
		// for materialized dependents (issue #415).
		if depView.Materialized && depView.Indexes != nil {
			indexList := make([]*ir.Index, 0, len(depView.Indexes))
			for _, index := range depView.Indexes {
				indexList = append(indexList, index)
			}
			generateCreateIndexesSQLWithType(indexList, targetSchema, collector, DiffTypeMaterializedViewIndex, DiffTypeMaterializedViewIndexComment)
		}

		// Dropping the view also dropped its triggers (e.g., INSTEAD OF
		// triggers), so recreate the desired-state triggers
		if len(depView.Triggers) > 0 {
			triggerList := make([]*ir.Trigger, 0, len(depView.Triggers))
			for _, trigger := range depView.Triggers {
				triggerList = append(triggerList, trigger)
			}
			generateCreateViewTriggersSQL(triggerList, targetSchema, collector)
		}
	}
	return deferred
}

// generateViewColumnCommentsSQL emits COMMENT ON COLUMN statements for the
// column comments of newView that differ from oldView, in column order.
// A nil oldView emits every comment of a freshly created view.
func generateViewColumnCommentsSQL(oldView, newView *ir.View, targetSchema string, collector *diffCollector) {
	var oldComments map[string]string
	if oldView != nil {
		oldComments = oldView.ColumnComments
	}
	if maps.Equal(oldComments, newView.ColumnComments) {
		return
	}

	diffType := DiffTypeViewColumnComment
	if newView.Materialized {
		diffType = DiffTypeMaterializedViewColumnComment
	}
	operation := DiffOperationCreate
	if oldView != nil {
		operation = DiffOperationAlter
	}
	viewName := qualifyColumnCommentTable(newView.Schema, newView.Name, targetSchema, collector.qualifySchema)

	for _, column := range newView.Columns {
		comment := newView.ColumnComments[column]
		if comment == oldComments[column] {
			continue
		}
		value := "NULL"
		if comment != "" {
			value = quoteString(comment)
		}
		context := &diffContext{
			Type:                diffType,
			Operation:           operation,
			Path:                fmt.Sprintf("%s.%s.%s", newView.Schema, newView.Name, column),
			Source:              newView,
			CanRunInTransaction: true,
		}
		collector.collect(context, fmt.Sprintf("COMMENT ON COLUMN %s.%s IS %s;", viewName, ir.QuoteIdentifier(column), value))
	}
}

// generateDropViewsSQL generates DROP [MATERIALIZED] VIEW statements
// Views are assumed to be pre-sorted in reverse topological order for dependency-aware dropping
func generateDropViewsSQL(views []*ir.View, targetSchema string, collector *diffCollector) {
	// Process views in the provided order (already reverse topologically sorted)
	for _, view := range views {
		viewName := qualifyEntityName(view.Schema, view.Name, targetSchema)
		var sql string
		var diffType DiffType
		if view.Materialized {
			sql = fmt.Sprintf("DROP MATERIALIZED VIEW %s RESTRICT;", viewName)
			diffType = DiffTypeMaterializedView
		} else {
			sql = fmt.Sprintf("DROP VIEW IF EXISTS %s CASCADE;", viewName)
			diffType = DiffTypeView
		}

		// Create context for this statement
		context := &diffContext{
			Type:                diffType,
			Operation:           DiffOperationDrop,
			Path:                fmt.Sprintf("%s.%s", view.Schema, view.Name),
			Source:              view,
			CanRunInTransaction: true,
		}

		collector.collect(context, sql)
	}
}

// generateViewSQL generates CREATE [OR REPLACE] [MATERIALIZED] VIEW statement
func generateViewSQL(view *ir.View, targetSchema string, qualifySchema bool) string {
	// Determine view name based on context
	var viewName string
	if targetSchema != "" {
		// For diff scenarios, use schema qualification logic (forced on when qualifySchema)
		viewName = qualifyEntityNameMode(view.Schema, view.Name, targetSchema, qualifySchema)
	} else {
		// For dump scenarios, always include schema prefix
		viewName = fmt.Sprintf("%s.%s", view.Schema, view.Name)
	}

	// Determine CREATE statement type
	var createClause string
	if view.Materialized {
		createClause = "CREATE MATERIALIZED VIEW IF NOT EXISTS"
	} else {
		createClause = "CREATE OR REPLACE VIEW"
	}

	// Add WITH clause for view options (e.g., security_invoker, security_barrier)
	var withClause string
	if len(view.Options) > 0 {
		withClause = " WITH (" + strings.Join(view.Options, ", ") + ")"
	}

	// Use the view definition as-is - it has already been normalized
	return fmt.Sprintf("%s %s%s AS\n%s;", createClause, viewName, withClause, view.Definition)
}

// generateViewOptionChangesSQL generates ALTER VIEW SET/RESET statements for option changes.
// Options are stored as sorted []string in "key=value" format (from pg_class.reloptions).
func generateViewOptionChangesSQL(diff *viewDiff, targetSchema string, collector *diffCollector) {
	viewName := qualifyEntityName(diff.New.Schema, diff.New.Name, targetSchema)

	diffType := DiffTypeView
	viewKeyword := "VIEW"
	if diff.New.Materialized {
		diffType = DiffTypeMaterializedView
		viewKeyword = "MATERIALIZED VIEW"
	}

	// Build maps from "key=value" slices for comparison
	oldMap := optionsToMap(diff.Old.Options)
	newMap := optionsToMap(diff.New.Options)

	// Collect options to SET (added or changed)
	var setOptions []string
	for _, opt := range diff.New.Options {
		key := optionKey(opt)
		if oldMap[key] != newMap[key] {
			setOptions = append(setOptions, opt)
		}
	}

	// Collect options to RESET (removed)
	var resetOptions []string
	for _, opt := range diff.Old.Options {
		key := optionKey(opt)
		if _, exists := newMap[key]; !exists {
			resetOptions = append(resetOptions, key)
		}
	}

	path := fmt.Sprintf("%s.%s", diff.New.Schema, diff.New.Name)

	if len(setOptions) > 0 {
		sql := fmt.Sprintf("ALTER %s %s SET (%s);", viewKeyword, viewName, strings.Join(setOptions, ", "))
		collector.collect(&diffContext{
			Type:                diffType,
			Operation:           DiffOperationAlter,
			Path:                path,
			Source:              diff,
			CanRunInTransaction: true,
		}, sql)
	}

	if len(resetOptions) > 0 {
		sql := fmt.Sprintf("ALTER %s %s RESET (%s);", viewKeyword, viewName, strings.Join(resetOptions, ", "))
		collector.collect(&diffContext{
			Type:                diffType,
			Operation:           DiffOperationAlter,
			Path:                path,
			Source:              diff,
			CanRunInTransaction: true,
		}, sql)
	}
}

// optionsToMap converts a []string of "key=value" options to a map[string]string.
func optionsToMap(options []string) map[string]string {
	m := make(map[string]string, len(options))
	for _, opt := range options {
		if idx := strings.Index(opt, "="); idx >= 0 {
			m[opt[:idx]] = opt[idx+1:]
		}
	}
	return m
}

// optionKey extracts the key from a "key=value" option string.
func optionKey(opt string) string {
	if idx := strings.Index(opt, "="); idx >= 0 {
		return opt[:idx]
	}
	return opt
}

// diffViewTriggers computes added, dropped, and modified triggers between two views
func diffViewTriggers(oldView, newView *ir.View) ([]*ir.Trigger, []*ir.Trigger, []*triggerDiff) {
	oldTriggers := oldView.Triggers
	newTriggers := newView.Triggers
	if oldTriggers == nil {
		oldTriggers = make(map[string]*ir.Trigger)
	}
	if newTriggers == nil {
		newTriggers = make(map[string]*ir.Trigger)
	}

	var added []*ir.Trigger
	var dropped []*ir.Trigger
	var modified []*triggerDiff

	for name, trigger := range newTriggers {
		if _, exists := oldTriggers[name]; !exists {
			added = append(added, trigger)
		}
	}
	for name, trigger := range oldTriggers {
		if _, exists := newTriggers[name]; !exists {
			dropped = append(dropped, trigger)
		}
	}
	for name, newTrigger := range newTriggers {
		if oldTrigger, exists := oldTriggers[name]; exists {
			// triggersEqual covers structural equality only; comment and
			// enabled/disabled state are tracked separately so that comment-only
			// or state-only drift is still reported as a modification (matching
			// the table-trigger path in table.go).
			commentChanged := oldTrigger.Comment != newTrigger.Comment
			enabledChanged := oldTrigger.EnabledState != newTrigger.EnabledState
			if !triggersEqual(oldTrigger, newTrigger) || commentChanged || enabledChanged {
				modified = append(modified, &triggerDiff{
					Old: oldTrigger,
					New: newTrigger,
				})
			}
		}
	}

	// Sort for deterministic output (Go map iteration is random)
	sort.Slice(added, func(i, j int) bool {
		return added[i].Name < added[j].Name
	})
	sort.Slice(dropped, func(i, j int) bool {
		return dropped[i].Name < dropped[j].Name
	})
	sort.Slice(modified, func(i, j int) bool {
		return modified[i].Old.Name < modified[j].Old.Name
	})

	return added, dropped, modified
}

// viewsEqual compares two views for equality
// Both IRs come from pg_get_viewdef() at the same PostgreSQL version, so string comparison is sufficient
func viewsEqual(old, new *ir.View) bool {
	if old.Schema != new.Schema {
		return false
	}
	if old.Name != new.Name {
		return false
	}

	// Check if materialized status differs
	if old.Materialized != new.Materialized {
		return false
	}

	// Compare view options (e.g., security_invoker, security_barrier)
	if !viewOptionsEqual(old.Options, new.Options) {
		return false
	}

	// Both definitions come from pg_get_viewdef(), so they are already normalized
	return old.Definition == new.Definition
}

// viewColumnsRequireRecreate checks whether the view's column set has changed
// in a way that requires DROP + CREATE instead of CREATE OR REPLACE.
// PostgreSQL's CREATE OR REPLACE VIEW only allows adding new columns at the end;
// it rejects any change to an existing column's name, position (issue #308)
// or type (issue #687).
func viewColumnsRequireRecreate(old, new *ir.View) bool {
	oldCols := old.Columns
	newCols := new.Columns

	// If column info is not available, fall back to safe behavior (no recreate needed;
	// CREATE OR REPLACE will fail at apply time if columns are incompatible)
	if len(oldCols) == 0 || len(newCols) == 0 {
		return false
	}

	// Existing columns were reordered, renamed, or removed — requires DROP + CREATE
	if len(newCols) < len(oldCols) {
		return true
	}
	for i, col := range oldCols {
		if newCols[i] != col {
			return true
		}
	}

	// Same names in the same order: an existing column whose type changed still
	// requires DROP + CREATE. Types are compared only when both sides carry them.
	if len(old.ColumnTypes) == len(oldCols) && len(new.ColumnTypes) == len(newCols) {
		for i := range oldCols {
			if old.ColumnTypes[i] != new.ColumnTypes[i] {
				return true
			}
		}
	}

	// Only new columns added at the end (or nothing changed): CREATE OR REPLACE is safe
	return false
}

// viewDependsOnView checks if viewA depends on viewB
func viewDependsOnView(viewA *ir.View, viewBName string) bool {
	if viewA == nil || viewA.Definition == "" {
		return false
	}
	return containsIdentifier(viewA.Definition, viewBName)
}

// viewDependsOnTable checks if a view depends on a specific table
// by checking if the table name appears in the view definition.
// Uses whole-word identifier matching (not plain substring) so that a table
// named "foo" does not falsely match "foobar" or an unrelated alias/CTE.
func viewDependsOnTable(view *ir.View, tableSchema, tableName string) bool {
	if view == nil || view.Definition == "" {
		return false
	}

	// Check for unqualified table name
	if containsIdentifier(view.Definition, tableName) {
		return true
	}

	// Check for qualified table name (schema.table)
	if containsQualifiedIdentifier(view.Definition, tableSchema, tableName) {
		return true
	}

	return false
}

// buildModifiedTableAddedColumnLookup returns a map of lowercased schema.tableName
// to a set of column names being added by ALTER TABLE on that table. Column
// names keep their spelling: containsIdentifier matches a name that needs
// quoting only in its exact quoted form, so "RequestId" must not become
// requestid. A column added to a parent reaches its inheritance children and
// partitions through the parent's ALTER TABLE, so each descendant in tables
// is listed with the parent's columns as well.
func buildModifiedTableAddedColumnLookup(modifiedTables []*tableDiff, tables map[string]*ir.Table) map[string]map[string]struct{} {
	lookup := make(map[string]map[string]struct{})
	for _, td := range modifiedTables {
		if len(td.AddedColumns) == 0 {
			continue
		}
		key := strings.ToLower(td.Table.Schema + "." + td.Table.Name)
		cols := make(map[string]struct{}, len(td.AddedColumns))
		for _, c := range td.AddedColumns {
			cols[c.Name] = struct{}{}
		}
		lookup[key] = cols
	}
	// Descendants may be several levels deep, so repeat until nothing changes.
	for changed := len(lookup) > 0; changed; {
		changed = false
		for _, table := range tables {
			parents := table.Inherits
			if table.PartitionOf != "" {
				parents = append(parents, ir.TableRef{Schema: table.PartitionOfSchema, Name: table.PartitionOf})
			}
			for _, parent := range parents {
				schema := parent.Schema
				if schema == "" {
					schema = table.Schema
				}
				parentCols, ok := lookup[strings.ToLower(schema+"."+parent.Name)]
				if !ok {
					continue
				}
				key := strings.ToLower(table.Schema + "." + table.Name)
				cols := lookup[key]
				if cols == nil {
					cols = make(map[string]struct{}, len(parentCols))
					lookup[key] = cols
				}
				for col := range parentCols {
					if _, seen := cols[col]; !seen {
						cols[col] = struct{}{}
						changed = true
					}
				}
			}
		}
	}
	return lookup
}

// viewReferencesAnyDeferredView reports whether the view's body references any
// of the provided deferred views by name. Used for transitive deferral so that
// view chains (V2 -> V1 -> added column) move together to the modify phase.
func viewReferencesAnyDeferredView(view *ir.View, deferred []*ir.View) bool {
	if view == nil || view.Definition == "" || len(deferred) == 0 {
		return false
	}
	for _, dv := range deferred {
		if viewDependsOnView(view, dv.Name) {
			return true
		}
		if dv.Schema != "" && viewDependsOnView(view, dv.Schema+"."+dv.Name) {
			return true
		}
	}
	return false
}

// viewReferencesAddedColumn reports whether the view's definition references
// any modified table AND at least one of the columns being added to that table.
// Both checks are required to avoid deferring views that simply happen to
// mention a column name being added to an unrelated table.
func viewReferencesAddedColumn(view *ir.View, addedCols map[string]map[string]struct{}) bool {
	if view == nil || view.Definition == "" || len(addedCols) == 0 {
		return false
	}
	for tableKey, cols := range addedCols {
		parts := strings.SplitN(tableKey, ".", 2)
		if len(parts) != 2 {
			continue
		}
		if !viewDependsOnTable(view, parts[0], parts[1]) {
			continue
		}
		for col := range cols {
			if containsIdentifier(view.Definition, col) {
				return true
			}
		}
	}
	return false
}

// dependentViewsContext tracks views that depend on views being recreated
type dependentViewsContext struct {
	// dependents maps view key (schema.name) to list of dependent views
	dependents map[string][]*ir.View
}

// newDependentViewsContext creates a new context for tracking dependent views
func newDependentViewsContext() *dependentViewsContext {
	return &dependentViewsContext{
		dependents: make(map[string][]*ir.View),
	}
}

// GetDependents returns the list of views that depend on the given view being recreated
func (ctx *dependentViewsContext) GetDependents(viewKey string) []*ir.View {
	if ctx == nil || ctx.dependents == nil {
		return nil
	}
	return ctx.dependents[viewKey]
}

// exclude removes the views with the given schema.name keys from every
// dependents list, for views another phase recreates.
func (ctx *dependentViewsContext) exclude(keys map[string]bool) {
	if ctx == nil || len(keys) == 0 {
		return
	}
	for recreated, dependents := range ctx.dependents {
		var kept []*ir.View
		for _, view := range dependents {
			if !keys[view.Schema+"."+view.Name] {
				kept = append(kept, view)
			}
		}
		ctx.dependents[recreated] = kept
	}
}

// IsDependent reports whether the given view depends on a view being recreated
func (ctx *dependentViewsContext) IsDependent(viewKey string) bool {
	if ctx == nil {
		return false
	}
	for _, dependents := range ctx.dependents {
		for _, view := range dependents {
			if view.Schema+"."+view.Name == viewKey {
				return true
			}
		}
	}
	return false
}

// findDependentViewsForRecreatedViews finds all views that depend on views being recreated.
// This includes transitive dependencies (views that depend on views that depend on the recreated view).
// Handles both materialized views and regular views with RequiresRecreate (issue #308).
// allViews contains all views from the new state (used for dependency analysis and recreation)
// modifiedViews contains the views being recreated
// addedViews contains views that are newly added (not in old schema) - these should be excluded
// because they will be created in the CREATE phase after recreated views
func findDependentViewsForRecreatedViews(allViews map[string]*ir.View, modifiedViews []*viewDiff, addedViews []*ir.View) *dependentViewsContext {
	ctx := newDependentViewsContext()
	recreated := make(map[string]*ir.View)

	// Build a set of added view keys to exclude from dependents
	addedViewKeys := make(map[string]bool)
	for _, view := range addedViews {
		addedViewKeys[view.Schema+"."+view.Name] = true
	}

	for _, viewDiff := range modifiedViews {
		if !viewDiff.RequiresRecreate {
			continue
		}

		recreatedViewKey := viewDiff.New.Schema + "." + viewDiff.New.Name
		recreated[recreatedViewKey] = viewDiff.New

		// Find all views that directly depend on this view being recreated
		// Exclude newly added views - they will be created in CREATE phase
		directDependents := make([]*ir.View, 0)
		for _, view := range allViews {
			viewKey := view.Schema + "." + view.Name
			if addedViewKeys[viewKey] {
				continue // Skip newly added views
			}
			// Skip the view being recreated itself
			if viewKey == recreatedViewKey {
				continue
			}
			if viewDependsOnView(view, viewDiff.New.Name) ||
				viewDependsOnView(view, viewDiff.New.Schema+"."+viewDiff.New.Name) {
				directDependents = append(directDependents, view)
			}
		}

		// Find transitive dependencies (views that depend on the direct dependents)
		// Also exclude added views from transitive search
		allDependents := findTransitiveDependents(directDependents, allViews, addedViewKeys)

		// Topologically sort the dependents so they can be dropped/recreated in correct order
		sortedDependents := topologicallySortViews(allDependents)

		ctx.dependents[recreatedViewKey] = sortedDependents
	}

	ctx.breakRecreatedViewCycles(recreated)
	return ctx
}

// breakRecreatedViewCycles makes sure every recreated view is created again
// (#750). A recreated view listed as a dependent of another recreated view is
// left to that view's dependents phase, which assumes some recreated view that
// is not itself skipped lists it. Dependencies are found by name in the
// definition text, so a column or alias sharing a view's name can list a
// recreated view as its own dependent, or two recreated views as each other's:
// every view in such a loop would be skipped and none created again. PostgreSQL
// rejects a real dependency cycle, so at least one link of the loop is false.
// The view is taken out of its own list, and in a loop that no other recreated
// view covers, the first view by name is recreated directly and the rest
// follow as its dependents. Within such a loop the first view by name that
// reads none of the others as a relation goes first (see readsRelation).
func (ctx *dependentViewsContext) breakRecreatedViewCycles(recreated map[string]*ir.View) {
	roots := sortedKeys(ctx.dependents)
	for _, root := range roots {
		ctx.dependents[root] = slices.DeleteFunc(ctx.dependents[root], func(view *ir.View) bool {
			return view.Schema+"."+view.Name == root
		})
	}

	covered := make(map[string]bool)
	processed := make(map[string]bool)
	process := func(root string) {
		processed[root] = true
		for _, view := range ctx.dependents[root] {
			covered[view.Schema+"."+view.Name] = true
		}
	}
	for _, root := range roots {
		if !ctx.IsDependent(root) {
			process(root)
		}
	}
	for {
		var pending []string
		for _, root := range roots {
			if !processed[root] && !covered[root] {
				pending = append(pending, root)
			}
		}
		if len(pending) == 0 {
			return
		}
		// Prefer a view that reads none of the other pending views as a
		// relation: the link to it from the others is the false one, so it
		// can be created first. Fall back to name order.
		pick := pending[0]
		for _, candidate := range pending {
			if !readsAnyOf(recreated[candidate], pending, recreated) {
				pick = candidate
				break
			}
		}
		ctx.exclude(map[string]bool{pick: true})
		process(pick)
	}
}

// readsAnyOf reports whether view reads, as a relation, any of the views with
// the given keys other than itself (see readsRelation).
func readsAnyOf(view *ir.View, keys []string, views map[string]*ir.View) bool {
	for _, key := range keys {
		other := views[key]
		if other == nil || other == view {
			continue
		}
		if readsRelation(view.Definition, other.Schema, other.Name) {
			return true
		}
	}
	return false
}

// findTransitiveDependents finds all views that transitively depend on the given views.
// Returns all dependents including the initial views, with no duplicates.
// excludeKeys contains view keys to exclude (e.g., newly added views)
func findTransitiveDependents(initialViews []*ir.View, allViews map[string]*ir.View, excludeKeys map[string]bool) []*ir.View {
	if len(initialViews) == 0 {
		return nil
	}

	// Track visited views to avoid duplicates and cycles
	visited := make(map[string]bool)
	var result []*ir.View

	// Queue for BFS traversal
	queue := make([]*ir.View, 0, len(initialViews))
	for _, v := range initialViews {
		key := v.Schema + "." + v.Name
		if !visited[key] {
			visited[key] = true
			queue = append(queue, v)
			result = append(result, v)
		}
	}

	// BFS to find all transitive dependents
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		// Find views that depend on the current view. Materialized views are
		// included: a matview stacked on a dependent regular view blocks that
		// view's RESTRICT drop just like a regular view would, and the
		// recreation path already handles materialized dependents (issue #415).
		for _, view := range allViews {
			viewKey := view.Schema + "." + view.Name
			if visited[viewKey] {
				continue
			}
			if excludeKeys != nil && excludeKeys[viewKey] {
				continue // Skip excluded views (e.g., newly added views)
			}

			// Check if this view depends on the current view (unqualified or schema-qualified)
			if viewDependsOnView(view, current.Name) ||
				viewDependsOnView(view, current.Schema+"."+current.Name) {
				visited[viewKey] = true
				queue = append(queue, view)
				result = append(result, view)
			}
		}
	}

	return result
}

// sortModifiedViewsForProcessing sorts modifiedViews to ensure views
// with RequiresRecreate are processed first. This ensures dependent views are
// added to recreatedViews before their own modifications would be processed.
func sortModifiedViewsForProcessing(views []*viewDiff) {
	sort.SliceStable(views, func(i, j int) bool {
		// Views with RequiresRecreate should come first
		iRecreate := views[i].RequiresRecreate
		jRecreate := views[j].RequiresRecreate

		if iRecreate && !jRecreate {
			return true
		}
		if !iRecreate && jRecreate {
			return false
		}

		// Otherwise maintain relative order (stable sort)
		return false
	})
}

// viewOptionsEqual compares two view option slices for equality
func viewOptionsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i, opt := range a {
		if opt != b[i] {
			return false
		}
	}
	return true
}
