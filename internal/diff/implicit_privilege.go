package diff

import (
	"slices"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// Objects don't record which role created them. A later OWNER TO doesn't
// replace the grants the creator's database-wide defaults gave them.
//
// For a grant, access is the level the desired default gives. It explains a
// grant on an object at that level or below: the object may date from when
// the default gave less.
type implicitPrivilege struct {
	owner, kind, grantee, privilege string
	access                          ir.DefaultAccess
}

type implicitPrivileges map[implicitPrivilege]bool

// optionWithdrawn marks a default that gives the grant option on the target
// and gives only the privilege in the desired state.
const optionWithdrawn ir.DefaultAccess = -1

func globalObjectPrivileges(current, desired *ir.Database, schema *ir.Schema) implicitPrivileges {
	if desired == nil || desired.DefaultPrivileges == nil {
		return nil
	}
	// The defaults the target grants today, with or without grant option.
	granted := make(map[ir.GlobalDefaultKey]ir.DefaultAccess)
	if current != nil && current.DefaultPrivileges != nil {
		for _, c := range current.DefaultPrivileges.Changes {
			if c.Access != ir.DefaultNone {
				granted[c.GlobalDefaultKey] = c.Access
			}
		}
	}
	implicit := make(implicitPrivileges)
	restricted := make(map[string]bool)
	for _, c := range desired.DefaultPrivileges.Changes {
		// Only an existing default can explain a grant on the target. One
		// that differs only in its grant option still does: changing the
		// option must not take the privilege from existing objects.
		// For PUBLIC revokes, avoid restoring access even on the first
		// plan that declares the restrictive default.
		was := granted[c.GlobalDefaultKey]
		if c.Grantee == c.Creator || (c.Access != ir.DefaultNone && was == ir.DefaultNone) {
			continue
		}
		owner := c.Creator
		// A declared PUBLIC restriction also covers ownership changes.
		_, managed := desired.DefaultPrivileges.Creators[c.Creator]
		if c.Access == ir.DefaultNone && managed {
			owner = ""
		}
		key := implicitPrivilege{owner, c.ObjectType, c.GranteeName(), c.Privilege, c.Access}
		implicit[key] = true
		if c.Access == ir.DefaultGrant && was == ir.DefaultGrantOption {
			key.access = optionWithdrawn
			implicit[key] = true
		}
		if c.Access == ir.DefaultNone && c.Grantee == "" {
			restricted[c.ObjectType] = true
		}
	}
	// Older versions transferred objects after creation. PostgreSQL
	// doesn't retain the creator, so preserve a matching restriction on
	// other roles' objects even if the schema changes hands again.
	if schema != nil && len(restricted) > 0 {
		for _, r := range schema.RevokedDefaultPrivileges {
			kind := defaultObjectKind(r.ObjectType)
			if r.OtherOwner && restricted[kind] && len(r.Privileges) == 1 {
				implicit[implicitPrivilege{r.Owner, kind, "PUBLIC", r.Privileges[0], ir.DefaultNone}] = true
			}
		}
	}
	return implicit
}

func defaultObjectKind(kind ir.PrivilegeObjectType) string {
	switch kind {
	case ir.PrivilegeObjectTypeView:
		return "TABLES"
	case ir.PrivilegeObjectTypeProcedure, ir.PrivilegeObjectTypeAggregate:
		return "FUNCTIONS"
	}
	return string(kind) + "S"
}

// The plan database doesn't run global defaults. Leave matching grants alone,
// but still compare every privilege the schema explicitly grants, including
// changes of grant option. A single ACL can contain both kinds of grants.
func (implicit implicitPrivileges) excludeGrants(old map[string]*ir.Privilege, desired map[string][]*ir.Privilege, database *ir.Database, schemaDefaults []*ir.DefaultPrivilege, diff *ddlDiff) {
	// An explicit REVOKE GRANT OPTION FOR can apply to an existing
	// grant even on the first plan that introduces a global default.
	if database == nil || database.DefaultPrivileges == nil ||
		(len(implicit) == 0 && len(database.DefaultPrivileges.Exceptions) == 0) {
		return
	}
	for key, p := range old {
		kept := p.Privileges[:0:0]
		for _, priv := range p.Privileges {
			key := implicitPrivilege{p.Owner, defaultObjectKind(p.ObjectType), p.Grantee, priv, ir.DefaultGrantOption}
			explicit := slices.ContainsFunc(desired[p.GetObjectKey()], func(d *ir.Privilege) bool { return slices.Contains(d.Privileges, priv) })
			if !explicit {
				if i := slices.IndexFunc(database.DefaultPrivileges.Exceptions, func(e *ir.Privilege) bool {
					return p.GetObjectKey() == e.GetObjectKey() && slices.Contains(e.Privileges, priv)
				}); i >= 0 {
					if database.DefaultPrivileges.Exceptions[i].WithGrantOption {
						if p.WithGrantOption {
							diff.revokeGrantOption(p, priv)
						}
						continue
					}
					explicit = true
				}
			}
			if explicit {
				kept = append(kept, priv)
				continue
			}
			if implicit[key] {
				continue
			}
			key.access = ir.DefaultGrant
			if !implicit[key] {
				kept = append(kept, priv)
				continue
			}
			if !p.WithGrantOption {
				continue
			}
			// The default gives the privilege without the option. Take
			// only the option back, and only when the default itself
			// loses it and no schema-level default still gives it.
			key.access = optionWithdrawn
			one := *p
			one.Privileges = []string{priv}
			if !implicit[key] || isPrivilegeCoveredByDefaultPrivileges(&one, schemaDefaults) {
				kept = append(kept, priv)
			} else {
				diff.revokeGrantOption(p, priv)
			}
		}
		if len(kept) == 0 {
			delete(old, key)
		} else if len(kept) != len(p.Privileges) {
			explicit := *p
			explicit.Privileges = kept
			old[key] = &explicit
		}
	}
}

func (implicit implicitPrivileges) revokesPublic(r *ir.RevokedDefaultPrivilege) bool {
	if len(r.Privileges) != 1 {
		return false
	}
	key := implicitPrivilege{r.Owner, defaultObjectKind(r.ObjectType), "PUBLIC", r.Privileges[0], ir.DefaultNone}
	if implicit[key] {
		return true
	}
	key.owner = ""
	return implicit[key]
}

// An explicit exception has to take effect even when its object is created
// in this plan. On existing objects compare the actual ACL as usual.
func (d *ddlDiff) globalExceptions(database *ir.Database, desired map[string][]*ir.Privilege, oldPublic, newPublic map[string]*ir.RevokedDefaultPrivilege, dump bool, recreated func(*ir.Privilege) bool) {
	if database == nil || database.DefaultPrivileges == nil {
		return
	}
	defaults := database.DefaultPrivileges
	if len(defaults.Changes) == 0 {
		return
	}
	// A dump may be applied by any creator. Make every exception explicit,
	// including missing grants, so restoring it via plan preserves the ACLs.
	created := make(map[string]bool)
	exceptions := slices.Clone(defaults.Exceptions)
	type grant struct{ kind, grantee, privilege string }
	access := make(map[grant]ir.DefaultAccess)
	for _, c := range defaults.Changes {
		if c.Creator == c.Grantee || defaults.Ignore.ShouldIgnorePrivilege(c.GranteeName()) {
			continue
		}
		key := grant{c.ObjectType, c.GranteeName(), c.Privilege}
		access[key] = max(access[key], c.Access)
	}
	add := func(kind ir.PrivilegeObjectType, name, owner string) {
		created[string(kind)+":"+name] = true
		for key, level := range access {
			if key.kind != defaultObjectKind(kind) || (!dump && level != ir.DefaultGrantOption) {
				continue
			}
			// The inspector omits owner grants. Their absence is not a
			// reason to revoke the owner's privileges on restore.
			if key.grantee == owner && key.grantee != "PUBLIC" {
				continue
			}
			p := &ir.Privilege{ObjectType: kind, ObjectName: name, Grantee: key.grantee, Privileges: []string{key.privilege}}
			// A plain GRANT cannot take away a grant option inherited at
			// creation time. Downgrade it before granting explicit access.
			if dump || slices.ContainsFunc(desired[p.GetObjectKey()], func(x *ir.Privilege) bool {
				return !x.WithGrantOption && slices.Contains(x.Privileges, key.privilege)
			}) {
				exceptions = append(exceptions, p)
			}
		}
	}
	for _, t := range d.addedTables {
		add(ir.PrivilegeObjectTypeTable, t.Name, t.Owner)
	}
	for _, v := range d.addedViews {
		add(ir.PrivilegeObjectTypeView, v.Name, v.Owner)
	}
	for _, seq := range d.addedSequences {
		add(ir.PrivilegeObjectTypeSequence, seq.Name, seq.Owner)
	}
	for _, t := range d.addedTypes {
		add(ir.PrivilegeObjectTypeType, t.Name, t.Owner)
	}
	for _, f := range d.addedFunctions {
		add(ir.PrivilegeObjectTypeFunction, functionPrivilegeObjectName(f), f.Owner)
	}
	for _, p := range d.addedProcedures {
		add(ir.PrivilegeObjectTypeProcedure, procedurePrivilegeObjectName(p), p.Owner)
	}
	// A privilege names an aggregate as the catalog renders it. Take that
	// name from a privilege on the aggregate wherever there is one.
	aggregateNames := make(map[string]string)
	noteAggregate := func(kind ir.PrivilegeObjectType, name string) {
		if kind == ir.PrivilegeObjectTypeAggregate {
			aggregateNames[privilegeRoutineKey(name)] = name
		}
	}
	for _, privileges := range desired {
		for _, p := range privileges {
			noteAggregate(p.ObjectType, p.ObjectName)
		}
	}
	for _, p := range defaults.Exceptions {
		noteAggregate(p.ObjectType, p.ObjectName)
	}
	for _, r := range newPublic {
		noteAggregate(r.ObjectType, r.ObjectName)
	}
	for _, a := range d.addedAggregates {
		name, ok := aggregateNames[aggregatePrivilegeKey(a)]
		if !ok {
			name = ir.QuoteIdentifier(a.Name) + "(" + a.ArgumentTypes + ")"
		}
		add(ir.PrivilegeObjectTypeAggregate, name, a.Owner)
	}
	slices.SortStableFunc(exceptions, func(a, b *ir.Privilege) int {
		if order := strings.Compare(a.GetObjectKey(), b.GetObjectKey()); order != 0 {
			return order
		}
		return slices.Compare(a.Privileges, b.Privileges)
	})
	seen := make(map[[2]string]bool)
	for _, p := range exceptions {
		isNew := created[string(p.ObjectType)+":"+p.ObjectName] || recreated(p)
		for _, priv := range p.Privileges {
			level, managed := access[grant{defaultObjectKind(p.ObjectType), p.Grantee, priv}]
			key := [2]string{p.GetObjectKey(), priv}
			if !managed || seen[key] {
				continue
			}
			seen[key] = true
			if level == ir.DefaultNone && p.Grantee == "PUBLIC" {
				object := string(p.ObjectType) + ":" + p.ObjectName
				if newPublic[object] == nil && (isNew || oldPublic[object] != nil) {
					d.addedPrivileges = append(d.addedPrivileges, p)
					delete(oldPublic, object) // Already restored by this explicit GRANT.
				}
				continue
			}
			if !isNew {
				continue
			}
			want := desired[p.GetObjectKey()]
			if i := slices.IndexFunc(want, func(x *ir.Privilege) bool { return slices.Contains(x.Privileges, priv) }); i >= 0 {
				if level == ir.DefaultGrantOption && !want[i].WithGrantOption {
					d.revokeGrantOption(p, priv)
				}
				continue
			}
			if p.WithGrantOption {
				d.revokeGrantOption(p, priv)
				continue
			}
			revoke := *p
			revoke.Privileges = []string{priv}
			if recreated(p) {
				d.revokesAfterRecreation = append(d.revokesAfterRecreation, &revoke)
			} else {
				d.revokedDefaultGrantsOnNewTables = append(d.revokedDefaultGrantsOnNewTables, &revoke)
			}
		}
	}
}

// REVOKE GRANT OPTION FOR must leave the underlying privilege intact.
func (d *ddlDiff) revokeGrantOption(p *ir.Privilege, privilege string) {
	old := *p
	old.Privileges = []string{privilege}
	old.WithGrantOption = true
	want := old
	want.WithGrantOption = false
	d.modifiedPrivileges = append(d.modifiedPrivileges, &privilegeDiff{Old: &old, New: &want})
}
