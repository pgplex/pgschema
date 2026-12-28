package apply

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/ir/queries"
)

// lockAndCheckRows runs after any preparatory DDL in the transaction that
// will write the rows. Keep that transaction open for the incoming foreign
// key checks and the writes. The returned guards include generated columns
// added since planning, which an UPDATE can change as well.
func lockAndCheckRows(ctx context.Context, tx *sql.Tx, schema string, guards []diff.DataChange) (map[string]diff.DataChange, error) {
	if len(guards) == 0 {
		return nil, fmt.Errorf("missing row guards")
	}
	byTable := make(map[string]diff.DataChange, len(guards))
	for _, guard := range guards {
		if _, exists := byTable[guard.Table]; exists {
			return nil, fmt.Errorf("duplicate row guard for table %q", guard.Table)
		}
		byTable[guard.Table] = guard
	}

	// At higher isolation levels a snapshot taken before waiting for the
	// lock could hide a writer that committed while we waited.
	var isolation string
	if err := tx.QueryRowContext(ctx, "SHOW transaction_isolation").Scan(&isolation); err != nil {
		return nil, fmt.Errorf("check isolation for row changes: %w", err)
	}
	if isolation != "read committed" {
		return nil, fmt.Errorf("row changes require a READ COMMITTED transaction, got %s", isolation)
	}

	// Lock all tables in a stable order before checking any rows. ONLY
	// avoids locking an unexpected inheritance child before rejecting it.
	tables := slices.Sorted(maps.Keys(byTable))
	locks := make([]string, len(tables))
	for i, table := range tables {
		locks[i] = "ONLY " + ir.QuoteIdentifier(schema) + "." + ir.QuoteIdentifier(table)
	}
	lockSQL := "LOCK TABLE " + strings.Join(locks, ", ") + " IN SHARE ROW EXCLUSIVE MODE"
	if _, err := util.ExecContextWithLogging(ctx, tx, lockSQL, "lock [data] tables"); err != nil {
		return nil, fmt.Errorf("lock [data] tables: %w", err)
	}
	if _, err := util.ExecContextWithLogging(ctx, tx, ir.DataWriteSettings, "set row input and output settings"); err != nil {
		return nil, fmt.Errorf("set row input and output settings: %w", err)
	}

	const changed = "database changed since the plan was made; run plan again: "
	states, err := queries.New(tx).GetDataTableState(ctx, queries.GetDataTableStateParams{TableSchema: schema, TableNames: tables})
	if err != nil {
		return nil, fmt.Errorf("check [data] tables: %w", err)
	}
	if len(states) != len(guards) {
		return nil, fmt.Errorf(changed + "could not find every [data] table")
	}
	for _, state := range states {
		if state.Kind != "r" || state.Relispartition {
			return nil, fmt.Errorf(changed+"table %q is a partition or is no longer an ordinary table", state.TableName)
		}
		if state.HasChildren {
			return nil, fmt.Errorf(changed+"table %q has an INHERITS child", state.TableName)
		}
		guard := byTable[state.TableName]
		if len(guard.UpdatedColumns) > 0 && len(state.GeneratedColumns) > 0 {
			columns := slices.Concat(guard.UpdatedColumns, state.GeneratedColumns)
			slices.Sort(columns)
			guard.UpdatedColumns = slices.Compact(columns)
			byTable[state.TableName] = guard
		}
	}
	for _, guard := range guards {
		digest, err := ir.ReadRowDigest(ctx, tx, schema, guard.Table, guard.Columns, guard.KeyCount)
		if err != nil {
			return nil, fmt.Errorf("recheck rows of table %q: %w", guard.Table, err)
		}
		if digest != guard.Digest {
			return nil, fmt.Errorf(changed+"rows of table %q differ", guard.Table)
		}
	}
	return byTable, nil
}
