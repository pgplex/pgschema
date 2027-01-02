package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func roleTestSQL(steps []Diff) []string {
	var out []string
	for _, step := range steps {
		for _, statement := range step.Statements {
			out = append(out, step.Type.String()+"/"+step.Operation.String()+" "+step.Path+": "+statement.SQL)
		}
	}
	return out
}

func TestGenerateClusterMigration(t *testing.T) {
	yes, no, limit := true, false, 5
	config := &ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
		// Created, with only the written keys spelled out
		"app_reporting": {Login: &yes, Inherit: &no, ConnectionLimit: &limit},
		// Created with nothing written
		"App Owner": {Members: []ir.MembershipConfig{{Role: "deploy_bot"}, {Role: "app_admin"}}},
		// Existing role with drift in both explicit and defaulted attributes
		"app_runtime": {Login: &no, CreateDB: &no, Members: []ir.MembershipConfig{{Role: "app_login"}}},
		// Exists and matches
		"app_admin": {CreateRole: &yes},
	}}
	current := &ir.Cluster{
		Roles: map[string]*ir.Role{
			"app_runtime": {Name: "app_runtime", Login: true, Superuser: true, Inherit: true, ConnectionLimit: 7},
			"app_admin":   {Name: "app_admin", CreateRole: true, Inherit: true, ConnectionLimit: -1},
			"app_legacy":  {Name: "app_legacy"},
		},
		Memberships: []*ir.RoleMembership{
			// Usable, from another grantor: left as it is
			{Role: "app_runtime", Member: "app_login", Grantor: "dba", Inherit: true},
			// Revoke the unlisted member after schema changes. Leave the role alone.
			{Role: "app_runtime", Member: "app_legacy", Grantor: "dba", Inherit: true},
			// A grant in a role without a section, which member_of does not list.
			{Role: "external", Member: "app_admin", Grantor: "dba", Inherit: true},
		},
		Existing:           map[string]bool{"app_runtime": true, "app_admin": true, "app_legacy": true, "deploy_bot": true, "app_login": true},
		CurrentUser:        "app_admin",
		BootstrapSuperuser: "postgres",
	}
	first, last, err := GenerateClusterMigration(config, current)
	if err != nil {
		t.Fatalf("GenerateClusterMigration() error = %v", err)
	}
	wantFirst := []string{
		`role/create App Owner: CREATE ROLE "App Owner";`,
		`role/create app_reporting: CREATE ROLE app_reporting WITH NOINHERIT LOGIN CONNECTION LIMIT 5;`,
		`role/alter app_runtime: ALTER ROLE app_runtime WITH NOSUPERUSER NOLOGIN CONNECTION LIMIT -1;`,
		`role.membership/create App Owner.app_admin: GRANT "App Owner" TO app_admin;`,
		`role.membership/create App Owner.deploy_bot: GRANT "App Owner" TO deploy_bot;`,
	}
	if got := roleTestSQL(first); strings.Join(got, "\n") != strings.Join(wantFirst, "\n") {
		t.Errorf("first:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantFirst, "\n"))
	}
	wantLast := []string{
		`role.membership/drop app_runtime.app_legacy: REVOKE app_runtime FROM app_legacy;`,
		`role.membership/drop external.app_admin: REVOKE external FROM app_admin;`,
	}
	if got := roleTestSQL(last); strings.Join(got, "\n") != strings.Join(wantLast, "\n") {
		t.Errorf("last:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLast, "\n"))
	}

	// Without the table, or without the target's state, nothing is planned.
	if first, last, err := GenerateClusterMigration(nil, current); err != nil || first != nil || last != nil {
		t.Errorf("no [cluster]: got %v, %v, %v", first, last, err)
	}
}

func TestGenerateClusterMigrationErrors(t *testing.T) {
	yes := true
	target := func() *ir.Cluster {
		return &ir.Cluster{
			Roles: map[string]*ir.Role{
				"deployer": {Name: "deployer", Login: true, Inherit: true, ConnectionLimit: -1},
				"team":     {Name: "team", Inherit: true, ConnectionLimit: -1},
			},
			Existing:           map[string]bool{"deployer": true, "team": true, "bob": true, "postgres": true},
			CurrentUser:        "deployer",
			BootstrapSuperuser: "postgres",
			MaxNameLength:      63,
		}
	}
	long := strings.Repeat("a", 64)
	tests := []struct {
		name  string
		roles map[string]ir.RoleConfig
		want  string
	}{
		{
			name:  "the bootstrap superuser",
			roles: map[string]ir.RoleConfig{"postgres": {}},
			want:  "cannot be managed",
		},
		{
			name:  "a name longer than the target keeps",
			roles: map[string]ir.RoleConfig{long: {}},
			want:  "is 64 bytes long, and the target keeps 63",
		},
		{
			name:  "a long name counted in bytes, not letters",
			roles: map[string]ir.RoleConfig{strings.Repeat("é", 32): {}},
			want:  "is 64 bytes long",
		},
		{
			name:  "a member with a long name",
			roles: map[string]ir.RoleConfig{"team": {Members: []ir.MembershipConfig{{Role: long}}}},
			want:  "is 64 bytes long",
		},
		{
			name:  "altering the connected role",
			roles: map[string]ir.RoleConfig{"deployer": {CreateDB: &yes}},
			want:  "would alter role deployer, which is the role running it",
		},
		{
			name:  "a member that neither exists nor is declared",
			roles: map[string]ir.RoleConfig{"team": {Members: []ir.MembershipConfig{{Role: "nobody"}}}},
			want:  "role nobody is named in a membership",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := target()
			first, last, err := GenerateClusterMigration(&ir.ClusterConfig{Roles: tt.roles}, current)
			if err == nil {
				t.Fatalf("want an error, got %v and %v", roleTestSQL(first), roleTestSQL(last))
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q should mention %q", err.Error(), tt.want)
			}
		})
	}

	// The connected role may be declared and granted a membership, as long
	// as the role itself is left as it is.
	first, _, err := GenerateClusterMigration(&ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
		"deployer": {Login: &yes},
		"team":     {Members: []ir.MembershipConfig{{Role: "deployer"}}},
	}}, target())
	if err != nil {
		t.Fatalf("GenerateClusterMigration() error = %v", err)
	}
	if got := roleTestSQL(first); len(got) != 1 || got[0] != "role.membership/create team.deployer: GRANT team TO deployer;" {
		t.Errorf("got %v, want the membership alone", got)
	}

	// Before PostgreSQL 16 a name alone still means a plain grant: no ADMIN.
	current := target()
	current.Memberships = []*ir.RoleMembership{
		{Role: "team", Member: "bob", Admin: true, Inherit: true, Set: true},
	}
	_, last, err := GenerateClusterMigration(&ir.ClusterConfig{Roles: map[string]ir.RoleConfig{"team": {Members: []ir.MembershipConfig{{Role: "bob"}}}}}, current)
	if got := roleTestSQL(last); err != nil || len(got) != 1 || got[0] != "role.membership/alter team.bob: REVOKE ADMIN OPTION FOR team FROM bob;" {
		t.Errorf("got %v, %v, want ADMIN revoked", got, err)
	}
}

// A member entry describes the whole grant. Options it leaves out are those
// of a plain GRANT role TO member, and any other value on the target is drift.
func TestMembershipPlainGrantDefaults(t *testing.T) {
	no := false
	config := &ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
		"team": {Members: []ir.MembershipConfig{
			{Role: "plain"}, {Role: "admin"}, {Role: "dead"}, {Role: "loner"}, {Role: "quiet"},
			{Role: "keeper", Admin: new(true)}, {Role: "creator"}, {Role: "maker"},
		}},
		// A managed member's INHERIT comes from its section.
		"quiet": {Inherit: &no},
	}}
	current := &ir.Cluster{
		Roles: map[string]*ir.Role{
			"team":  {Name: "team", Inherit: true, ConnectionLimit: -1},
			"quiet": {Name: "quiet", ConnectionLimit: -1},
		},
		Existing: map[string]bool{"plain": true, "admin": true, "dead": true, "loner": true, "keeper": true, "creator": true, "maker": true},
		// An external member's INHERIT comes from the target.
		ExternalNoInherit:  []string{"loner"},
		BootstrapSuperuser: "postgres", MultipleGrantors: true,
		Memberships: []*ir.RoleMembership{
			{Role: "team", Member: "plain", Grantor: "postgres", Inherit: true, Set: true},
			{Role: "team", Member: "admin", Grantor: "postgres", Admin: true, Inherit: true, Set: true},
			{Role: "team", Member: "dead", Grantor: "postgres"},
			{Role: "team", Member: "loner", Grantor: "postgres", Inherit: true, Set: true},
			{Role: "team", Member: "quiet", Grantor: "postgres", Inherit: true, Set: true},
			{Role: "team", Member: "keeper", Grantor: "postgres", Admin: true, Inherit: true, Set: true},
			// Only the protected creator grant: the access grant is missing.
			{Role: "team", Member: "creator", Grantor: "postgres", Admin: true},
			// The creator grant and a plain grant of its own.
			{Role: "team", Member: "maker", Grantor: "postgres", Admin: true},
			{Role: "team", Member: "maker", Grantor: "maker", Inherit: true, Set: true},
		},
	}
	first, last, err := GenerateClusterMigration(config, current)
	if err != nil {
		t.Fatalf("GenerateClusterMigration() error = %v", err)
	}
	wantFirst := []string{
		"role.membership/create team.creator: GRANT team TO creator GRANTED BY creator;",
		"role.membership/alter team.dead: GRANT team TO dead WITH INHERIT TRUE, SET TRUE GRANTED BY postgres;",
	}
	if got := roleTestSQL(first); strings.Join(got, "\n") != strings.Join(wantFirst, "\n") {
		t.Errorf("first:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantFirst, "\n"))
	}
	wantLast := []string{
		"role.membership/alter team.admin: GRANT team TO admin WITH ADMIN FALSE GRANTED BY postgres;",
		"role.membership/alter team.loner: GRANT team TO loner WITH INHERIT FALSE GRANTED BY postgres;",
		"role.membership/alter team.quiet: GRANT team TO quiet WITH INHERIT FALSE GRANTED BY postgres;",
	}
	if got := roleTestSQL(last); strings.Join(got, "\n") != strings.Join(wantLast, "\n") {
		t.Errorf("last:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLast, "\n"))
	}
}

func TestIsConnectedRoleChange(t *testing.T) {
	tests := []struct {
		stepType, operation, path, role string
		want                            bool
	}{
		{"role", "alter", "deployer", "deployer", true},
		{"role", "alter", `"Deploy.Bot"`, "Deploy.Bot", true},
		{"role", "create", "deployer", "deployer", false},
		{"role", "alter", "other", "deployer", false},
		{"role.membership", "create", "team.deployer", "deployer", false},
		{"table", "alter", "deployer", "deployer", false},
	}
	for _, tt := range tests {
		if got := IsConnectedRoleChange(tt.stepType, tt.operation, tt.path, tt.role); got != tt.want {
			t.Errorf("IsConnectedRoleChange(%q, %q, %q, %q) = %v, want %v", tt.stepType, tt.operation, tt.path, tt.role, got, tt.want)
		}
	}
}

func TestRoleStepTypesRoundTrip(t *testing.T) {
	for _, stepType := range []DiffType{DiffTypeRole, DiffTypeRoleMembership, DiffTypeDatabaseOwner} {
		data, err := stepType.MarshalJSON()
		if err != nil {
			t.Fatalf("MarshalJSON(%v) error = %v", stepType, err)
		}
		var back DiffType
		if err := back.UnmarshalJSON(data); err != nil || back != stepType {
			t.Errorf("%s does not round trip: got %v, %v", data, back, err)
		}
	}
}

func TestMembershipOptionsCreatorGrant(t *testing.T) {
	member := ir.MembershipConfig{Role: "creator", Admin: new(true), Inherit: new(true)}
	config := &ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
		"team": {Members: []ir.MembershipConfig{member}},
	}}
	current := &ir.Cluster{
		Roles:              map[string]*ir.Role{"team": {Name: "team", Inherit: true, ConnectionLimit: -1}},
		Existing:           map[string]bool{"creator": true},
		BootstrapSuperuser: "postgres", MultipleGrantors: true,
		Memberships: []*ir.RoleMembership{
			{Role: "team", Member: "creator", Grantor: "postgres", Admin: true},
		},
	}
	// The creator's grant counts towards ADMIN but must never be edited:
	// access comes from a separate grant, made in the creator's name.
	first, last, err := GenerateClusterMigration(config, current)
	const create = "role.membership/create team.creator: GRANT team TO creator WITH INHERIT TRUE GRANTED BY creator;"
	if got := roleTestSQL(first); err != nil || len(got) != 1 || got[0] != create || len(last) != 0 {
		t.Fatalf("expected a separate grant, got %v %v, %v", got, roleTestSQL(last), err)
	}
	current.Memberships = append(current.Memberships,
		&ir.RoleMembership{Role: "team", Member: "creator", Grantor: "creator", Set: true})
	first, last, err = GenerateClusterMigration(config, current)
	const want = "role.membership/alter team.creator: GRANT team TO creator WITH INHERIT TRUE GRANTED BY creator;"
	if got := roleTestSQL(first); err != nil || len(got) != 1 || got[0] != want || len(last) != 0 {
		t.Fatalf("expected to change only the separate grant, got %v %v, %v", got, roleTestSQL(last), err)
	}
	config.Roles["team"].Members[0].Admin = new(false)
	if _, _, err := GenerateClusterMigration(config, current); err == nil || !strings.Contains(err.Error(), "creator ADMIN") {
		t.Fatalf("expected to preserve creator ADMIN, got %v", err)
	}
}

// member_of is the complete list of roles without a section that a managed
// role is directly in. The grants are steps of the same kind as members.
func TestMemberOf(t *testing.T) {
	no := false
	config := &ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
		"app_reporting": {MemberOf: []ir.MembershipConfig{{Role: "pg_read_all_data"}, {Role: "analytics", Set: &no}}},
		// Omitted means none.
		"app_job":  {},
		"app_team": {Members: []ir.MembershipConfig{{Role: "app_reporting"}}},
	}}
	target := func() *ir.Cluster {
		role := func(name string) *ir.Role { return &ir.Role{Name: name, Inherit: true, ConnectionLimit: -1} }
		return &ir.Cluster{
			Roles: map[string]*ir.Role{"app_reporting": role("app_reporting"), "app_job": role("app_job"), "app_team": role("app_team")},
			Memberships: []*ir.RoleMembership{
				{Role: "analytics", Member: "app_reporting", Grantor: "postgres", Inherit: true, Set: true},
				{Role: "app_team", Member: "app_reporting", Grantor: "postgres", Inherit: true, Set: true},
				{Role: "pg_write_all_data", Member: "app_job", Grantor: "dba", Inherit: true, Set: true},
			},
			Existing: map[string]bool{"app_reporting": true, "app_job": true, "app_team": true,
				"pg_read_all_data": true, "analytics": true},
			CurrentUser: "postgres", CurrentUserSuperuser: true,
			BootstrapSuperuser: "postgres", MultipleGrantors: true,
		}
	}
	first, last, err := GenerateClusterMigration(config, target())
	if err != nil {
		t.Fatal(err)
	}
	wantFirst := []string{`role.membership/create pg_read_all_data.app_reporting: GRANT pg_read_all_data TO app_reporting;`}
	if got := roleTestSQL(first); strings.Join(got, "\n") != strings.Join(wantFirst, "\n") {
		t.Errorf("first:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantFirst, "\n"))
	}
	wantLast := []string{
		`role.membership/drop pg_write_all_data.app_job: REVOKE pg_write_all_data FROM app_job GRANTED BY dba;`,
		`role.membership/alter analytics.app_reporting: GRANT analytics TO app_reporting WITH SET FALSE GRANTED BY postgres;`,
	}
	if got := roleTestSQL(last); strings.Join(got, "\n") != strings.Join(wantLast, "\n") {
		t.Errorf("last:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLast, "\n"))
	}

	// The role has no section to create it.
	current := target()
	delete(current.Existing, "pg_read_all_data")
	wantMissing := "role pg_read_all_data is named in a membership under [cluster] in pgschema.toml but does not exist on the target database; " +
		"create it on the target first, or add a [cluster.roles] section for it in pgschema.toml, see https://www.pgschema.com/docs/cli/roles-memberships"
	if _, _, err := GenerateClusterMigration(config, current); err == nil || err.Error() != wantMissing {
		t.Errorf("missing role: got %v", err)
	}

	// A grant the managed role made in that role is not pgschema's to
	// revoke, and PostgreSQL keeps the administrator while it exists.
	current = target()
	current.Memberships = append(current.Memberships,
		&ir.RoleMembership{Role: "analytics", Member: "app_job", Grantor: "postgres", Admin: true, Inherit: true, Set: true})
	current.Dependents = []*ir.RoleMembership{{Role: "analytics", Member: "outsider", Grantor: "app_job", Inherit: true, Set: true}}
	if _, _, err := GenerateClusterMigration(config, current); err == nil || !strings.Contains(err.Error(), "cannot revoke analytics from app_job: the grant to outsider depends") {
		t.Errorf("dependent grant: got %v", err)
	}

	// The current role is not taken for the creator of a role that exists.
	current = target()
	current.CurrentUser, current.CurrentUserSuperuser = "app_job", false
	config.Roles["app_job"] = ir.RoleConfig{MemberOf: []ir.MembershipConfig{{Role: "analytics", Admin: new(true)}}}
	first, _, err = GenerateClusterMigration(config, current)
	const admin = `role.membership/create analytics.app_job: GRANT analytics TO app_job WITH ADMIN TRUE;`
	if got := roleTestSQL(first); err != nil || len(got) != 2 || got[0] != admin {
		t.Errorf("administrator of an existing role: got %v, %v", got, err)
	}
}

// The creator's protected grant keeps ADMIN on the pair whatever the entry
// says, so ADMIN from another grantor is not drift, and the grants the
// creator made keep their administrator.
func TestMembershipCreatorExtraAdmin(t *testing.T) {
	config := &ir.ClusterConfig{Roles: map[string]ir.RoleConfig{
		"team": {Members: []ir.MembershipConfig{{Role: "creator"}, {Role: "dependent"}}},
	}}
	current := &ir.Cluster{
		Roles:              map[string]*ir.Role{"team": {Name: "team", Inherit: true, ConnectionLimit: -1}},
		Existing:           map[string]bool{"creator": true, "dependent": true},
		BootstrapSuperuser: "postgres", MultipleGrantors: true,
		Memberships: []*ir.RoleMembership{
			{Role: "team", Member: "creator", Grantor: "dba", Admin: true, Inherit: true, Set: true},
			{Role: "team", Member: "creator", Grantor: "postgres", Admin: true},
			{Role: "team", Member: "dependent", Grantor: "creator", Inherit: true, Set: true},
		},
	}
	first, last, err := GenerateClusterMigration(config, current)
	if err != nil || len(first) != 0 || len(last) != 0 {
		t.Fatalf("expected no change, got %v %v, %v", roleTestSQL(first), roleTestSQL(last), err)
	}
	// Other options on that grant are still compared.
	current.Memberships[0].Set = false
	first, last, err = GenerateClusterMigration(config, current)
	const want = "role.membership/alter team.creator: GRANT team TO creator WITH SET TRUE GRANTED BY dba;"
	if got := roleTestSQL(first); err != nil || len(got) != 1 || got[0] != want || len(last) != 0 {
		t.Fatalf("expected only SET to change, got %v %v, %v", got, roleTestSQL(last), err)
	}
}
