package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/version"
)

// DataGuard persists the diff's checks, including changes to generated
// columns that cannot be inferred from an UPDATE's SET clause.
type DataGuard = diff.DataChange

// FormatVersion keeps schema-only plans compatible. Older executors must
// reject a row plan rather than silently ignore its guards.
func (p *Plan) FormatVersion() string {
	if len(p.DataGuards) > 0 {
		return version.DataPlanFormat
	}
	return version.PlanFormat()
}

// ValidateDataGuards checks the saved metadata before any group can run.
// Loading a file checks consistency across steps. Apply also supplies the
// target schema, including for a plan passed directly to ApplyMigration.
func (p *Plan) ValidateDataGuards(schema string) error {
	guards := make(map[string]DataGuard, len(p.DataGuards))
	for _, g := range p.DataGuards {
		digest, err := hex.DecodeString(g.Digest)
		if err != nil || len(digest) != sha256.Size || g.KeyCount < 1 || g.KeyCount > len(g.Columns) || g.Table == "" {
			return fmt.Errorf("invalid row guard for table %q; generate the plan again", g.Table)
		}
		if _, ok := guards[g.Table]; ok {
			return fmt.Errorf("duplicate row guard for table %q", g.Table)
		}
		guards[g.Table] = g
	}
	seen := make(map[string]bool)
	rowGroup := -1
	for i, group := range p.Groups {
		for j, step := range group.Steps {
			if err := checkRowDetails(step); err != nil {
				return fmt.Errorf("step %d of group %d (%q) %w; generate the plan again with this version of pgschema", j+1, i+1, step.Path, err)
			}
			if step.Row == nil {
				continue
			}
			if rowGroup < 0 {
				rowGroup = i
			}
			if rowGroup != i {
				return fmt.Errorf("all row changes must run in one transaction; generate the plan again")
			}
			if schema == "" {
				schema = step.Row.Schema
			}
			if schema == "" || step.Row.Schema != schema {
				return fmt.Errorf("row change for table %q has schema %q, expected %q", step.Row.Table, step.Row.Schema, schema)
			}
			guard, ok := guards[step.Row.Table]
			if !ok || !guardCoversStep(guard, step) {
				return fmt.Errorf("missing or incomplete row guard for table %q; generate the plan again", step.Row.Table)
			}
			seen[guard.Table] = true
		}
	}
	if len(seen) != len(guards) {
		return fmt.Errorf("row guard without a matching row change")
	}
	if rowGroup >= 0 {
		if p.Version != p.FormatVersion() {
			return fmt.Errorf("unsupported plan format version %q for row changes; generate the plan again", p.Version)
		}
		for _, step := range p.Groups[rowGroup].Steps {
			if step.Directive != nil {
				return fmt.Errorf("a directive cannot run in the transaction that changes rows")
			}
		}
	}
	return nil
}

func guardCoversStep(g DataGuard, step Step) bool {
	switch step.Operation {
	case "drop":
		return g.Deletes
	case "alter":
		if len(step.Row.Changes) == 0 {
			return false
		}
		for _, column := range step.Row.Changes {
			if !slices.Contains(g.UpdatedColumns, column.Column) {
				return false
			}
		}
	}
	return true
}
