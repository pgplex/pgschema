package ir

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// GlobalDefaultRule is one ALTER DEFAULT PRIVILEGES without IN SCHEMA.
// An empty grantee represents PUBLIC. Rules are evaluated in file order.
type GlobalDefaultRule struct {
	Creators, Grantees, Privileges []string
	ObjectType                     string
	Revoke, GrantOption            bool
}

// GlobalDefaults records deviations from PostgreSQL's built-in defaults.
// Creator existence and the selected scope are both part of the fingerprint.
type GlobalDefaults struct {
	// Ignore also applies when dump spells out exceptions on existing objects.
	Ignore *IgnoreConfig `json:"-"`
	// Exceptions records explicit object ACLs hidden by the plan database's
	// built-in defaults. It is only used on the desired side of a comparison.
	Exceptions   []*Privilege          `json:"-"`
	Creators     map[string]bool       `json:"creators"`
	Changes      []GlobalDefaultChange `json:"changes,omitempty"`
	MajorVersion int                   `json:"major_version"`
}

type DefaultAccess int

const (
	DefaultNone DefaultAccess = iota
	DefaultGrant
	DefaultGrantOption
)

type GlobalDefaultKey struct {
	Creator    string `json:"creator"`
	ObjectType string `json:"object_type"`
	Grantee    string `json:"grantee"`
	Privilege  string `json:"privilege"`
}

type GlobalDefaultChange struct {
	GlobalDefaultKey
	Access DefaultAccess `json:"access"`
}

func (k GlobalDefaultKey) Compare(other GlobalDefaultKey) int {
	return cmp.Or(cmp.Compare(k.Creator, other.Creator), cmp.Compare(k.ObjectType, other.ObjectType),
		cmp.Compare(k.Grantee, other.Grantee), cmp.Compare(k.Privilege, other.Privilege))
}

func (k GlobalDefaultKey) GranteeName() string {
	if k.Grantee == "" {
		return "PUBLIC"
	}
	return k.Grantee
}

// Baseline is the access when pg_default_acl has no row for this class.
func (k GlobalDefaultKey) Baseline() DefaultAccess {
	if k.Creator == k.Grantee || (k.Grantee == "" && (k.ObjectType == "FUNCTIONS" || k.ObjectType == "TYPES")) {
		return DefaultGrant
	}
	return DefaultNone
}

func (g *GlobalDefaults) Privileges(kind string) []string {
	switch kind {
	case "TABLES":
		privileges := []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"}
		if g.MajorVersion >= 17 {
			privileges = append(privileges, "MAINTAIN")
		}
		return privileges
	case "SEQUENCES":
		return []string{"SELECT", "USAGE", "UPDATE"}
	case "FUNCTIONS":
		return []string{"EXECUTE"}
	case "TYPES":
		return []string{"USAGE"}
	case "SCHEMAS":
		return []string{"CREATE", "USAGE"}
	case "LARGE OBJECTS":
		if g.MajorVersion >= 18 {
			return []string{"SELECT", "UPDATE"}
		}
	}
	return nil
}

// SetChanges stores a stable, sparse representation for dump and fingerprinting.
func (g *GlobalDefaults) SetChanges(access map[GlobalDefaultKey]DefaultAccess, ignore *IgnoreConfig) {
	g.Changes = nil
	for key, level := range access {
		if level != key.Baseline() && !ignore.ShouldIgnoreDefaultPrivilege(key.GranteeName()) {
			g.Changes = append(g.Changes, GlobalDefaultChange{key, level})
		}
	}
	slices.SortFunc(g.Changes, func(a, b GlobalDefaultChange) int { return a.Compare(b.GlobalDefaultKey) })
}

// SetDefaultPrivilegeCreators selects database-wide ACLs on a target or dump.
// A schema's temporary planning database is never inspected for these.
func (i *Inspector) SetDefaultPrivilegeCreators(creators []string) {
	i.defaultPrivilegeCreators = creators
}

func (i *Inspector) buildGlobalDefaults(ctx context.Context, database *Database, objects *Schema) error {
	g := &GlobalDefaults{Creators: make(map[string]bool), Ignore: i.ignoreConfig}
	for _, creator := range i.defaultPrivilegeCreators {
		g.Creators[creator] = false
	}
	// An object can retain privileges from a creator whose defaults we
	// no longer manage. Read those defaults without selecting that role
	// for ALTER DEFAULT PRIVILEGES. Include the deployment role because
	// PostgreSQL applies its defaults before an ownership transfer.
	creators := slices.Clone(i.defaultPrivilegeCreators)
	if i.ObserveObjectDefaults && objects != nil {
		for _, p := range objects.Privileges {
			creators = append(creators, p.Owner)
		}
		for _, r := range objects.RevokedDefaultPrivileges {
			creators = append(creators, r.Owner)
		}
		slices.Sort(creators)
		creators = slices.Compact(creators)
	}
	// After OWNER TO the original creator may be neither the owner nor
	// the current login. Check other creators only for PUBLIC restrictions
	// that could explain an existing private routine or type.
	transferred := i.ObserveObjectDefaults && objects != nil && slices.ContainsFunc(objects.RevokedDefaultPrivileges,
		func(r *RevokedDefaultPrivilege) bool { return r.OtherOwner })
	// A global row replaces the built-in ACL. Keep even an empty ACL
	// (every privilege revoked) distinct from a missing row.
	rows, err := i.db.QueryContext(ctx, `
		SELECT current_setting('server_version_num')::int / 10000, c.rolname,
		       COALESCE(d.defaclobjtype::text, ''), COALESCE(r.rolname, ''),
		       COALESCE(a.privilege_type, ''), COALESCE(a.is_grantable, false),
		       COALESCE(c.rolname = ANY($1::text[]) OR c.rolname = current_user, false)
		FROM (SELECT 1) seed
		LEFT JOIN pg_catalog.pg_roles c ON c.rolname = ANY($1::text[]) OR ($2 AND c.rolname = current_user)
		    OR ($3 AND c.oid IN (SELECT defaclrole FROM pg_catalog.pg_default_acl
		                         WHERE defaclnamespace = 0 AND defaclobjtype IN ('f', 'T')))
		LEFT JOIN pg_catalog.pg_default_acl d ON d.defaclrole = c.oid AND d.defaclnamespace = 0
		LEFT JOIN LATERAL pg_catalog.aclexplode(d.defaclacl) a ON true
		LEFT JOIN pg_catalog.pg_roles r ON r.oid = a.grantee
		ORDER BY c.rolname, d.defaclobjtype`, creators, i.ObserveObjectDefaults, transferred)
	if err != nil {
		return err
	}
	defer rows.Close()
	types := map[string]string{"r": "TABLES", "S": "SEQUENCES", "f": "FUNCTIONS", "T": "TYPES", "n": "SCHEMAS", "L": "LARGE OBJECTS"}
	access := make(map[GlobalDefaultKey]DefaultAccess)
	var lastCreator, lastType string
	for rows.Next() {
		var creator *string
		var code, grantee, privilege string
		var grantable, direct bool
		if err := rows.Scan(&g.MajorVersion, &creator, &code, &grantee, &privilege, &grantable, &direct); err != nil {
			return err
		}
		if creator == nil {
			continue
		}
		_, managed := g.Creators[*creator]
		if managed {
			g.Creators[*creator] = true
		}
		if code == "" {
			continue
		}
		kind := types[code]
		if !managed && (kind == "" || kind == "SCHEMAS" || kind == "LARGE OBJECTS") {
			continue
		}
		if kind == "" {
			return fmt.Errorf("unsupported pg_default_acl object type %q", code)
		}
		if !direct && kind != "FUNCTIONS" && kind != "TYPES" {
			continue
		}
		if direct && grantee == "PUBLIC" {
			return fmt.Errorf("database default privilege for role %q is ambiguous with PUBLIC", grantee)
		}
		if lastCreator != *creator || lastType != kind {
			lastCreator, lastType = *creator, kind
			// Start with the owner and PUBLIC revoked. The rows returned
			// by aclexplode then put back every grant that actually exists.
			for _, priv := range g.Privileges(kind) {
				if direct {
					access[GlobalDefaultKey{*creator, kind, *creator, priv}] = DefaultNone
				}
				access[GlobalDefaultKey{*creator, kind, "", priv}] = DefaultNone
			}
		}
		if privilege != "" && (direct || grantee == "") {
			level := DefaultGrant
			if grantable {
				level = DefaultGrantOption
			}
			access[GlobalDefaultKey{*creator, kind, grantee, privilege}] = level
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	g.SetChanges(access, i.ignoreConfig)
	if len(g.Creators) > 0 || len(g.Changes) > 0 {
		database.DefaultPrivileges = g
	} else if objects != nil {
		// Preserve the schema-only fingerprint when no defaults apply.
		for _, p := range objects.Privileges {
			p.Owner = ""
		}
		for _, r := range objects.RevokedDefaultPrivileges {
			r.Owner = ""
		}
	}
	return nil
}

// Desired interprets the declarations against PostgreSQL's built-in ACL,
// never against the current ACL. Omission therefore restores the baseline.
func (g *GlobalDefaults) Desired(rules []GlobalDefaultRule, ignore *IgnoreConfig) (*GlobalDefaults, error) {
	want := &GlobalDefaults{MajorVersion: g.MajorVersion, Creators: g.Creators}
	access := make(map[GlobalDefaultKey]DefaultAccess)
	// Carry unselected creators through unchanged for object comparison.
	// Only a configured creator can produce a database-wide change.
	for _, change := range g.Changes {
		if _, managed := g.Creators[change.Creator]; !managed {
			access[change.GlobalDefaultKey] = change.Access
		}
	}
	for _, rule := range rules {
		allowed := g.Privileges(rule.ObjectType)
		if len(allowed) == 0 {
			return nil, fmt.Errorf("default privileges on %s are unsupported on PostgreSQL %d", rule.ObjectType, g.MajorVersion)
		}
		privileges := rule.Privileges
		if slices.Equal(privileges, []string{"ALL"}) {
			privileges = allowed
		}
		for _, priv := range privileges {
			if !slices.Contains(allowed, priv) {
				return nil, fmt.Errorf("invalid default privilege %s on %s for PostgreSQL %d", priv, rule.ObjectType, g.MajorVersion)
			}
			for _, creator := range rule.Creators {
				for _, grantee := range rule.Grantees {
					key := GlobalDefaultKey{creator, rule.ObjectType, grantee, priv}
					level, ok := access[key]
					if !ok {
						level = key.Baseline()
					}
					switch {
					case rule.Revoke && rule.GrantOption:
						access[key] = min(level, DefaultGrant)
					case rule.Revoke:
						access[key] = DefaultNone
					case rule.GrantOption:
						access[key] = DefaultGrantOption
					default:
						access[key] = max(level, DefaultGrant)
					}
				}
			}
		}
	}
	want.SetChanges(access, ignore)
	return want, nil
}

func (k GlobalDefaultKey) GetObjectName() string {
	name := fmt.Sprintf("%s on %s for %s by %s", k.Privilege, k.ObjectType, k.GranteeName(), k.Creator)
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(name)
}
