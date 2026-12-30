package ir

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
)

// reservedRolePrefix starts the names PostgreSQL keeps for its own roles.
const reservedRolePrefix = "pg_"

// ClusterConfig is the [cluster] table of pgschema.toml: the roles pgschema
// manages. Roles are cluster-wide, so unlike the schema file this is data
// compared with the target's catalogs and never run on the plan database.
type ClusterConfig struct {
	// Roles maps a role's exact name to its section. A role named only in
	// another role's members or member_of list is not itself managed.
	Roles map[string]RoleConfig `toml:"roles,omitempty"`
}

// RoleConfig is one [cluster.roles.<name>] section. Omitted attributes
// take PostgreSQL's CREATE ROLE defaults, including on existing roles.
type RoleConfig struct {
	Login           *bool `toml:"login,omitempty"`
	Superuser       *bool `toml:"superuser,omitempty"`
	CreateDB        *bool `toml:"createdb,omitempty"`
	CreateRole      *bool `toml:"createrole,omitempty"`
	Inherit         *bool `toml:"inherit,omitempty"`
	Replication     *bool `toml:"replication,omitempty"`
	BypassRLS       *bool `toml:"bypassrls,omitempty"`
	ConnectionLimit *int  `toml:"connection_limit,omitempty"`
	// Members is the complete set of direct members. Omitted means empty.
	Members []MembershipConfig `toml:"members,omitempty"`
	// MemberOf is the complete set of roles without a section that this role
	// is a direct member of: predefined roles and those another system owns.
	// Omitted means empty. A grant in a managed role is in that role's Members.
	MemberOf []MembershipConfig `toml:"member_of,omitempty"`
}

// MembershipConfig names the other role of a direct grant, the member in
// members and the granted role in member_of, and describes the whole grant.
// A nil option takes the value a plain GRANT role TO member would give it.
type MembershipConfig struct {
	Role    string `toml:"role"`
	Admin   *bool  `toml:"admin,omitempty"`
	Inherit *bool  `toml:"inherit,omitempty"`
	Set     *bool  `toml:"set,omitempty"`
}

// OptionClauses returns the options that are set as the clauses of GRANT ...
// WITH, such as "ADMIN TRUE" and "SET FALSE", in the order PostgreSQL lists
// them.
func (m MembershipConfig) OptionClauses() []string {
	var clauses []string
	add := func(keyword string, value *bool) {
		if value == nil {
			return
		}
		if *value {
			clauses = append(clauses, keyword+" TRUE")
		} else {
			clauses = append(clauses, keyword+" FALSE")
		}
	}
	add("ADMIN", m.Admin)
	add("INHERIT", m.Inherit)
	add("SET", m.Set)
	return clauses
}

// UnmarshalTOML accepts a role name or an inline table in the same list.
// The TOML decoder marks all keys consumed by this method as decoded, so
// we must reject unknown keys here as well.
func (m *MembershipConfig) UnmarshalTOML(value any) error {
	if role, ok := value.(string); ok {
		*m = MembershipConfig{Role: role}
		return nil
	}
	table, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("each member must be a role name or a table with a role key")
	}
	role, ok := table["role"].(string)
	if !ok {
		return fmt.Errorf("each member table must include a string role key")
	}
	*m = MembershipConfig{Role: role}
	for _, key := range slices.Sorted(maps.Keys(table)) {
		var option **bool
		switch key {
		case "role":
			continue
		case "admin":
			option = &m.Admin
		case "inherit":
			option = &m.Inherit
		case "set":
			option = &m.Set
		default:
			return fmt.Errorf("unknown key %q for member %q", key, role)
		}
		flag, ok := table[key].(bool)
		if !ok {
			return fmt.Errorf("%s for member %q must be a boolean", key, role)
		}
		*option = &flag
	}
	return nil
}

func (m MembershipConfig) sameOptions(other MembershipConfig) bool {
	equal := func(a, b *bool) bool {
		return a == b || (a != nil && b != nil && *a == *b)
	}
	return equal(m.Admin, other.Admin) && equal(m.Inherit, other.Inherit) && equal(m.Set, other.Set)
}

// RoleMembershipPair is a declared membership: Member is granted Role.
type RoleMembershipPair struct {
	Role   string
	Member string
}

// RoleNames returns the managed role names in sorted order.
func (cluster *ClusterConfig) RoleNames() []string {
	if cluster == nil {
		return nil
	}
	names := make([]string, 0, len(cluster.Roles))
	for name := range cluster.Roles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Creates reports whether the plan creates name if it is missing.
func (cluster *ClusterConfig) Creates(name string) bool {
	if cluster == nil {
		return false
	}
	_, ok := cluster.Roles[name]
	return ok
}

// Memberships returns the declared memberships, from members and member_of,
// each pair once, sorted by role and then member.
func (cluster *ClusterConfig) Memberships() []RoleMembershipPair {
	return slices.SortedFunc(maps.Keys(cluster.MembershipOptions()), func(a, b RoleMembershipPair) int {
		return cmp.Or(strings.Compare(a.Role, b.Role), strings.Compare(a.Member, b.Member))
	})
}

// MembershipOptions returns the entry each membership was written as.
// Memberships supplies the sorted pairs.
func (cluster *ClusterConfig) MembershipOptions() map[RoleMembershipPair]MembershipConfig {
	if cluster == nil {
		return nil
	}
	options := make(map[RoleMembershipPair]MembershipConfig)
	for role, config := range cluster.Roles {
		for _, member := range config.Members {
			options[RoleMembershipPair{Role: role, Member: member.Role}] = member
		}
		for _, parent := range config.MemberOf {
			options[RoleMembershipPair{Role: parent.Role, Member: role}] = parent
		}
	}
	return options
}

// ReferencedRoles returns every role the config names, managed or not, sorted.
func (cluster *ClusterConfig) ReferencedRoles() []string {
	names := cluster.RoleNames()
	for _, pair := range cluster.Memberships() {
		names = append(names, pair.Role, pair.Member)
	}
	sort.Strings(names)
	return slices.Compact(names)
}

// Validate checks role names, attributes and memberships without a target.
func (cluster *ClusterConfig) Validate() error {
	if cluster == nil {
		return nil
	}
	for _, name := range cluster.RoleNames() {
		role := cluster.Roles[name]
		section := "cluster.roles." + name
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("cluster.roles has a section with an empty role name")
		}
		if name == "public" || name == "none" {
			return fmt.Errorf("%s: role name %q is reserved by PostgreSQL", section, name)
		}
		if strings.HasPrefix(name, reservedRolePrefix) {
			return fmt.Errorf("%s: role names starting with %q belong to PostgreSQL and cannot be managed", section, reservedRolePrefix)
		}
		if role.ConnectionLimit != nil && (*role.ConnectionLimit < -1 || *role.ConnectionLimit > math.MaxInt32) {
			return fmt.Errorf("%s: connection_limit is %d, want -1 (no limit) or 0 to %d", section, *role.ConnectionLimit, math.MaxInt32)
		}
		for _, list := range []struct {
			key     string
			entries []MembershipConfig
		}{{"members", role.Members}, {"member_of", role.MemberOf}} {
			seen := make(map[string]MembershipConfig)
			for _, entry := range list.entries {
				other := entry.Role
				switch {
				case strings.TrimSpace(other) == "":
					return fmt.Errorf("%s: %s has an empty role name", section, list.key)
				case other == "pg_database_owner":
					return fmt.Errorf("%s: %s names pg_database_owner, whose membership is implicit", section, list.key)
				case other == name:
					return fmt.Errorf("%s: %s names the role itself", section, list.key)
				case list.key == "member_of" && cluster.Creates(other):
					// One place for each grant, and that list is complete.
					return fmt.Errorf("%s: member_of names %s, which has a section of its own; list %s under cluster.roles.%s members", section, other, name, other)
				}
				if previous, exists := seen[other]; exists && !previous.sameOptions(entry) {
					return fmt.Errorf("%s: conflicting membership options for %q", section, other)
				}
				seen[other] = entry
			}
		}
	}
	return validateMemberships(cluster.Memberships())
}

// RevokeBeforeGrant checks the final graph first, including paths that
// cannot be removed by this plan. A cycle only in the combined graph is
// temporary and can be avoided by revoking the old grants first.
func (cluster *ClusterConfig) RevokeBeforeGrant(current *Cluster) (bool, error) {
	pairs := append(cluster.Memberships(), current.ExternalPaths...)
	for _, row := range current.Memberships {
		if current.CreatorAdmin(row) {
			pairs = append(pairs, row.Pair())
		}
	}
	if err := validateMemberships(pairs); err != nil {
		return false, err
	}
	for _, row := range current.Memberships {
		pairs = append(pairs, row.Pair())
	}
	return validateMemberships(pairs) != nil, nil
}

// PostgreSQL rejects even indirect membership in oneself. Check the declared
// graph in a stable order.
func validateMemberships(pairs []RoleMembershipPair) error {
	members := make(map[string][]string)
	for _, pair := range pairs {
		members[pair.Role] = append(members[pair.Role], pair.Member)
	}
	visiting := make(map[string]bool)
	var visit func(string) error
	visit = func(role string) error {
		visiting[role] = true
		for _, member := range members[role] {
			if visiting[member] {
				return fmt.Errorf("membership cycle: %s cannot be a member of %s because %s is already a member of %s", QuoteIdentifier(member), QuoteIdentifier(role), QuoteIdentifier(role), QuoteIdentifier(member))
			}
			if err := visit(member); err != nil {
				return err
			}
		}
		delete(visiting, role)
		delete(members, role) // already checked every path from this role
		return nil
	}
	for _, pair := range pairs {
		if err := visit(pair.Role); err != nil {
			return err
		}
	}
	return nil
}

// Cluster is the cluster-level state [cluster] manages, as read from the
// target. It is part of the fingerprint, so a managed role or membership that
// changes between plan and apply is caught.
type Cluster struct {
	// Roles holds the managed roles the target has, by name.
	Roles map[string]*Role `json:"roles,omitempty"`
	// Memberships includes every direct grant of each managed role, and
	// every direct grant to a managed role of a role without a section.
	Memberships []*RoleMembership `json:"memberships,omitempty"`
	// Dependents are the grants a managed role made, of a role without a
	// section to a member without one (PostgreSQL 16+). They are never
	// changed. While one exists its grantor cannot lose ADMIN on that role.
	Dependents []*RoleMembership `json:"dependents,omitempty"`
	// ExternalPaths links an external role that a managed role is directly
	// in to each external member of a managed role it is in turn a member
	// of, through external grants. They affect ordering, never reconciliation.
	ExternalPaths []RoleMembershipPair `json:"external_paths,omitempty"`
	// A plan requires all external roles in a membership to exist. If one
	// disappears before apply, even a membership yet to be granted must
	// change the fingerprint. Valid plans keep their original fingerprint.
	MissingExternalRoles []string `json:"missing_external_roles,omitempty"`

	// Existing is every role the config names that the target has.
	Existing map[string]bool `json:"-"`
	// NoInheritMembers are the members in ExternalNoInherit that have a
	// grant whose entry leaves inherit out. A change to that grant spells
	// out the attribute as it was at plan time, so it is fingerprinted.
	NoInheritMembers []string `json:"no_inherit_members,omitempty"`

	// ExternalNoInherit lists the unmanaged members with NOINHERIT. On
	// PostgreSQL 16+ a membership entry without an inherit option follows
	// the member's attribute. The whole list stays out of the fingerprint:
	// a plain GRANT in a saved plan follows the attribute as it is at apply.
	ExternalNoInherit []string `json:"-"`
	// SET ROLE can make CurrentUser differ from SessionUser. Neither is
	// fingerprinted because another role may apply the plan.
	CurrentUser          string `json:"-"`
	CurrentUserSuperuser bool   `json:"-"`
	SessionUser          string `json:"-"`
	// BootstrapSuperuser is the role the cluster was initialized with.
	BootstrapSuperuser string `json:"-"`
	// MultipleGrantors is true on PostgreSQL 16+, where each grantor
	// records its own membership and REVOKE must identify the grantor.
	MultipleGrantors bool `json:"-"`
	// MaxNameLength is the longest name the target keeps, in bytes.
	MaxNameLength int `json:"-"`
}

// Role is a role's attributes. There is no password: rolpassword is never read.
type Role struct {
	Name            string `json:"name"`
	Login           bool   `json:"login"`
	Superuser       bool   `json:"superuser"`
	CreateDB        bool   `json:"createdb"`
	CreateRole      bool   `json:"createrole"`
	Inherit         bool   `json:"inherit"`
	Replication     bool   `json:"replication"`
	BypassRLS       bool   `json:"bypassrls"`
	ConnectionLimit int    `json:"connection_limit"`
}

// GetObjectName returns the role name.
func (role *Role) GetObjectName() string { return role.Name }

// RoleMembership is one pg_auth_members row: Member is granted Role by
// Grantor. Before PostgreSQL 16 a pair has one row and no INHERIT or SET
// option, and both read as true.
type RoleMembership struct {
	Role    string `json:"role"`
	Member  string `json:"member"`
	Grantor string `json:"grantor,omitempty"`
	Admin   bool   `json:"admin"`
	Inherit bool   `json:"inherit"`
	Set     bool   `json:"set"`
}

// CreatorAdmin identifies the ADMIN-only grant PostgreSQL 16+ makes
// from the bootstrap role to a non-superuser creator.
func (cluster *Cluster) CreatorAdmin(row *RoleMembership) bool {
	return cluster.MultipleGrantors && row.Admin && !row.Usable() && row.Grantor == cluster.BootstrapSuperuser
}

// Pair identifies a membership across grantors.
func (membership *RoleMembership) Pair() RoleMembershipPair {
	return RoleMembershipPair{Role: membership.Role, Member: membership.Member}
}

// GetObjectName returns "role.member".
func (membership *RoleMembership) GetObjectName() string {
	return membership.Role + "." + membership.Member
}

// Usable reports whether the row lets the member use the role, by inheriting
// its privileges or by SET ROLE. A row with only ADMIN, such as the one a
// role's creator gets, does not.
func (membership *RoleMembership) Usable() bool {
	return membership.Inherit || membership.Set
}

// SetManagedCluster makes BuildIR read the roles and memberships that config
// manages. A nil config reads nothing, and the IR is what it was before
// [cluster] existed.
func (i *Inspector) SetManagedCluster(config *ClusterConfig) {
	i.clusterConfig = config
}

// buildCluster reads the managed roles and both sides of their memberships.
func (i *Inspector) buildCluster(ctx context.Context, schema *IR) error {
	config := i.clusterConfig
	cluster := &Cluster{Roles: make(map[string]*Role), Existing: make(map[string]bool)}

	if err := i.db.QueryRowContext(ctx, `
		SELECT current_user, session_user, COALESCE((SELECT rolname FROM pg_catalog.pg_roles WHERE oid = 10), ''),
		       current_setting('max_identifier_length')::int, current_setting('server_version_num')::int >= 160000,
		       rolsuper
		FROM pg_catalog.pg_roles WHERE rolname = current_user`,
	).Scan(&cluster.CurrentUser, &cluster.SessionUser, &cluster.BootstrapSuperuser,
		&cluster.MaxNameLength, &cluster.MultipleGrantors, &cluster.CurrentUserSuperuser); err != nil {
		return fmt.Errorf("failed to read the connected role: %w", err)
	}

	referenced := config.ReferencedRoles()
	roles, err := i.db.QueryContext(ctx, `
		SELECT rolname, rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolinherit,
		       rolreplication, rolbypassrls, rolconnlimit
		FROM pg_catalog.pg_roles
		WHERE rolname = ANY($1::text[])`, referenced)
	if err != nil {
		return fmt.Errorf("failed to read roles: %w", err)
	}
	defer roles.Close()
	for roles.Next() {
		role := &Role{}
		if err := roles.Scan(&role.Name, &role.Login, &role.Superuser, &role.CreateDB, &role.CreateRole, &role.Inherit,
			&role.Replication, &role.BypassRLS, &role.ConnectionLimit); err != nil {
			return fmt.Errorf("failed to scan a role: %w", err)
		}
		cluster.Existing[role.Name] = true
		if _, managed := config.Roles[role.Name]; managed {
			cluster.Roles[role.Name] = role
		} else if cluster.MultipleGrantors && !role.Inherit {
			cluster.ExternalNoInherit = append(cluster.ExternalNoInherit, role.Name)
		}
	}
	if err := roles.Err(); err != nil {
		return fmt.Errorf("failed to read roles: %w", err)
	}
	sort.Strings(cluster.ExternalNoInherit)
	for _, name := range referenced {
		if _, managed := config.Roles[name]; !managed && !cluster.Existing[name] {
			cluster.MissingExternalRoles = append(cluster.MissingExternalRoles, name)
		}
	}

	// inherit_option and set_option arrived in PostgreSQL 16; read through
	// to_jsonb they are null before it.
	memberships, err := i.db.QueryContext(ctx, `
		SELECT r.rolname, m.rolname, COALESCE(g.rolname, ''), am.admin_option,
		       COALESCE((pg_catalog.to_jsonb(am) ->> 'inherit_option')::boolean, true),
		       COALESCE((pg_catalog.to_jsonb(am) ->> 'set_option')::boolean, true)
		FROM pg_catalog.pg_auth_members am
		JOIN pg_catalog.pg_roles r ON r.oid = am.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = am.member
		LEFT JOIN pg_catalog.pg_roles g ON g.oid = am.grantor
		WHERE r.rolname = ANY($1::text[]) OR m.rolname = ANY($1::text[]) OR g.rolname = ANY($1::text[])
		ORDER BY r.rolname, m.rolname, g.rolname`, config.RoleNames())
	if err != nil {
		return fmt.Errorf("failed to read role memberships: %w", err)
	}
	defer memberships.Close()
	for memberships.Next() {
		membership := &RoleMembership{}
		if err := memberships.Scan(&membership.Role, &membership.Member, &membership.Grantor,
			&membership.Admin, &membership.Inherit, &membership.Set); err != nil {
			return fmt.Errorf("failed to scan a role membership: %w", err)
		}
		if config.Creates(membership.Role) || config.Creates(membership.Member) {
			cluster.Memberships = append(cluster.Memberships, membership)
		} else if cluster.MultipleGrantors {
			cluster.Dependents = append(cluster.Dependents, membership)
		}
	}
	if err := memberships.Err(); err != nil {
		return fmt.Errorf("failed to read role memberships: %w", err)
	}
	declared := config.MembershipOptions()
	for _, row := range cluster.Memberships {
		entry, listed := declared[row.Pair()]
		if listed && entry.Inherit == nil && slices.Contains(cluster.ExternalNoInherit, row.Member) {
			cluster.NoInheritMembers = append(cluster.NoInheritMembers, row.Member)
		}
	}
	slices.Sort(cluster.NoInheritMembers)
	cluster.NoInheritMembers = slices.Compact(cluster.NoInheritMembers)

	if err := i.readExternalPaths(ctx, config, cluster); err != nil {
		return fmt.Errorf("failed to read external membership paths: %w", err)
	}
	schema.Cluster = cluster
	return nil
}

// A grant can close a cycle through one or more unmanaged roles. Walk
// upward from each external role a managed role is, or will be, directly in,
// through external grants only, stopping at managed boundaries. The first
// link is not part of the path: member_of manages it, so it can be revoked.
// Keep just the paths that end at a current or desired member of a managed
// role, so unrelated grants do not invalidate saved plans.
func (i *Inspector) readExternalPaths(ctx context.Context, config *ClusterConfig, cluster *Cluster) error {
	var parents, members []string
	note := func(pair RoleMembershipPair) {
		if !config.Creates(pair.Role) {
			parents = append(parents, pair.Role)
		}
		if !config.Creates(pair.Member) {
			members = append(members, pair.Member)
		}
	}
	for _, pair := range config.Memberships() {
		note(pair)
	}
	for _, row := range cluster.Memberships {
		note(row.Pair())
	}
	if len(parents) == 0 || len(members) == 0 {
		return nil
	}
	rows, err := i.db.QueryContext(ctx, `
		WITH RECURSIVE managed AS (
			SELECT oid FROM pg_catalog.pg_roles WHERE rolname = ANY($1::text[])
		), paths(roleid, member) AS (
			SELECT oid, oid FROM pg_catalog.pg_roles WHERE rolname = ANY($2::text[])
			UNION
			SELECT am.roleid, p.member
			FROM paths p JOIN pg_catalog.pg_auth_members am ON am.member = p.roleid
			WHERE am.roleid NOT IN (SELECT oid FROM managed)
		)
		SELECT r.rolname, m.rolname FROM paths p
		JOIN pg_catalog.pg_roles r ON r.oid = p.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = p.member
		WHERE r.rolname = ANY($3::text[]) AND p.roleid <> p.member
		ORDER BY r.rolname, m.rolname`, config.RoleNames(), parents, members)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var pair RoleMembershipPair
		if err := rows.Scan(&pair.Role, &pair.Member); err != nil {
			return err
		}
		cluster.ExternalPaths = append(cluster.ExternalPaths, pair)
	}
	return rows.Err()
}
