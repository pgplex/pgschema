package util

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/spf13/cobra"
)

// writeConfig writes content to a pgschema.toml in a fresh temp directory and
// returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ConfigFileName)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}
	return path
}

func TestLoadConfig_FileNotExists(t *testing.T) {
	t.Chdir(t.TempDir())

	config, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig() should not error when file doesn't exist, got: %v", err)
	}
	if config == nil {
		t.Fatal("LoadConfig() should return an empty config when file doesn't exist")
	}
	if config.Ignore != nil {
		t.Errorf("LoadConfig() should leave Ignore nil when file doesn't exist, got %+v", config.Ignore)
	}
}

func TestLoadConfig_CurrentDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile(ConfigFileName, []byte("[ignore]\ntables = [\"temp_*\"]\n"), 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}

	config, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if !config.Ignore.ShouldIgnoreTable("temp_cache") {
		t.Error("temp_cache should be ignored")
	}
}

func TestLoadConfig_Ignore(t *testing.T) {
	path := writeConfig(t, `[ignore]
schemas = ["auth"]
tables = ["temp_*", "backup_*", "!backup_core"]
views = ["view_temp_*"]
functions = ["fn_test_*", "fn_debug_*"]
procedures = ["sp_temp_*"]
aggregates = ["agg_test_*"]
types = ["type_test_*"]
sequences = ["seq_temp_*"]
indexes = ["idx_temp_*"]
constraints = ["fk_temp_*"]
triggers = ["trg_temp_*"]
privileges = ["deploy_bot", "admin_*", "!admin_super"]
default_privileges = ["deploy_bot"]
`)

	config, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	want := &ir.IgnoreConfig{
		Schemas:           []string{"auth"},
		Tables:            []string{"temp_*", "backup_*", "!backup_core"},
		Views:             []string{"view_temp_*"},
		Functions:         []string{"fn_test_*", "fn_debug_*"},
		Procedures:        []string{"sp_temp_*"},
		Aggregates:        []string{"agg_test_*"},
		Types:             []string{"type_test_*"},
		Sequences:         []string{"seq_temp_*"},
		Indexes:           []string{"idx_temp_*"},
		Constraints:       []string{"fk_temp_*"},
		Triggers:          []string{"trg_temp_*"},
		Privileges:        []string{"deploy_bot", "admin_*", "!admin_super"},
		DefaultPrivileges: []string{"deploy_bot"},
	}
	if !reflect.DeepEqual(config.Ignore, want) {
		t.Errorf("Ignore = %+v, want %+v", config.Ignore, want)
	}

	// Patterns and negation are applied by the loaded config.
	if !config.Ignore.ShouldIgnorePrivilege("admin_role") {
		t.Error("admin_role should be ignored (matches admin_*)")
	}
	if config.Ignore.ShouldIgnorePrivilege("admin_super") {
		t.Error("admin_super should NOT be ignored (negation pattern)")
	}
	if !config.Ignore.ShouldIgnoreDefaultPrivilege("deploy_bot") {
		t.Error("deploy_bot default privilege should be ignored")
	}
	if config.Ignore.ShouldIgnoreDefaultPrivilege("app_reader") {
		t.Error("app_reader default privilege should NOT be ignored")
	}
}

func TestLoadConfig_PartialIgnore(t *testing.T) {
	path := writeConfig(t, `[ignore]
tables = ["temp_*"]

# Other object types are not listed
`)

	config, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	want := &ir.IgnoreConfig{Tables: []string{"temp_*"}}
	if !reflect.DeepEqual(config.Ignore, want) {
		t.Errorf("Ignore = %+v, want %+v", config.Ignore, want)
	}
}

func TestLoadConfig_Empty(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "empty file", content: ""},
		{name: "empty ignore table", content: "[ignore]\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := LoadConfig(writeConfig(t, tt.content))
			if err != nil {
				t.Fatalf("LoadConfig() should not error, got: %v", err)
			}
			if config == nil {
				t.Fatal("LoadConfig() returned nil config")
			}
			// Nothing is ignored, whether Ignore is nil or empty.
			if config.Ignore.ShouldIgnoreTable("users") {
				t.Error("users should NOT be ignored")
			}
		})
	}
}

func TestLoadConfig_Data(t *testing.T) {
	path := writeConfig(t, `[data]
tables = ["country", "tax_rate", "feature_flag", "ref_*"]
ignore_columns = ["updated_at", "feature_flag.enabled"]
`)

	config, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	want := &ir.DataConfig{
		Tables:        []string{"country", "tax_rate", "feature_flag", "ref_*"},
		IgnoreColumns: []string{"updated_at", "feature_flag.enabled"},
	}
	if !reflect.DeepEqual(config.Data, want) {
		t.Errorf("Data = %+v, want %+v", config.Data, want)
	}

	// The loaded config answers for tables and columns.
	if !config.Data.IsDataTable("ref_currency") {
		t.Error("ref_currency should be a data table (matches ref_*)")
	}
	if !config.Data.IgnoresColumn("feature_flag", "enabled") {
		t.Error("feature_flag.enabled should be an ignored column")
	}
}

func TestLoadConfig_NoData(t *testing.T) {
	config, err := LoadConfig(writeConfig(t, "[ignore]\ntables = [\"temp_*\"]\n"))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if config.Data != nil {
		t.Errorf("LoadConfig() should leave Data nil without a [data] table, got %+v", config.Data)
	}
	if config.Data.IsDataTable("country") {
		t.Error("country should NOT be a data table")
	}
}

// The syntax of [data] entries is checked when the file is loaded, so a bad
// entry stops the command instead of silently matching nothing.
func TestLoadConfig_InvalidData(t *testing.T) {
	path := writeConfig(t, "[data]\ntables = [\"country\"]\nignore_columns = [\"a.b.c\"]\n")

	config, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error for an invalid ignore_columns entry")
	}
	for _, want := range []string{path, `"a.b.c"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should mention %q", err.Error(), want)
		}
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config for an invalid ignore_columns entry")
	}
}

// A table listed by name under [data] must not be matched by [ignore] tables.
// It is a contradiction in the file itself, so it is found when the file is
// loaded, whatever tables a database has.
func TestLoadConfig_DataTableIgnored(t *testing.T) {
	rejected := map[string]string{
		"ignored by name":    "[data]\ntables = ['country']\n\n[ignore]\ntables = ['country']\n",
		"ignored by pattern": "[data]\ntables = ['ref_*', 'country']\n\n[ignore]\ntables = ['count*']\n",
	}
	for name, content := range rejected {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, content)
			config, err := LoadConfig(path)
			if err == nil {
				t.Fatal("LoadConfig() should return error for a table that is listed and ignored")
			}
			for _, want := range []string{path, `table "country"`, "[data] tables", "[ignore] tables", "cannot be both managed and ignored"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should mention %q", err.Error(), want)
				}
			}
			if config != nil {
				t.Error("LoadConfig() should return nil config")
			}
		})
	}

	accepted := map[string]string{
		// A pattern lists whatever [ignore] leaves.
		"listed by pattern": "[data]\ntables = ['count*']\n\n[ignore]\ntables = ['country']\n",
		// The "!" entry takes the table out of [data] again.
		"listed and excluded":   "[data]\ntables = ['country', '!country']\n\n[ignore]\ntables = ['country']\n",
		"excluded by a pattern": "[data]\ntables = ['country', '!count*']\n\n[ignore]\ntables = ['country']\n",
		// The "!" entry takes the table out of [ignore] again.
		"not ignored after all": "[data]\ntables = ['country']\n\n[ignore]\ntables = ['count*', '!country']\n",
		"another table ignored": "[data]\ntables = ['country']\n\n[ignore]\ntables = ['temp_*']\n",
		// [ignore] views is about views, not tables.
		"view of that name ignored": "[data]\ntables = ['country']\n\n[ignore]\nviews = ['country']\n",
		"no ignore table":           "[data]\ntables = ['country']\n",
		"no data table":             "[ignore]\ntables = ['country']\n",
	}
	for name, content := range accepted {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(writeConfig(t, content)); err != nil {
				t.Errorf("LoadConfig() error = %v", err)
			}
		})
	}
}

func TestLoadConfig_InvalidTOML(t *testing.T) {
	path := writeConfig(t, `[ignore
tables = ["temp_*"  # Missing closing brackets
`)

	config, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error for invalid TOML")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q should mention the file path %q", err.Error(), path)
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config for invalid TOML")
	}
}

func TestLoadConfig_UnknownKeys(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantKey string
	}{
		{
			name:    "misspelled object type",
			content: "[ignore]\nveiws = [\"batch_stack_v\"]\n",
			wantKey: "ignore.veiws",
		},
		{
			name:    "unknown table",
			content: "[ingore]\nviews = [\"batch_stack_v\"]\n",
			wantKey: "ingore",
		},
		{
			name:    "misspelled data key",
			content: "[data]\ntabels = [\"country\"]\n",
			wantKey: "data.tabels",
		},
		{
			// A .pgschemaignore renamed to pgschema.toml without rewriting it.
			name:    "legacy top-level section",
			content: "[views]\npatterns = [\"batch_stack_v\"]\n",
			wantKey: "views",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := LoadConfig(writeConfig(t, tt.content))
			if err == nil {
				t.Fatal("LoadConfig() should return error for unknown keys")
			}
			if !strings.Contains(err.Error(), tt.wantKey) {
				t.Errorf("error %q should mention %q", err.Error(), tt.wantKey)
			}
			if config != nil {
				t.Error("LoadConfig() should return nil config for unknown keys")
			}
		})
	}
}

// The opt-in that table storage parameters shipped behind is gone. A leftover
// key must say so, whatever its value: with false, the next plan would start
// to RESET settings without a word.
func TestLoadConfig_RemovedStorageParametersKey(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			config, err := LoadConfig(writeConfig(t, "manage_table_storage_parameters = "+value+"\n"))
			if err == nil {
				t.Fatal("LoadConfig() should return error for the removed key")
			}
			for _, want := range []string{"manage_table_storage_parameters", "no longer supported", "pgschema dump"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should mention %q", err.Error(), want)
				}
			}
			if config != nil {
				t.Error("LoadConfig() should return nil config for the removed key")
			}
		})
	}
}

// An object type written as a section instead of a list of patterns must fail
// rather than load with nothing ignored.
func TestLoadConfig_NestedSection(t *testing.T) {
	path := writeConfig(t, "[ignore.views]\npatterns = [\"batch_stack_v\"]\n")

	config, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error for [ignore.views] sections")
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config for [ignore.views] sections")
	}
}

// A failure to look up the config file other than "not found" must not be read
// as "no config": the command would then run without the ignore rules.
func TestLoadConfig_LookupError(t *testing.T) {
	// A regular file where the directory should be makes the lookup fail with
	// ENOTDIR on every platform, without depending on permissions.
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}

	config, err := LoadConfig(filepath.Join(notDir, ConfigFileName))
	if err == nil {
		t.Fatal("LoadConfig() should return error when the config lookup fails")
	}
	if !strings.Contains(err.Error(), ConfigFileName) {
		t.Errorf("error %q should mention %s", err.Error(), ConfigFileName)
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config when the config lookup fails")
	}
}

// A pgschema.toml symlink whose target is missing is a broken config, not an
// absent one: loading it as empty would drop every ignore rule.
func TestLoadConfig_DanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	if err := os.Symlink(filepath.Join(dir, "missing"), path); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	config, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error for a dangling pgschema.toml symlink")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q should mention the file path %q", err.Error(), path)
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config for a dangling pgschema.toml symlink")
	}
}

// A named config file replaces the default one instead of merging with it.
func TestLoadConfig_ExplicitPath(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile(ConfigFileName, []byte("[ignore]\ntables = [\"default_*\"]\n"), 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}
	path := filepath.Join(t.TempDir(), "fungi.toml")
	if err := os.WriteFile(path, []byte("[ignore]\ntables = [\"named_*\"]\n"), 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}

	config, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if !config.Ignore.ShouldIgnoreTable("named_table") {
		t.Error("named_table should be ignored by the named config")
	}
	if config.Ignore.ShouldIgnoreTable("default_table") {
		t.Error("default_table should NOT be ignored: pgschema.toml must not be read")
	}
}

// Unlike the default pgschema.toml, a file named explicitly must exist: running
// without its ignore rules would plan changes to the objects it hides.
func TestLoadConfig_ExplicitPathMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.toml")

	config, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error when the named file doesn't exist")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q should mention the file path %q", err.Error(), path)
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config when the named file doesn't exist")
	}
}

func TestConfigFileFromFlag(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr bool
	}{
		{name: "not set"},
		{name: "path", args: []string{"--config", "fungi.toml"}, want: "fungi.toml"},
		{name: "explicitly empty", args: []string{"--config", ""}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			AddConfigFlag(cmd)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatalf("ParseFlags() error = %v", err)
			}

			got, err := ConfigFileFromFlag(cmd)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ConfigFileFromFlag() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("ConfigFileFromFlag() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadConfig_SchemaOwner(t *testing.T) {
	config, err := LoadConfig(writeConfig(t, "[schema]\nowner = \"app_owner\"\n\n[ignore]\ntables = [\"temp_*\"]\n"))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := config.SchemaOwner(); got != "app_owner" {
		t.Errorf("SchemaOwner() = %q, want %q", got, "app_owner")
	}
	if config.Ignore == nil || len(config.Ignore.Tables) != 1 {
		t.Errorf("[ignore] next to [schema] was not loaded: %+v", config.Ignore)
	}

	// No [schema] table, or one without owner, leaves ownership unmanaged.
	for _, content := range []string{"", "[schema]\n", "[ignore]\ntables = [\"temp_*\"]\n"} {
		config, err := LoadConfig(writeConfig(t, content))
		if err != nil {
			t.Fatalf("LoadConfig(%q) error = %v", content, err)
		}
		if got := config.SchemaOwner(); got != "" {
			t.Errorf("SchemaOwner() for %q = %q, want empty", content, got)
		}
	}
}

func TestLoadConfig_SchemaOwnerInvalid(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "empty owner", content: "[schema]\nowner = \"\"\n", want: "schema.owner"},
		{name: "empty database owner", content: "[database]\nowner = \"\"\n", want: "database.owner"},
		{name: "misspelt database key", content: "[database]\nowenr = \"app_owner\"\n", want: "database.owenr"},
		{name: "misspelt key", content: "[schema]\nowenr = \"app_owner\"\n", want: "schema.owenr"},
		{name: "owner at the top level", content: "owner = \"app_owner\"\n", want: "owner"},
		{name: "owner of the wrong type", content: "[schema]\nowner = [\"app_owner\"]\n", want: "owner"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := LoadConfig(writeConfig(t, tt.content))
			if err == nil {
				t.Fatalf("LoadConfig() should fail, got %+v", config)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q should mention %q", err.Error(), tt.want)
			}
		})
	}
}

func TestLoadConfig_Cluster(t *testing.T) {
	config, err := LoadConfig(writeConfig(t, `
[cluster.roles.app_owner]
members = ["deploy_bot"]

[cluster.roles.app_runtime]
members = ["app_reporting", "app_login"]

[cluster.roles.app_reporting]
login = true
connection_limit = 5

[cluster.roles.app_legacy]
state = "absent"

[cluster.roles."Mixed.Case"]
inherit = false

[schema]
owner = "app_owner"
`))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	cluster := config.Cluster
	if got := strings.Join(cluster.RoleNames(), ","); got != "Mixed.Case,app_legacy,app_owner,app_reporting,app_runtime" {
		t.Errorf("RoleNames() = %s", got)
	}
	// An empty key list is still a section: the role exists.
	if !cluster.Creates("app_owner") || cluster.Creates("deploy_bot") || cluster.Creates("app_legacy") {
		t.Errorf("Creates() is true for exactly the roles declared present")
	}
	if !cluster.Retires("app_legacy") || cluster.Retires("app_owner") {
		t.Errorf("Retires() is true for exactly the roles declared absent")
	}
	reporting := cluster.Roles["app_reporting"]
	if reporting.Login == nil || !*reporting.Login || reporting.ConnectionLimit == nil || *reporting.ConnectionLimit != 5 {
		t.Errorf("app_reporting = %+v, want login and connection_limit 5", reporting)
	}
	if reporting.Superuser != nil || reporting.Inherit != nil {
		t.Errorf("a key that is not written stays unset, got %+v", reporting)
	}
	if inherit := cluster.Roles["Mixed.Case"].Inherit; inherit == nil || *inherit {
		t.Errorf("a key written as false is set to false")
	}
	var pairs []string
	for _, pair := range cluster.Memberships() {
		pairs = append(pairs, pair.Member+"->"+pair.Role)
	}
	want := "deploy_bot->app_owner,app_login->app_runtime,app_reporting->app_runtime"
	if got := strings.Join(pairs, ","); got != want {
		t.Errorf("Memberships() = %s, want %s", got, want)
	}

	// Without the table, roles are not managed.
	plain, err := LoadConfig(writeConfig(t, "[ignore]\ntables = [\"temp_*\"]\n"))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if plain.Cluster != nil || plain.Cluster.Creates("app_owner") || len(plain.Cluster.Memberships()) != 0 {
		t.Errorf("Cluster = %+v, want nil", plain.Cluster)
	}
}

// Duplicate names declare a single membership.
func TestLoadConfig_ClusterMembershipDeclaredTwice(t *testing.T) {
	config, err := LoadConfig(writeConfig(t, `
[cluster.roles.team]
members = ["bob", "bob"]

`))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if pairs := config.Cluster.Memberships(); len(pairs) != 1 || pairs[0].Role != "team" || pairs[0].Member != "bob" {
		t.Errorf("Memberships() = %+v, want bob in team once", pairs)
	}
}

func TestLoadConfig_ClusterMembershipOptions(t *testing.T) {
	config, err := LoadConfig(writeConfig(t, `
[cluster.roles."App.Team"]
members = [
  "reader",
  { role = "Mixed.Login", admin = false, inherit = true, set = false },
  { role = "writer", set = false },
  { role = "reader" },
  { role = "Mixed.Login", set = false, inherit = true, admin = false },
  { role = "admin", admin = true, inherit = false, set = false },
]
`))
	if err != nil {
		t.Fatal(err)
	}
	pair := func(member string) ir.RoleMembershipPair {
		return ir.RoleMembershipPair{Role: "App.Team", Member: member}
	}
	pairs := []ir.RoleMembershipPair{pair("Mixed.Login"), pair("admin"), pair("reader"), pair("writer")}
	if got := config.Cluster.Memberships(); !reflect.DeepEqual(got, pairs) {
		t.Errorf("Memberships() = %+v, want %+v", got, pairs)
	}
	yes, no := true, false
	options := map[ir.RoleMembershipPair]ir.MembershipConfig{
		pair("Mixed.Login"): {Role: "Mixed.Login", Admin: &no, Inherit: &yes, Set: &no},
		pair("admin"):       {Role: "admin", Admin: &yes, Inherit: &no, Set: &no},
		pair("writer"):      {Role: "writer", Set: &no},
	}
	if got := config.Cluster.MembershipOptions(); !reflect.DeepEqual(got, options) {
		t.Errorf("MembershipOptions() = %+v, want %+v", got, options)
	}
}

func TestLoadConfig_ClusterInvalidMembershipOptions(t *testing.T) {
	for _, tt := range []struct{ members, want string }{
		{`[1]`, "role name or a table"},
		{`[{ admin = true }]`, "string role"},
		{`[{ role = false }]`, "string role"},
		{`[{ role = " " }]`, "empty role name"},
		{`[{ role = "bob", set = "false" }]`, "must be a boolean"},
		{`[{ role = "bob", adimn = true }]`, `unknown key "adimn"`},
		{`[{ role = "app", inherit = false }]`, "names the role itself"},
		{`[{ role = "old", inherit = false }]`, "cluster.roles.old declares absent"},
		{`[{ role = "pg_database_owner", admin = true }]`, "membership is implicit"},
		{`["bob", { role = "bob", admin = false }]`, "conflicting membership options"},
		{`[{ role = "bob", inherit = true }, { role = "bob", inherit = false }]`, "conflicting membership options"},
		{`[{ role = "bob", admin = false }, { role = "bob", set = false }]`, "conflicting membership options"},
	} {
		t.Run(tt.members, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, "[cluster.roles.old]\nstate = 'absent'\n[cluster.roles.app]\nmembers = "+tt.members))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("LoadConfig() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLoadConfig_ClusterInvalid(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "unknown state", content: "[cluster.roles.app]\nstate = \"gone\"\n", want: `state is "gone"`},
		{name: "absent with an attribute", content: "[cluster.roles.app]\nstate = \"absent\"\nlogin = false\n", want: "cannot have other keys"},
		{name: "absent with members", content: "[cluster.roles.app]\nstate = \"absent\"\nmembers = []\n", want: "cannot have other keys"},
		{name: "reserved name", content: "[cluster.roles.pg_monitor]\n", want: `"pg_"`},
		{name: "public grantee", content: "[cluster.roles.public]\n", want: "reserved by PostgreSQL"},
		{name: "reserved none", content: "[cluster.roles.none]\n", want: "reserved by PostgreSQL"},
		{name: "implicit membership", content: "[cluster.roles.app]\nmembers = [\"pg_database_owner\"]\n", want: "membership is implicit"},
		{name: "indirect membership cycle", content: "[cluster.roles.a]\nmembers = [\"b\"]\n[cluster.roles.b]\nmembers = [\"c\"]\n[cluster.roles.c]\nmembers = [\"a\"]\n", want: "membership cycle"},
		{name: "connection limit overflow", content: "[cluster.roles.app]\nconnection_limit = 2147483648\n", want: "connection_limit is 2147483648"},
		{name: "reserved name declared absent", content: "[cluster.roles.pg_monitor]\nstate = \"absent\"\n", want: `"pg_"`},
		{name: "member being retired", content: "[cluster.roles.app]\nmembers = [\"old\"]\n[cluster.roles.old]\nstate = \"absent\"\n", want: "cluster.roles.old declares absent"},
		{name: "removed member_of", content: "[cluster.roles.app]\nmember_of = [\"old\"]\n", want: "use members on the granted role"},
		{name: "database owner being retired", content: "[database]\nowner = \"old\"\n[cluster.roles.old]\nstate = \"absent\"\n", want: "database.owner names old"},
		{name: "owner being retired", content: "[schema]\nowner = \"old\"\n[cluster.roles.old]\nstate = \"absent\"\n", want: "schema.owner names old"},
		{name: "member of itself", content: "[cluster.roles.app]\nmembers = [\"app\"]\n", want: "names the role itself"},
		{name: "empty member", content: "[cluster.roles.app]\nmembers = [\"\"]\n", want: "empty role name"},
		{name: "connection limit below -1", content: "[cluster.roles.app]\nconnection_limit = -2\n", want: "connection_limit is -2"},
		{name: "password", content: "[cluster.roles.app]\npassword = \"secret\"\n", want: "cluster.roles.app.password"},
		{name: "misspelt key", content: "[cluster.roles.app]\nlogn = true\n", want: "cluster.roles.app.logn"},
		{name: "attribute of the wrong type", content: "[cluster.roles.app]\nlogin = \"yes\"\n", want: "login"},
		{name: "role outside roles", content: "[cluster.app]\nlogin = true\n", want: "cluster.app"},
		{name: "blank creator", content: "[database]\ndefault_privileges = [' ']", want: "creator role name"},
		{name: "retiring creator", content: "[database]\ndefault_privileges = ['old']\n[cluster.roles.old]\nstate = 'absent'", want: "database.default_privileges names old"},
		{name: "database default privileges", content: "[database.default_privileges]\n", want: "database.default_privileges"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := LoadConfig(writeConfig(t, tt.content))
			if err == nil {
				t.Fatalf("LoadConfig() should fail, got %+v", config)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q should mention %q", err.Error(), tt.want)
			}
		})
	}
}

func TestLoadConfig_DatabaseOwner(t *testing.T) {
	tests := []struct{ name, content, database, schema string }{
		{name: "set", content: "[database]\nowner = \"db_owner\"\n", database: "db_owner"},
		{name: "beside the schema owner", content: "[database]\nowner = \"db_owner\"\n[schema]\nowner = \"app_owner\"\n", database: "db_owner", schema: "app_owner"},
		{name: "empty table", content: "[database]\n"},
		{name: "no table", content: "[schema]\nowner = \"app_owner\"\n", schema: "app_owner"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := LoadConfig(writeConfig(t, tt.content))
			if err != nil {
				t.Fatalf("LoadConfig() error = %v", err)
			}
			if config.DatabaseOwner() != tt.database || config.SchemaOwner() != tt.schema {
				t.Errorf("owners = %q, %q, want %q, %q", config.DatabaseOwner(), config.SchemaOwner(), tt.database, tt.schema)
			}
		})
	}
}

func TestLoadConfig_DatabaseDefaultPrivileges(t *testing.T) {
	config, err := LoadConfig(writeConfig(t, `[database]
default_privileges = ["reporting", "app_owner", "reporting"]`))
	if err != nil {
		t.Fatal(err)
	}
	if config.DatabaseOwner() != "" || !reflect.DeepEqual(config.DefaultPrivilegeCreators(), []string{"app_owner", "reporting"}) {
		t.Fatalf("unexpected database configuration: %+v", config.Database)
	}
}

func TestLoadConfig_RoleValidity(t *testing.T) {
	const prefix = "[cluster.roles.app]\nvalid_until = "
	for _, tt := range []struct{ value, want string }{
		{"2030-01-01T00:00:00Z", "2030-01-01T00:00:00Z"},
		{"2030-01-01T01:00:00.120000+02:00", "2029-12-31T23:00:00.12Z"},
		{"infinity", "infinity"},
		{"-infinity", "-infinity"},
	} {
		config, err := LoadConfig(writeConfig(t, prefix+"'"+tt.value+"'"))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := config.Cluster.Roles["app"].PasswordExpiry(); err != nil || got != tt.want {
			t.Errorf("valid_until %q got %q, %v, want %q", tt.value, got, err, tt.want)
		}
	}

	for _, value := range []string{
		"''", "true", "'now'", "'tomorrow'", "'2030-01-01'", "'2030-01-01T00:00:00'",
		"'2030-02-29T00:00:00Z'", "'2030-01-01T00:00:00.1234567Z'",
		"'2030-01-01T00:00:00+24:00'", "'2030-01-01T00:00:00-01:60'",
		"'0001-01-01T00:00:00+01:00'", "'9999-12-31T23:59:59-01:00'",
		`"infinity' LOGIN"`,
	} {
		_, err := LoadConfig(writeConfig(t, prefix+value))
		if err == nil || !strings.Contains(err.Error(), "valid_until") {
			t.Errorf("valid_until = %s, want a validation error, got %v", value, err)
		}
	}
	_, err := LoadConfig(writeConfig(t, prefix+"'infinity'\nstate = 'absent'"))
	if err == nil || !strings.Contains(err.Error(), "cannot have other keys") {
		t.Errorf("expected to reject valid_until on an absent role, got %v", err)
	}
}
