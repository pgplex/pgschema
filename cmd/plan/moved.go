package plan

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
)

// A move changes an identifier, never its schema or containing relation.
// parent is the name of the relation when the RENAME will run.
type move struct {
	kind, parent, from, to string
	typ                    diff.DiffType
}

var moveTypes = map[string]diff.DiffType{
	"table": diff.DiffTypeTable, "view": diff.DiffTypeView,
	"materialized_view": diff.DiffTypeMaterializedView, "sequence": diff.DiffTypeSequence,
	"type": diff.DiffTypeType, "domain": diff.DiffTypeDomain, "index": diff.DiffTypeTableIndex,
	"column": diff.DiffTypeTableColumn, "constraint": diff.DiffTypeTableConstraint,
	"trigger": diff.DiffTypeTableTrigger, "policy": diff.DiffTypeTablePolicy,
}

func (m move) sql(schema string, reverse bool) string {
	q := ir.QuoteIdentifier
	qualify := func(name string) string { return q(schema) + "." + q(name) }
	from, to := m.from, m.to
	if reverse {
		from, to = to, from
	}
	kind := strings.ToUpper(strings.ReplaceAll(m.kind, "_", " "))
	switch m.kind {
	case "column", "constraint":
		return fmt.Sprintf("ALTER TABLE %s RENAME %s %s TO %s;", qualify(m.parent), kind, q(from), q(to))
	case "trigger", "policy":
		return fmt.Sprintf("ALTER %s %s ON %s RENAME TO %s;", kind, q(from), qualify(m.parent), q(to))
	default:
		return fmt.Sprintf("ALTER %s %s RENAME TO %s;", kind, qualify(from), q(to))
	}
}

type movePlan struct {
	declarations []postgres.Move
	pending      []move
	missing      bool
}

func (p *movePlan) steps(schema string, current, desired *ir.IR, changes []diff.Diff) ([]diff.Diff, error) {
	if len(p.pending) == 0 && !p.missing {
		return nil, nil
	}
	// No fallback to destructive changes for a misspelled source or a
	// replacement disguised as a rename. This also catches auto-named keys.
	for _, d := range changes {
		if d.Operation == diff.DiffOperationDrop || d.Operation == diff.DiffOperationRecreate {
			return nil, fmt.Errorf("pgschema:moved: plan would drop or recreate %s %s; check the move names, declare dependent renames explicitly or split the changes", d.Type, d.Path)
		}
	}
	oldSchema, _ := current.GetSchema(schema)
	newSchema, _ := desired.GetSchema(schema)
	var result []diff.Diff
	for _, m := range p.pending {
		path := diff.Path(schema, m.from)
		if m.parent != "" {
			path = diff.Path(schema, m.parent, m.from)
		}
		if !m.managed(oldSchema) || !m.managed(newSchema) {
			return nil, fmt.Errorf("pgschema:moved: %s %s must be visible and managed in both schemas", m.kind, path)
		}
		for _, d := range changes {
			if d.Type == m.typ && d.Path == path {
				return nil, fmt.Errorf("pgschema:moved: cannot redefine and rename %s %s in one plan; keep dependent names stable or split the changes", m.kind, path)
			}
		}
		result = append(result, diff.Diff{
			Type: m.typ, Operation: diff.DiffOperationAlter, Path: path, RenameTo: m.to,
			Statements: []diff.SQLStatement{{SQL: m.sql(schema, false), CanRunInTransaction: true}},
		})
	}
	return result, nil
}

// Recheck the two inspected states. Catalog visibility alone does not mean
// pgschema manages an object (for example, a sequence owned by an ignored table).
func (m move) managed(s *ir.Schema) bool {
	if s == nil {
		return false
	}
	t, v := s.Tables[m.parent], s.Views[m.parent]
	switch m.kind {
	case "table":
		return s.Tables[m.from] != nil
	case "view", "materialized_view":
		return s.Views[m.from] != nil
	case "type", "domain":
		return s.Types[m.from] != nil
	case "sequence":
		return s.Sequences[m.from] != nil
	case "index":
		return t != nil && t.Indexes[m.from] != nil || v != nil && v.Indexes[m.from] != nil
	case "constraint":
		return t != nil && t.Constraints[m.from] != nil
	case "trigger":
		return t != nil && t.Triggers[m.from] != nil || v != nil && v.Triggers[m.from] != nil
	case "policy":
		return t != nil && t.Policies[m.from] != nil
	case "column":
		return t != nil && slices.ContainsFunc(t.Columns, func(c *ir.Column) bool { return c.Name == m.from })
	}
	return false
}

// Rewind the desired names only in the disposable plan schema. PostgreSQL
// rewrites dependent views, defaults, foreign keys and expressions by OID.
// Diff in the target's original names, then emit the forward renames last.
// Neither the live catalog nor the source fingerprint is modified by plan.
func (p *movePlan) prepare(ctx context.Context, cfg *PlanConfig, project *util.Config, inspection *util.ConnectionConfig, temp string) error {
	if !strings.HasPrefix(temp, "pgschema_tmp_") || temp == cfg.Schema {
		return fmt.Errorf("pgschema:moved requires an isolated temporary plan schema")
	}
	target := cfg.TargetConfig()
	live, err := util.Connect(&target)
	if err != nil {
		return err
	}
	defer live.Close()
	scratch, err := util.Connect(inspection)
	if err != nil {
		return err
	}
	defer scratch.Close()
	var names []string
	for _, d := range p.declarations {
		names = append(names, d.From...)
		names = append(names, d.To...)
	}
	current, err := readMoveCatalog(ctx, live, cfg.Schema, names)
	if err != nil {
		return err
	}
	desired, err := readMoveCatalog(ctx, scratch, temp, names)
	if err != nil {
		return err
	}
	if err := p.resolve(cfg.Schema, project, current, desired); err != nil {
		return fmt.Errorf("pgschema:moved: %w", err)
	}
	if len(p.pending) == 0 {
		return nil
	}

	tx, err := scratch.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range slices.Backward(p.pending) {
		if _, err := tx.ExecContext(ctx, m.sql(temp, true)); err != nil {
			return fmt.Errorf("pgschema:moved: cannot verify %s %q -> %q: %w", m.kind, m.from, m.to, err)
		}
	}
	return tx.Commit()
}

type relationNames struct{ current, desired string }

// Members can be written with either the old or final relation name.
// Resolve both sides to the final parent before checking for forks and cycles.
func moveEndpoint(kind, schema string, path []string, parent string, parents map[string]relationNames) (moveKey, error) {
	if isMember(kind) {
		if len(path) == 3 && path[0] == schema {
			path = path[1:]
		}
		if len(path) == 2 {
			parent = path[0]
			if names, ok := parents[parent]; ok {
				parent = names.desired
			}
			path = path[1:]
		}
		if parent == "" {
			return moveKey{}, fmt.Errorf("qualify %s with its parent relation", kind)
		}
	} else if len(path) == 2 && path[0] == schema {
		path = path[1:]
	}
	if len(path) != 1 {
		return moveKey{}, fmt.Errorf("invalid %s path, use names in schema %q", kind, schema)
	}
	return moveKey{kind, parent, path[0]}, nil
}

func (p *movePlan) resolve(schema string, project *util.Config, current, desired moveCatalog) error {
	if project.Ignore.ShouldIgnoreSchema(schema) || schema == "information_schema" || strings.HasPrefix(schema, "pg_") {
		return fmt.Errorf("cannot rename in ignored or system schema %q", schema)
	}
	// Resolve relation chains before their indexes and members even if
	// directives in included files were encountered in the opposite order.
	parents := map[string]relationNames{}
	for _, members := range []bool{false, true} {
		next := map[moveKey]moveKey{}
		incoming := map[moveKey]bool{}
		var keys []moveKey
		for _, d := range p.declarations {
			if _, ok := moveTypes[d.Kind]; !ok {
				return fmt.Errorf("unsupported object kind %q", d.Kind)
			}
			if (isMember(d.Kind) || d.Kind == "index") != members {
				continue
			}
			a, err := moveEndpoint(d.Kind, schema, d.From, "", parents)
			if err != nil {
				return err
			}
			b, err := moveEndpoint(d.Kind, schema, d.To, a.parent, parents)
			if err != nil {
				return err
			}
			if a.parent != b.parent {
				return fmt.Errorf("cannot move %s between relations", d.Kind)
			}
			if _, exists := next[a]; exists || incoming[b] || a == b {
				return fmt.Errorf("ambiguous %s move %q -> %q", d.Kind, a.name, b.name)
			}
			next[a] = b
			incoming[b] = true
			keys = append(keys, a)
		}
		for _, k := range keys {
			if incoming[k] {
				continue
			}
			chain := []string{k.name}
			for at := k; next[at].name != ""; {
				to := next[at]
				delete(next, at)
				chain = append(chain, to.name)
				at = to
			}
			m, err := resolveChain(k, chain, current, desired, project, parents)
			if err != nil {
				return err
			}
			if m.kind == "table" || m.kind == "view" || m.kind == "materialized_view" {
				for _, name := range chain {
					parents[name] = relationNames{m.from, m.to}
				}
			}
			if m.from == "" {
				p.missing = true
				continue
			}
			if m.from != m.to {
				p.pending = append(p.pending, m)
			}
		}
		if len(next) > 0 {
			return fmt.Errorf("cycle in rename directives")
		}
	}
	// Members use the old parent name. Reverse this order on the plan server.
	slices.Reverse(p.pending)
	return nil
}

// Each chain has exactly one desired endpoint and at most one live name.
// A fresh database has none. An upgraded database may be at any point on
// the chain, including its end.
func resolveChain(k moveKey, chain []string, current, desired moveCatalog, project *util.Config, parents map[string]relationNames) (move, error) {
	kind := k.kind
	parent, ok := parents[k.parent]
	if !ok {
		parent = relationNames{k.parent, k.parent}
	}
	m := move{kind: kind, typ: moveTypes[kind], parent: parent.current, to: chain[len(chain)-1]}
	dst := desired[keyFor(kind, parent.desired, m.to)]
	check := func(obj moveObject, name string, cat moveCatalog) error {
		if obj.kind != kind {
			return fmt.Errorf("expected %s %q, found %s", kind, name, obj.kind)
		}
		if obj.extension {
			return fmt.Errorf("%s %q belongs to an extension", kind, name)
		}
		if obj.unsafe {
			return fmt.Errorf("unsafe %s %q: %s", kind, name, obj.reason())
		}
		if obj.parent != "" {
			rel := cat[moveKey{name: obj.parent}]
			if rel.unsafe || rel.extension || rel.kind != "table" && rel.kind != "view" && rel.kind != "materialized_view" {
				return fmt.Errorf("unsafe parent %q for %s %q", obj.parent, kind, name)
			}
			if ignoredMove(project.Ignore, rel.kind, obj.parent) {
				return fmt.Errorf("ignored parent %q", obj.parent)
			}
			if project.Data.IsDataTable(obj.parent) {
				return fmt.Errorf("cannot rename members of managed data table %q", obj.parent)
			}
			if kind == "column" && rel.kind != "table" {
				return fmt.Errorf("column moves require an ordinary table")
			}
			if kind == "trigger" && rel.kind == "view" {
				m.typ = diff.DiffTypeViewTrigger
			}
			if kind == "index" && rel.kind == "materialized_view" {
				m.typ = diff.DiffTypeMaterializedViewIndex
			}
		}
		return nil
	}
	var src moveObject
	for _, name := range chain {
		if ignoredMove(project.Ignore, kind, name) || dst.backing && project.Ignore.ShouldIgnoreIndex(name) {
			return m, fmt.Errorf("%s %q is ignored by pgschema.toml", kind, name)
		}
		if kind == "table" && project.Data.IsDataTable(name) {
			return m, fmt.Errorf("cannot rename managed data table %q", name)
		}
		if obj, ok := current[keyFor(kind, parent.current, name)]; ok {
			if err := check(obj, name, current); err != nil {
				return m, err
			}
			if m.from != "" {
				return m, fmt.Errorf("both %s %q and %q exist on the target", kind, m.from, name)
			}
			m.from, src = name, obj
		}
		if _, ok := desired[keyFor(kind, parent.desired, name)]; ok && name != m.to {
			return m, fmt.Errorf("old %s %q is still declared", kind, name)
		}
	}
	if dst.kind == "" {
		return m, fmt.Errorf("desired %s %q does not exist", kind, m.to)
	}
	if err := check(dst, m.to, desired); err != nil {
		return m, err
	}
	if m.from == "" {
		return m, nil
	}
	if src.detail != dst.detail {
		return m, fmt.Errorf("incompatible %s %q -> %q", kind, m.from, m.to)
	}
	if kind == "index" {
		m.parent = src.parent
		newParent := src.parent
		if names, ok := parents[src.parent]; ok {
			newParent = names.desired
		}
		if newParent != dst.parent {
			return m, fmt.Errorf("cannot move index %q between relations", m.from)
		}
	}
	if src.backing && m.from != m.to {
		if _, exists := current[moveKey{name: m.to}]; exists {
			return m, fmt.Errorf("constraint index destination %q is occupied", m.to)
		}
	}
	return m, nil
}

func ignoredMove(ignore *ir.IgnoreConfig, kind, name string) bool {
	switch kind {
	case "table":
		return ignore.ShouldIgnoreTable(name)
	case "view", "materialized_view":
		return ignore.ShouldIgnoreView(name)
	case "sequence":
		return ignore.ShouldIgnoreSequence(name)
	case "type", "domain":
		return ignore.ShouldIgnoreType(name)
	case "index":
		return ignore.ShouldIgnoreIndex(name)
	case "trigger":
		return ignore.ShouldIgnoreTrigger(name)
	case "constraint":
		return ignore.ShouldIgnoreConstraint(name)
	}
	return false
}
