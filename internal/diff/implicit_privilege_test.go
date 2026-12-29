package diff

import (
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func TestGlobalDefaultsAndObjectPrivileges(t *testing.T) {
	defaults := &ir.Database{DefaultPrivileges: &ir.GlobalDefaults{Creators: map[string]bool{"creator": true}}}
	defaults.DefaultPrivileges.SetChanges(map[ir.GlobalDefaultKey]ir.DefaultAccess{
		{Creator: "creator", ObjectType: "TABLES", Grantee: "reader", Privilege: "SELECT"}: ir.DefaultGrant,
		{Creator: "creator", ObjectType: "FUNCTIONS", Privilege: "EXECUTE"}:                ir.DefaultNone,
		{Creator: "creator", ObjectType: "TYPES", Privilege: "USAGE"}:                      ir.DefaultNone,
	}, nil)
	current, desired := ir.NewIR(), ir.NewIR()
	old, want := &ir.Schema{Name: "public"}, &ir.Schema{Name: "public"}
	current.Schemas["public"], desired.Schemas["public"] = old, want
	desired.Database = defaults
	plan := func() string { return strings.TrimSpace(migrationSQL(GenerateMigration(current, desired, "public"))) }

	old.RevokedDefaultPrivileges = []*ir.RevokedDefaultPrivilege{
		{ObjectType: ir.PrivilegeObjectTypeFunction, ObjectName: "f()", Privileges: []string{"EXECUTE"}},
		{ObjectType: ir.PrivilegeObjectTypeProcedure, ObjectName: "p()", Privileges: []string{"EXECUTE"}},
		{ObjectType: ir.PrivilegeObjectTypeType, ObjectName: "color", Privileges: []string{"USAGE"}},
	}
	// A newly declared default must neither restore PUBLIC nor excuse
	// an existing grant that the default could not yet have made.
	old.Privileges = []*ir.Privilege{{
		Owner: "creator", ObjectType: ir.PrivilegeObjectTypeTable, ObjectName: "item", Grantee: "reader", Privileges: []string{"SELECT"},
	}}
	require.Equal(t, "REVOKE SELECT ON TABLE item FROM reader;", plan())
	current.Database = defaults
	require.Empty(t, plan())
	old.Privileges[0].Owner = "another_creator"
	require.Equal(t, "REVOKE SELECT ON TABLE item FROM reader;", plan())
	old.Privileges[0].Owner = "creator"

	// PostgreSQL combines implicit and explicit access into the same ACL.
	old.Privileges[0].Privileges = []string{"SELECT", "UPDATE", "INSERT"}
	want.Privileges = []*ir.Privilege{{
		ObjectType: ir.PrivilegeObjectTypeTable, ObjectName: "item", Grantee: "reader", Privileges: []string{"INSERT"},
	}}
	require.Equal(t, "REVOKE UPDATE ON TABLE item FROM reader;", plan())
	require.Equal(t, []string{"SELECT", "UPDATE", "INSERT"}, old.Privileges[0].Privileges)

	// An explicit grant still applies if another role created the table.
	old.Privileges = nil
	want.Privileges[0].Privileges = []string{"SELECT"}
	require.Equal(t, "GRANT SELECT ON TABLE item TO reader;", plan())
	old.Privileges = want.Privileges
	require.Empty(t, plan())
	grantable := *want.Privileges[0]
	grantable.WithGrantOption = true
	want.Privileges = []*ir.Privilege{&grantable}
	require.Equal(t, "GRANT SELECT ON TABLE item TO reader WITH GRANT OPTION;", plan())

	// A schema-scoped default is a separate privilege even for the same
	// creator, object class and grantee.
	want.Privileges = old.Privileges
	want.DefaultPrivileges = []*ir.DefaultPrivilege{{
		OwnerRole: "creator", ObjectType: ir.DefaultPrivilegeObjectTypeTables, Grantee: "reader", Privileges: []string{"SELECT"},
	}}
	require.Equal(t, "ALTER DEFAULT PRIVILEGES FOR ROLE creator IN SCHEMA public GRANT SELECT ON TABLES TO reader;", plan())

	desired.Database = nil
	require.Contains(t, plan(), "GRANT EXECUTE ON FUNCTION f() TO PUBLIC;")
}
