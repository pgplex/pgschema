package apply

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/ir/queries"
)

const changedSincePlan = "database changed since the plan was made; run plan again: "

// executeDataGroup runs the schema steps, the checks and the row steps in one
// transaction. Read committed gives the checks a fresh snapshot after the
// locks are granted, even if earlier DDL took one before the wait.
func executeDataGroup(ctx context.Context, conn *sql.Conn, steps []plan.Step, firstRow int, guards []plan.DataGuard) error {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin transaction for row changes: %w", err)
	}
	defer tx.Rollback()

	if firstRow > 0 {
		sqlText := strings.Join(stepStatements(steps[:firstRow]), ";\n")
		if err := execLogged(ctx, tx, sqlText, "execute schema changes before row checks"); err != nil {
			return err
		}
	}
	schema := steps[firstRow].Row.Schema
	checked, err := lockAndCheckRows(ctx, tx, schema, guards)
	if err != nil {
		return err
	}
	if err := recheckForeignKeyActions(ctx, tx, schema, checked); err != nil {
		return err
	}
	sqlText := strings.Join(stepStatements(steps[firstRow:]), ";\n")
	if err := execLogged(ctx, tx, sqlText, "execute row changes and remaining steps"); err != nil {
		return err
	}
	return tx.Commit()
}

// recheckForeignKeyActions repeats the plan's foreign key check on the keys
// the database has now, including those of other schemas, which the
// fingerprint does not cover. The locks keep new ones out until commit.
func recheckForeignKeyActions(ctx context.Context, tx *sql.Tx, schema string, checked map[string]diff.DataChange) error {
	keys, err := ir.IncomingForeignKeys(ctx, tx, schema, slices.Sorted(maps.Keys(checked)))
	if err != nil {
		return err
	}
	for _, key := range keys {
		if action := planCmd.ForeignKeyAction(checked[key.ReferencedTable], key); action != "" {
			return fmt.Errorf(changedSincePlan+"a row change on table %q would trigger %s on foreign key %q of table %s.%s",
				key.ReferencedTable, action, key.Name, ir.QuoteIdentifier(key.Schema), ir.QuoteIdentifier(key.Table))
		}
	}
	return nil
}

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
	if err := execLogged(ctx, tx, lockSQL, "lock [data] tables"); err != nil {
		return nil, err
	}
	if err := execLogged(ctx, tx, ir.DataWriteSettings, "set row input and output settings"); err != nil {
		return nil, err
	}

	states, err := queries.New(tx).GetDataTableState(ctx, queries.GetDataTableStateParams{TableSchema: schema, TableNames: tables})
	if err != nil {
		return nil, fmt.Errorf("check [data] tables: %w", err)
	}
	if len(states) != len(guards) {
		return nil, fmt.Errorf(changedSincePlan + "could not find every [data] table")
	}
	for _, state := range states {
		if state.Kind != "r" || state.Relispartition {
			return nil, fmt.Errorf(changedSincePlan+"table %q is a partition or is no longer an ordinary table", state.TableName)
		}
		if state.HasChildren {
			return nil, fmt.Errorf(changedSincePlan+"table %q has an INHERITS child", state.TableName)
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
			return nil, fmt.Errorf(changedSincePlan+"rows of table %q differ", guard.Table)
		}
	}
	return byTable, nil
}

// execLogged runs sql in the transaction and names what failed in the error.
func execLogged(ctx context.Context, tx *sql.Tx, sqlText, what string) error {
	if _, err := util.ExecContextWithLogging(ctx, tx, sqlText, what); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}
