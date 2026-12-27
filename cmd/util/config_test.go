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

// A .pgschemaignore renamed to pgschema.toml with only the section headers
// prefixed must fail rather than load with nothing ignored.
func TestLoadConfig_LegacyNestedSection(t *testing.T) {
	path := writeConfig(t, "[ignore.views]\npatterns = [\"batch_stack_v\"]\n")

	config, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error for [ignore.views] sections")
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config for [ignore.views] sections")
	}
}

// A leftover .pgschemaignore must stop the command: skipping it silently would
// turn every previously ignored object into a planned change.
func TestLoadConfig_LegacyIgnoreFile(t *testing.T) {
	tests := []struct {
		name       string
		withConfig bool
	}{
		{name: "legacy file only"},
		{name: "legacy file next to pgschema.toml", withConfig: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			legacyPath := filepath.Join(dir, ".pgschemaignore")
			if err := os.WriteFile(legacyPath, []byte("[tables]\npatterns = [\"temp_*\"]\n"), 0644); err != nil {
				t.Fatalf("Failed to write test file: %v", err)
			}
			configPath := filepath.Join(dir, ConfigFileName)
			if tt.withConfig {
				if err := os.WriteFile(configPath, []byte("[ignore]\ntables = [\"temp_*\"]\n"), 0644); err != nil {
					t.Fatalf("Failed to write test file: %v", err)
				}
			}

			config, err := LoadConfig(configPath)
			if err == nil {
				t.Fatal("LoadConfig() should return error when .pgschemaignore exists")
			}
			for _, want := range []string{legacyPath, "no longer supported as of pgschema 2.0.0", "[ignore]", ConfigFileName} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should mention %q", err.Error(), want)
				}
			}
			if config != nil {
				t.Error("LoadConfig() should return nil config when .pgschemaignore exists")
			}
		})
	}
}

// The guard looks at the .pgschemaignore entry itself, so a symlink whose
// target is missing still counts as a leftover file.
func TestLoadConfig_LegacyIgnoreFileDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, ".pgschemaignore")
	if err := os.Symlink(filepath.Join(dir, "missing"), legacyPath); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	config, err := LoadConfig(filepath.Join(dir, ConfigFileName))
	if err == nil {
		t.Fatal("LoadConfig() should return error for a dangling .pgschemaignore symlink")
	}
	if !strings.Contains(err.Error(), "no longer supported") {
		t.Errorf("error %q should be the migration error", err.Error())
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config for a dangling .pgschemaignore symlink")
	}
}

// A failure to look up .pgschemaignore other than "not found" must not be read
// as "no legacy file": the command would then run without the ignore rules.
func TestLoadConfig_LegacyIgnoreFileLookupError(t *testing.T) {
	// A regular file where the directory should be makes the lookup fail with
	// ENOTDIR on every platform, without depending on permissions.
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}

	config, err := LoadConfig(filepath.Join(notDir, ConfigFileName))
	if err == nil {
		t.Fatal("LoadConfig() should return error when the .pgschemaignore lookup fails")
	}
	if !strings.Contains(err.Error(), ".pgschemaignore") {
		t.Errorf("error %q should mention .pgschemaignore", err.Error())
	}
	if config != nil {
		t.Error("LoadConfig() should return nil config when the .pgschemaignore lookup fails")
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

// The .pgschemaignore check must look in the directory the OS reads the config
// from. Cleaning "link/.." lexically would check the wrong one.
func TestLoadConfig_LegacyIgnoreFileThroughSymlink(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Join("conf", "subdir"), 0755); err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	if err := os.Symlink(filepath.Join("conf", "subdir"), "link"); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	for _, name := range []string{"fungi.toml", ".pgschemaignore"} {
		if err := os.WriteFile(filepath.Join("conf", name), nil, 0644); err != nil {
			t.Fatalf("Failed to write test file: %v", err)
		}
	}

	// Not filepath.Join, which would clean the path.
	_, err := LoadConfig("link/../fungi.toml")
	if err == nil {
		t.Fatal("LoadConfig() should return error for the .pgschemaignore next to the config")
	}
	if !strings.Contains(err.Error(), "no longer supported") {
		t.Errorf("error %q should be the migration error", err.Error())
	}
}

// The migration hint must name the selected config: rules moved to pgschema.toml
// would not be read by a command run with --config.
func TestLoadConfig_LegacyIgnoreFileHintNamesConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fungi.toml")
	for _, name := range []string{path, filepath.Join(dir, ".pgschemaignore")} {
		if err := os.WriteFile(name, nil, 0644); err != nil {
			t.Fatalf("Failed to write test file: %v", err)
		}
	}

	_, err := LoadConfig(path)
	if err == nil {
		t.Fatal("LoadConfig() should return error when .pgschemaignore exists")
	}
	if !strings.Contains(err.Error(), "[ignore] table of "+path) {
		t.Errorf("error %q should point to %q", err.Error(), path)
	}
}
