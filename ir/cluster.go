package ir

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// Role states of a [cluster.roles.<name>] section.
const (
	RoleStatePresent = "present"
	RoleStateAbsent  = "absent"
)

// reservedRolePrefix starts the names PostgreSQL keeps for its own roles.
const reservedRolePrefix = "pg_"

// ClusterConfig is the [cluster] table of pgschema.toml: the roles pgschema
// manages. Roles are cluster-wide, so unlike the schema file this is data
// compared with the target's catalogs and never run on the plan database.
type ClusterConfig struct {
	// Roles maps a role's exact name to its section. A role named only in
	// another role's members or member_of is not managed.
	Roles map[string]RoleConfig `toml:"roles,omitempty"`
}

// RoleConfig is one [cluster.roles.<name>] section. Only the attributes that
// are written are enforced: a nil one is not compared on an existing role and
// takes PostgreSQL's default when the role is created.
type RoleConfig struct {
	// State is "present" (the default) or "absent". An absent role is dropped
	// if it exists and can have no other key.
	State           string `toml:"state,omitempty"`
	Login           *bool  `toml:"login,omitempty"`
	Superuser       *bool  `toml:"superuser,omitempty"`
	CreateDB        *bool  `toml:"createdb,omitempty"`
	CreateRole      *bool  `toml:"createrole,omitempty"`
	Inherit         *bool  `toml:"inherit,omitempty"`
	Replication     *bool  `toml:"replication,omitempty"`
	BypassRLS       *bool  `toml:"bypassrls,omitempty"`
	ConnectionLimit *int   `toml:"connection_limit,omitempty"`
	// Members are the roles granted this role; MemberOf the roles this role
	// is granted. Either may name a role that is not managed.
	Members  []string `toml:"members,omitempty"`
	MemberOf []string `toml:"member_of,omitempty"`
}

// Absent reports whether the section retires the role.
func (role RoleConfig) Absent() bool {
	return role.State == RoleStateAbsent
}

// hasSettings reports whether the section has a key other than state.
func (role RoleConfig) hasSettings() bool {
	return role.Login != nil || role.Superuser != nil || role.CreateDB != nil || role.CreateRole != nil ||
		role.Inherit != nil || role.Replication != nil || role.BypassRLS != nil || role.ConnectionLimit != nil ||
		role.Members != nil || role.MemberOf != nil
}

// RoleMembershipPair is a declared membership: Member is granted Role.
type RoleMembershipPair struct {
	Role   string
	Member string
}

// RoleNames returns the managed role names, absent ones included, sorted.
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

// Creates reports whether the config declares name present, so a plan creates
// the role where the target lacks it.
func (cluster *ClusterConfig) Creates(name string) bool {
	if cluster == nil {
		return false
	}
	role, ok := cluster.Roles[name]
	return ok && !role.Absent()
}

// Retires reports whether the config declares name absent.
func (cluster *ClusterConfig) Retires(name string) bool {
	if cluster == nil {
		return false
	}
	role, ok := cluster.Roles[name]
	return ok && role.Absent()
}

// Memberships returns the declared memberships, each pair once, sorted by
// role and then member. A pair can be declared from both sides.
func (cluster *ClusterConfig) Memberships() []RoleMembershipPair {
	if cluster == nil {
		return nil
	}
	seen := make(map[RoleMembershipPair]bool)
	var pairs []RoleMembershipPair
	add := func(pair RoleMembershipPair) {
		if !seen[pair] {
			seen[pair] = true
			pairs = append(pairs, pair)
		}
	}
	for _, name := range cluster.RoleNames() {
		role := cluster.Roles[name]
		for _, member := range role.Members {
			add(RoleMembershipPair{Role: name, Member: member})
		}
		for _, group := range role.MemberOf {
			add(RoleMembershipPair{Role: group, Member: name})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].Role != pairs[j].Role {
			return pairs[i].Role < pairs[j].Role
		}
		return pairs[i].Member < pairs[j].Member
	})
	return pairs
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

// Validate checks what can be checked without the target: states, the keys of
// an absent role, protected names and references to roles being retired.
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
		switch role.State {
		case "", RoleStatePresent:
		case RoleStateAbsent:
			if role.hasSettings() {
				return fmt.Errorf("%s: a role with state = %q is dropped and cannot have other keys", section, RoleStateAbsent)
			}
		default:
			return fmt.Errorf("%s: state is %q, want %q or %q", section, role.State, RoleStatePresent, RoleStateAbsent)
		}
		if role.ConnectionLimit != nil && (*role.ConnectionLimit < -1 || *role.ConnectionLimit > math.MaxInt32) {
			return fmt.Errorf("%s: connection_limit is %d, want -1 (no limit) or 0 to %d", section, *role.ConnectionLimit, math.MaxInt32)
		}
		for key, list := range map[string][]string{"members": role.Members, "member_of": role.MemberOf} {
			for _, other := range list {
				switch {
				case strings.TrimSpace(other) == "":
					return fmt.Errorf("%s: %s has an empty role name", section, key)
				case other == "pg_database_owner":
					return fmt.Errorf("%s: %s names pg_database_owner, whose membership is implicit", section, key)
				case other == name:
					return fmt.Errorf("%s: %s names the role itself", section, key)
				case cluster.Retires(other):
					return fmt.Errorf("%s: %s names %s, which cluster.roles.%s declares absent", section, key, other, other)
				}
			}
		}
	}
	return validateMemberships(cluster.Memberships())
}

// PostgreSQL rejects even indirect membership in oneself. Check the declared
// graph in a stable order, including links declared from opposite sides.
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
	// Memberships holds the target's rows for the declared memberships.
	Memberships []*RoleMembership `json:"memberships,omitempty"`
	// A plan requires all external roles in a membership to exist. If one
	// disappears before apply, even a membership yet to be granted must
	// change the fingerprint. Valid plans keep their original fingerprint.
	MissingExternalRoles []string `json:"missing_external_roles,omitempty"`

	// Existing is every role the config names that the target has.
	Existing map[string]bool `json:"-"`
	// SET ROLE can make CurrentUser differ from SessionUser. Neither is
	// fingerprinted because another role may apply the plan.
	CurrentUser string `json:"-"`
	SessionUser string `json:"-"`
	// BootstrapSuperuser is the role the cluster was initialized with.
	BootstrapSuperuser string `json:"-"`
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

// buildCluster reads the managed roles and the rows of the declared
// memberships.
func (i *Inspector) buildCluster(ctx context.Context, schema *IR) error {
	config := i.clusterConfig
	cluster := &Cluster{Roles: make(map[string]*Role), Existing: make(map[string]bool)}

	if err := i.db.QueryRowContext(ctx, `
		SELECT current_user, session_user, COALESCE((SELECT rolname FROM pg_catalog.pg_roles WHERE oid = 10), ''),
		       current_setting('max_identifier_length')::int`,
	).Scan(&cluster.CurrentUser, &cluster.SessionUser, &cluster.BootstrapSuperuser, &cluster.MaxNameLength); err != nil {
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
		}
	}
	if err := roles.Err(); err != nil {
		return fmt.Errorf("failed to read roles: %w", err)
	}
	for _, name := range referenced {
		if _, managed := config.Roles[name]; !managed && !cluster.Existing[name] {
			cluster.MissingExternalRoles = append(cluster.MissingExternalRoles, name)
		}
	}

	declared := make(map[RoleMembershipPair]bool)
	for _, pair := range config.Memberships() {
		declared[pair] = true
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
		WHERE r.rolname = ANY($1::text[]) AND m.rolname = ANY($1::text[])
		ORDER BY r.rolname, m.rolname, g.rolname`, referenced)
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
		if declared[RoleMembershipPair{Role: membership.Role, Member: membership.Member}] {
			cluster.Memberships = append(cluster.Memberships, membership)
		}
	}
	if err := memberships.Err(); err != nil {
		return fmt.Errorf("failed to read role memberships: %w", err)
	}

	schema.Cluster = cluster
	return nil
}
