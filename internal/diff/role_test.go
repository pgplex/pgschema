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
		// Declared absent: one exists, one is already gone
		"app_legacy": {State: ir.RoleStateAbsent},
		"app_gone":   {State: ir.RoleStateAbsent},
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
			// Remove the old member after schema changes, before retiring it.
			{Role: "app_runtime", Member: "app_legacy", Grantor: "dba", Inherit: true},
			// A role without a section keeps its grants to managed roles.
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
		`role/drop app_legacy: DROP ROLE app_legacy;`,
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
		name        string
		roles       map[string]ir.RoleConfig
		memberships []*ir.RoleMembership
		want        string
	}{
		{
			name:  "the bootstrap superuser",
			roles: map[string]ir.RoleConfig{"postgres": {}},
			want:  "cannot be managed",
		},
		{
			name:  "invalid deadline supplied directly to planner",
			roles: map[string]ir.RoleConfig{"team": {ValidUntil: new("infinity' LOGIN")}},
			want:  "cluster.roles.team: valid_until",
		},
		{
			name:  "changing only the active role password expiry",
			roles: map[string]ir.RoleConfig{"deployer": {Login: &yes, ValidUntil: new("2030-01-01T00:00:00Z")}},
			want:  "which is the role running it",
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
			name:  "dropping the connected role",
			roles: map[string]ir.RoleConfig{"deployer": {State: ir.RoleStateAbsent}},
			want:  "would drop role deployer, which is the role running it",
		},
		{
			name:  "a member that neither exists nor is declared",
			roles: map[string]ir.RoleConfig{"team": {Members: []ir.MembershipConfig{{Role: "nobody"}}}},
			want:  "role nobody is named in a membership",
		},
		{
			name:        "a membership with neither INHERIT nor SET",
			roles:       map[string]ir.RoleConfig{"team": {Members: []ir.MembershipConfig{{Role: "bob"}}}},
			memberships: []*ir.RoleMembership{{Role: "team", Member: "bob", Grantor: "postgres", Admin: true}},
			want:        "granted by postgres, but without INHERIT or SET, so bob cannot use the role",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := target()
			current.Memberships = tt.memberships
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

	// One usable row is enough, whatever the others are.
	current := target()
	current.Memberships = []*ir.RoleMembership{
		{Role: "team", Member: "bob", Grantor: "postgres", Admin: true},
		{Role: "team", Member: "bob", Grantor: "deployer", Set: true},
	}
	first, _, err = GenerateClusterMigration(&ir.ClusterConfig{Roles: map[string]ir.RoleConfig{"team": {Members: []ir.MembershipConfig{{Role: "bob"}}}}}, current)
	if err != nil || len(first) != 0 {
		t.Errorf("got %v, %v, want nothing to do", roleTestSQL(first), err)
	}
}

func TestIsConnectedRoleChange(t *testing.T) {
	tests := []struct {
		stepType, operation, path, role string
		want                            bool
	}{
		{"role", "alter", "deployer", "deployer", true},
		{"role", "drop", `"Deploy.Bot"`, "Deploy.Bot", true},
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
	// The creator's grant counts towards ADMIN but must never be edited.
	if _, _, err := GenerateClusterMigration(config, current); err == nil || !strings.Contains(err.Error(), "separate membership") {
		t.Fatalf("expected to need a separate grant, got %v", err)
	}
	current.Memberships = append(current.Memberships,
		&ir.RoleMembership{Role: "team", Member: "creator", Grantor: "creator", Set: true})
	first, last, err := GenerateClusterMigration(config, current)
	const want = "role.membership/alter team.creator: GRANT team TO creator WITH INHERIT TRUE GRANTED BY creator;"
	if got := roleTestSQL(first); err != nil || len(got) != 1 || got[0] != want || len(last) != 0 {
		t.Fatalf("expected to change only the separate grant, got %v %v, %v", got, roleTestSQL(last), err)
	}
	config.Roles["team"].Members[0].Admin = new(false)
	if _, _, err := GenerateClusterMigration(config, current); err == nil || !strings.Contains(err.Error(), "creator ADMIN") {
		t.Fatalf("expected to preserve creator ADMIN, got %v", err)
	}
}
