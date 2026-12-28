package apply

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/ir/queries"
)

// executeDataGroup runs the schema steps, checks and row steps in one
// transaction. Read committed gives the checks a fresh snapshot after the
// locks are granted, even if earlier DDL took a snapshot before the wait.
func executeDataGroup(ctx context.Context, conn *sql.Conn, steps []plan.Step, firstRow int, guards []plan.DataGuard) error {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin transaction for row changes: %w", err)
	}
	defer tx.Rollback()

	if firstRow > 0 {
		sqlText := strings.Join(stepStatements(steps[:firstRow]), ";\n")
		if _, err := util.ExecContextWithLogging(ctx, tx, sqlText, "execute schema changes before row checks"); err != nil {
			return fmt.Errorf("execute schema changes before row checks: %w", err)
		}
	}
	if err := checkDataGuards(ctx, tx, steps[firstRow].Row.Schema, guards); err != nil {
		return err
	}
	sqlText := strings.Join(stepStatements(steps[firstRow:]), ";\n")
	if _, err := util.ExecContextWithLogging(ctx, tx, sqlText, "execute row changes and remaining steps"); err != nil {
		return fmt.Errorf("execute row changes and remaining steps: %w", err)
	}
	return tx.Commit()
}

// checkDataGuards holds off writers and new incoming foreign keys or
// inheritance children until the last statement of the group commits.
func checkDataGuards(ctx context.Context, tx *sql.Tx, schema string, guards []plan.DataGuard) error {
	tables := make([]string, len(guards))
	locks := make([]string, len(guards))
	byTable := make(map[string]plan.DataGuard, len(guards))
	for i, guard := range guards {
		tables[i] = guard.Table
		// ONLY avoids touching an unexpected child before we reject it below.
		locks[i] = "ONLY " + ir.QuoteIdentifier(schema) + "." + ir.QuoteIdentifier(guard.Table)
		byTable[guard.Table] = guard
	}
	lockSQL := "LOCK TABLE " + strings.Join(locks, ", ") + " IN SHARE ROW EXCLUSIVE MODE"
	if _, err := util.ExecContextWithLogging(ctx, tx, lockSQL, "lock [data] tables"); err != nil {
		return fmt.Errorf("lock [data] tables: %w", err)
	}
	if _, err := util.ExecContextWithLogging(ctx, tx, ir.DataWriteSettings, "set row input and output settings"); err != nil {
		return fmt.Errorf("set row input and output settings: %w", err)
	}

	const changed = "database changed since the plan was made; run plan again: "
	states, err := queries.New(tx).GetDataTableState(ctx, queries.GetDataTableStateParams{TableSchema: schema, TableNames: tables})
	if err != nil {
		return fmt.Errorf("check [data] tables: %w", err)
	}
	if len(states) != len(guards) {
		return fmt.Errorf(changed + "could not find every [data] table")
	}
	for _, state := range states {
		if state.Kind != "r" || state.Relispartition {
			return fmt.Errorf(changed+"table %q is a partition or is no longer an ordinary table", state.TableName)
		}
		if state.HasChildren {
			return fmt.Errorf(changed+"table %q has an INHERITS child", state.TableName)
		}
		// A generated column can be added after approval. Include it even
		// though the saved plan could not have named it.
		guard := byTable[state.TableName]
		if len(guard.UpdatedColumns) > 0 && len(state.GeneratedColumns) > 0 {
			guard.UpdatedColumns = slices.Concat(guard.UpdatedColumns, state.GeneratedColumns)
			byTable[state.TableName] = guard
		}
	}
	for _, guard := range guards {
		digest, err := ir.ReadRowDigest(ctx, tx, schema, guard.Table, guard.Columns, guard.KeyCount)
		if err != nil {
			return fmt.Errorf("recheck rows of table %q: %w", guard.Table, err)
		}
		if digest != guard.Digest {
			return fmt.Errorf(changed+"rows of table %q differ", guard.Table)
		}
	}
	keys, err := ir.IncomingForeignKeys(ctx, tx, schema, tables)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if action := planCmd.ForeignKeyAction(byTable[key.ReferencedTable], key); action != "" {
			return fmt.Errorf(changed+"a row change on table %q would trigger %s on foreign key %q of table %s.%s",
				key.ReferencedTable, action, key.Name, ir.QuoteIdentifier(key.Schema), ir.QuoteIdentifier(key.Table))
		}
	}
	return nil
}
