package diff

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// statisticDiff represents a statistics object whose target or comment changed
type statisticDiff struct {
	Old *ir.Statistic
	New *ir.Statistic
}

// diffStatistics compares the extended statistics of a table or materialized
// view. Kinds and targets cannot be altered, so a change to either drops the
// object and creates it again. So does a dependency on a re-created column,
// because DROP COLUMN removes every statistics object that uses the column.
// Each list is sorted by name.
func diffStatistics(oldStatistics, newStatistics map[string]*ir.Statistic, recreatedColumns map[string]bool) (added, dropped []*ir.Statistic, modified []*statisticDiff) {
	for name, newStatistic := range newStatistics {
		oldStatistic, exists := oldStatistics[name]
		switch {
		case !exists:
			added = append(added, newStatistic)
		case !slices.Equal(oldStatistic.Kinds, newStatistic.Kinds) || oldStatistic.Targets != newStatistic.Targets ||
			exprReferencesAnyColumn(oldStatistic.Targets, recreatedColumns):
			dropped = append(dropped, oldStatistic)
			added = append(added, newStatistic)
		case statisticsTarget(oldStatistic) != statisticsTarget(newStatistic) || oldStatistic.Comment != newStatistic.Comment:
			modified = append(modified, &statisticDiff{Old: oldStatistic, New: newStatistic})
		}
	}

	for name, oldStatistic := range oldStatistics {
		if _, exists := newStatistics[name]; !exists {
			dropped = append(dropped, oldStatistic)
		}
	}

	byName := func(a, b *ir.Statistic) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(added, byName)
	slices.SortFunc(dropped, byName)
	slices.SortFunc(modified, func(a, b *statisticDiff) int { return byName(a.New, b.New) })
	return added, dropped, modified
}

// sortedStatistics returns the statistics of a table or materialized view by name
func sortedStatistics(statistics map[string]*ir.Statistic) []*ir.Statistic {
	sorted := make([]*ir.Statistic, 0, len(statistics))
	for _, name := range sortedKeys(statistics) {
		sorted = append(sorted, statistics[name])
	}
	return sorted
}

// statisticsTarget returns the value for ALTER STATISTICS ... SET STATISTICS.
// -1 restores the default on every supported PostgreSQL version.
func statisticsTarget(statistic *ir.Statistic) int {
	if statistic.StatisticsTarget == nil {
		return -1
	}
	return *statistic.StatisticsTarget
}

func generateCreateStatisticsSQL(statistics []*ir.Statistic, targetSchema string, collector *diffCollector, statisticsType, commentType DiffType) {
	for _, statistic := range statistics {
		name := qualifyEntityNameMode(statistic.Schema, statistic.Name, targetSchema, collector.qualifySchema)
		kinds := ""
		if len(statistic.Kinds) > 0 {
			kinds = " (" + strings.Join(statistic.Kinds, ", ") + ")"
		}
		tableName := getTableNameWithSchemaMode(statistic.Schema, statistic.Table, targetSchema, collector.qualifySchema)
		statements := []SQLStatement{{
			SQL:                 fmt.Sprintf("CREATE STATISTICS IF NOT EXISTS %s%s ON %s FROM %s;", name, kinds, statistic.Targets, tableName),
			CanRunInTransaction: true,
		}}
		if statistic.StatisticsTarget != nil {
			statements = append(statements, SQLStatement{
				SQL:                 fmt.Sprintf("ALTER STATISTICS %s SET STATISTICS %d;", name, *statistic.StatisticsTarget),
				CanRunInTransaction: true,
			})
		}

		collector.collectStatements(&diffContext{
			Type:                statisticsType,
			Operation:           DiffOperationCreate,
			Path:                statisticPath(statistic),
			Source:              statistic,
			CanRunInTransaction: true,
		}, statements)

		if statistic.Comment != "" {
			generateStatisticComment(statistic, targetSchema, DiffOperationCreate, collector, commentType)
		}
	}
}

func generateDropStatisticsSQL(statistics []*ir.Statistic, targetSchema string, collector *diffCollector, statisticsType DiffType) {
	for _, statistic := range statistics {
		name := qualifyEntityNameMode(statistic.Schema, statistic.Name, targetSchema, collector.qualifySchema)
		collector.collect(&diffContext{
			Type:                statisticsType,
			Operation:           DiffOperationDrop,
			Path:                statisticPath(statistic),
			Source:              statistic,
			CanRunInTransaction: true,
		}, fmt.Sprintf("DROP STATISTICS IF EXISTS %s;", name))
	}
}

// generateDropStatisticsFromModifiedRelations drops, in the drop phase, the
// statistics that a modified table or materialized view loses or has in
// another form. They must go before DROP FUNCTION, because an expression
// statistic depends on the functions it calls, and before any column change,
// because DROP COLUMN drops the statistics that use the column. A
// materialized view already dropped in the pre-drop phase took its
// statistics with it.
func generateDropStatisticsFromModifiedRelations(tables []*tableDiff, views []*viewDiff, targetSchema string, collector *diffCollector, preDroppedViews map[string]bool) {
	for _, td := range tables {
		generateDropStatisticsSQL(td.DroppedStatistics, targetSchema, collector, DiffTypeTableStatistics)
	}
	// modifiedViews is not sorted yet in the drop phase
	var viewStatistics []*ir.Statistic
	for _, vd := range views {
		if !preDroppedViews[vd.Old.Schema+"."+vd.Old.Name] {
			viewStatistics = append(viewStatistics, vd.DroppedStatistics...)
		}
	}
	slices.SortFunc(viewStatistics, func(a, b *ir.Statistic) int {
		return strings.Compare(statisticPath(a), statisticPath(b))
	})
	generateDropStatisticsSQL(viewStatistics, targetSchema, collector, DiffTypeMaterializedViewStatistics)
}

func generateModifyStatisticsSQL(diffs []*statisticDiff, targetSchema string, collector *diffCollector, statisticsType, commentType DiffType) {
	for _, statisticDiff := range diffs {
		statistic := statisticDiff.New
		if target := statisticsTarget(statistic); target != statisticsTarget(statisticDiff.Old) {
			name := qualifyEntityNameMode(statistic.Schema, statistic.Name, targetSchema, collector.qualifySchema)
			collector.collect(&diffContext{
				Type:                statisticsType,
				Operation:           DiffOperationAlter,
				Path:                statisticPath(statistic),
				Source:              statistic,
				CanRunInTransaction: true,
			}, fmt.Sprintf("ALTER STATISTICS %s SET STATISTICS %d;", name, target))
		}
		if statistic.Comment != statisticDiff.Old.Comment {
			generateStatisticComment(statistic, targetSchema, DiffOperationAlter, collector, commentType)
		}
	}
}

func generateStatisticComment(statistic *ir.Statistic, targetSchema string, operation DiffOperation, collector *diffCollector, commentType DiffType) {
	name := qualifyEntityNameMode(statistic.Schema, statistic.Name, targetSchema, collector.qualifySchema)
	comment := "NULL"
	if statistic.Comment != "" {
		comment = quoteString(statistic.Comment)
	}
	collector.collect(&diffContext{
		Type:                commentType,
		Operation:           operation,
		Path:                statisticPath(statistic),
		Source:              statistic,
		CanRunInTransaction: true,
	}, fmt.Sprintf("COMMENT ON STATISTICS %s IS %s;", name, comment))
}

func statisticPath(statistic *ir.Statistic) string {
	return fmt.Sprintf("%s.%s.%s", statistic.Schema, statistic.Table, statistic.Name)
}
