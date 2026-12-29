package plan

import (
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/ir"
)

// Reject implicit writes to referencing rows, including rows outside [data].
// Check both states so adding or removing a constraint in this plan cannot
// bypass the check. The answer must not depend on today's referencing rows.
func rejectForeignKeyActions(changes []diff.DataChange, current, desired *ir.IR, schema string) error {
	currentSchema, inDatabase := current.GetSchema(schema)
	desiredSchema, inFiles := desired.GetSchema(schema)
	for _, change := range changes {
		var currentKeys, desiredKeys []*ir.IncomingForeignKey
		if inDatabase {
			if table, ok := currentSchema.GetTable(change.Table); ok {
				currentKeys = table.IncomingForeignKeys
			}
		}
		if inFiles {
			desiredKeys = desiredSchema.ForeignKeysTo(change.Table)
		}
		events := rowEvents(change)

		for _, key := range currentKeys {
			for _, event := range events {
				action := event.action(key)
				if action == "" {
					continue
				}
				// The action that the same foreign key has in the schema
				// files for this event, if it has one there.
				desiredAction := ""
				if twin := sameForeignKey(desiredKeys, key); twin != nil {
					desiredAction = event.action(twin)
				}
				place := foreignKeyElsewhere
				switch {
				case desiredAction != "":
					place = foreignKeyInBoth
					if desiredAction != action {
						action = fmt.Sprintf("%s (%s in the schema files)", action, desiredAction)
					}
				case key.Schema == schema && hasManagedTable(currentSchema, key.Table):
					// The referencing table is one that the plan manages, so
					// the plan is what takes the action away: it drops the
					// foreign key or its table, or changes the action.
					place = foreignKeyInDatabase
				}
				return foreignKeyActionError(change.Table, event, key, action, place, schema)
			}
		}
		// No foreign key of the database has an action that these row changes
		// set off, so one of the schema files that does is new, or new with
		// this action.
		for _, key := range desiredKeys {
			for _, event := range events {
				if action := event.action(key); action != "" {
					return foreignKeyActionError(change.Table, event, key, action, foreignKeyInFiles, schema)
				}
			}
		}
	}
	return nil
}

func hasManagedTable(dbSchema *ir.Schema, name string) bool {
	table, ok := dbSchema.GetTable(name)
	return ok && !table.IsExternal
}

// sameForeignKey returns the key with the name and the referencing table of
// the given one, or nil.
func sameForeignKey(keys []*ir.IncomingForeignKey, key *ir.IncomingForeignKey) *ir.IncomingForeignKey {
	for _, other := range keys {
		if other.Name == key.Name && other.Schema == key.Schema && other.Table == key.Table {
			return other
		}
	}
	return nil
}

// ForeignKeyAction returns the first action of key that change would fire,
// or "" if it would change no referencing rows. Apply uses the same rule as
// plan on the foreign keys it reads under lock.
func ForeignKeyAction(change diff.DataChange, key *ir.IncomingForeignKey) string {
	for _, event := range rowEvents(change) {
		if action := event.action(key); action != "" {
			return action
		}
	}
	return ""
}

// rowEvent is what a row change does to a table that a foreign key to the
// table can react to: a row is deleted (column is empty), or a column of a
// row is updated.
type rowEvent struct {
	column string
}

// rowEvents returns the events of the row changes of one table, the delete
// first and then the updated columns in order.
func rowEvents(change diff.DataChange) []rowEvent {
	var events []rowEvent
	if change.Deletes {
		events = append(events, rowEvent{})
	}
	for _, column := range change.UpdatedColumns {
		events = append(events, rowEvent{column: column})
	}
	return events
}

// action returns the action of the foreign key that the event sets off, as
// it is written in a CREATE TABLE (ON DELETE CASCADE), or "" when the event
// sets off none that changes rows.
func (e rowEvent) action(key *ir.IncomingForeignKey) string {
	switch {
	case e.column == "" && ir.ChangesRows(key.DeleteRule):
		return "ON DELETE " + key.DeleteRule
	case e.column != "" && ir.ChangesRows(key.UpdateRule) && slices.Contains(key.ReferencedColumns, e.column):
		return "ON UPDATE " + key.UpdateRule
	}
	return ""
}

// foreignKeyPlace says which state has a foreign key with the action that a
// row change sets off, which decides the way out of the error.
type foreignKeyPlace int

const (
	// Both states have it.
	foreignKeyInBoth foreignKeyPlace = iota
	// Only the database has it, and the plan is what takes it away.
	foreignKeyInDatabase
	// Only the database has it, on a table of another schema or one that
	// [ignore] leaves out: the schema files never show it.
	foreignKeyElsewhere
	// Only the schema files have it: the plan adds it.
	foreignKeyInFiles
)

// foreignKeyActionError returns the error for a foreign key whose action a
// row change of its referenced table sets off. The referencing table is named
// with its schema when that is not the managed one.
func foreignKeyActionError(table string, event rowEvent, key *ir.IncomingForeignKey, action string, place foreignKeyPlace, schema string) error {
	referencing := fmt.Sprintf("%q", key.Table)
	if key.Schema != schema {
		referencing = fmt.Sprintf("%q.%q", key.Schema, key.Table)
	}
	changesRows := fmt.Sprintf("PostgreSQL would then change rows of %s that no statement of the plan names", referencing)
	const byHand = "make this row change in the database by hand: the next plan then has nothing left to do for it"

	var where, wayOut string
	switch place {
	case foreignKeyInBoth:
		wayOut = changesRows + ". Change the action of the foreign key to NO ACTION or RESTRICT in a plan of its own, before this row change, or " + byHand
	case foreignKeyInDatabase:
		where = "in the database "
		wayOut = fmt.Sprintf("The schema files drop that foreign key or change its action, but a row change is planned only once the database has no such action. Make the foreign key change in a plan of its own first, with table %q left out of [data] tables, and list the table afterwards", table)
	case foreignKeyElsewhere:
		where = "in the database "
		wayOut = changesRows + ". Change the action of the foreign key to NO ACTION or RESTRICT, or " + byHand
	case foreignKeyInFiles:
		where = "in the schema files "
		wayOut = "The plan adds that foreign key, or gives it that action, before it changes rows, and " + changesRows + ". Leave the foreign key as the database has it for now (out of the schema files, if it is new), apply this row change, and add the foreign key or the action in the next plan"
	}

	did, referenced := "deletes rows", "the table"
	if event.column != "" {
		did, referenced = fmt.Sprintf("updates column %q", event.column), "the column"
	}
	return fmt.Errorf("table %q: the plan %s, and %sforeign key %q of table %s references %s with %s. %s",
		table, did, where, key.Name, referencing, referenced, action, wayOut)
}
