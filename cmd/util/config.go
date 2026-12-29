package util

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/pgplex/pgschema/internal/logger"
	"github.com/pgplex/pgschema/ir"
	"github.com/spf13/cobra"
)

const (
	// ConfigFileName is the name of the project configuration file, loaded from
	// the current directory unless --config names another file.
	ConfigFileName = "pgschema.toml"

	// configFlagName is the flag that selects a configuration file.
	configFlagName = "config"

	// configDocsURL documents the file format; appended to load errors.
	configDocsURL = "https://www.pgschema.com/cli/ignore"

	// clusterDocsURL documents the [cluster] table.
	clusterDocsURL = "https://www.pgschema.com/cli/roles"

	// removedStorageParametersKey is the opt-in that table storage parameters
	// shipped behind in pgschema 2.1.0. They are always managed now.
	removedStorageParametersKey = "manage_table_storage_parameters"
)

// Config represents the structure of pgschema.toml. Each top-level TOML table
// maps to one field.
type Config struct {
	// Ignore lists the objects excluded from dump, plan, and apply. It is nil
	// when the file has no [ignore] table.
	Ignore *ir.IgnoreConfig `toml:"ignore,omitempty"`

	// Data lists the tables whose rows are part of the schema. It is nil when
	// the file has no [data] table.
	Data *ir.DataConfig `toml:"data,omitempty"`

	// Schema holds the settings of the schema a run targets. It is nil when
	// the file has no [schema] table.
	Schema *SchemaConfig `toml:"schema,omitempty"`

	// Cluster holds the roles pgschema manages. It is nil when the file has
	// no [cluster] table, and roles are then not managed.
	Cluster *ir.ClusterConfig `toml:"cluster,omitempty"`

	// Database holds the settings of the database a run targets. It is nil
	// when the file has no [database] table.
	Database *DatabaseConfig `toml:"database,omitempty"`
}

// DatabaseConfig is the [database] table.
type DatabaseConfig struct {
	// DefaultPrivileges lists the creators whose database-wide defaults are managed.
	DefaultPrivileges []string `toml:"default_privileges,omitempty"`
	// Owner is the role that owns the database. Empty means the database's
	// owner is not managed.
	Owner string `toml:"owner,omitempty"`
}

// SchemaConfig is the [schema] table.
type SchemaConfig struct {
	// Owner is the role that owns the schema and every object pgschema manages
	// in it. Empty means ownership is not managed.
	Owner string `toml:"owner,omitempty"`
}

// SchemaOwner returns the role [schema] owner names, or "" when ownership is
// not managed.
func (project Config) SchemaOwner() string {
	if project.Schema == nil {
		return ""
	}
	return project.Schema.Owner
}

// DatabaseOwner returns the role [database] owner names, or "" when the
// database's owner is not managed.
func (project Config) DatabaseOwner() string {
	if project.Database == nil {
		return ""
	}
	return project.Database.Owner
}

// DefaultPrivilegeCreators returns the creators opted into global defaults.
func (project Config) DefaultPrivilegeCreators() []string {
	if project.Database == nil {
		return nil
	}
	return project.Database.DefaultPrivileges
}

// AddConfigFlag registers --config on a command.
func AddConfigFlag(cmd *cobra.Command) {
	cmd.Flags().String(configFlagName, "", "Path to the project configuration file (default: pgschema.toml in the current directory, if present)")
}

// ConfigFileFromFlag returns the --config value, or "" when the flag is not set.
// An explicitly empty value is an error: with --config "$UNSET", falling back to
// the default file would silently run with different ignore rules.
func ConfigFileFromFlag(cmd *cobra.Command) (string, error) {
	// Callers may run a command function directly, without a command.
	if cmd == nil {
		return "", nil
	}
	path, err := cmd.Flags().GetString(configFlagName)
	if err != nil {
		return "", err
	}
	if path == "" && cmd.Flags().Changed(configFlagName) {
		return "", fmt.Errorf("--config requires a file path, but got an empty value")
	}
	return path, nil
}

// LoadConfig loads the project configuration file. An empty path means
// pgschema.toml in the current directory, which is optional: an empty Config is
// returned if it doesn't exist. A file named explicitly must exist.
func LoadConfig(path string) (*Config, error) {
	if path != "" {
		return loadConfigFile(path, true)
	}
	// Resolve to an absolute path so errors and the diagnostic logs below
	// unambiguously show where pgschema looked (e.g. when running from the
	// wrong directory).
	defaultPath, err := filepath.Abs(ConfigFileName)
	if err != nil {
		defaultPath = ConfigFileName
	}
	return loadConfigFile(defaultPath, false)
}

// loadConfigFile loads filePath. When required is false, a missing file yields
// an empty Config.
func loadConfigFile(filePath string, required bool) (*Config, error) {
	// Only the default file may be absent. A required file goes straight to the
	// decode below, which fails if it is missing.
	// Lstat, not Stat: only a missing entry means "no config". A dangling symlink
	// falls through to the decode and fails there, rather than loading as an
	// empty config with nothing ignored.
	if !required {
		if _, err := os.Lstat(filePath); os.IsNotExist(err) {
			logger.Get().Debug("no config file found, no filtering applied", "file", filePath)
			return &Config{}, nil
		} else if err != nil {
			return nil, fmt.Errorf("failed to load %s: %w", filePath, err)
		}
	}

	var config Config
	md, err := toml.DecodeFile(filePath, &config)
	if err != nil {
		return nil, fmt.Errorf("failed to load %s: %w (see %s)", filePath, err, configDocsURL)
	}

	// Reject unknown tables/keys. A typo such as "tabels" would otherwise be
	// dropped silently, leaving nothing ignored.
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, key := range undecoded {
			keys[i] = key.String()
			if len(key) == 4 && key[0] == "cluster" && key[1] == "roles" && key[3] == "member_of" {
				return nil, fmt.Errorf("%s in %s is no longer supported: use members on the granted role and list every member to keep, or manage the grant outside pgschema (see %s)", keys[i], filePath, clusterDocsURL)
			}
			// Not skipped silently: with the key set to false, the next plan
			// starts to RESET settings the schema files do not declare.
			if keys[i] == removedStorageParametersKey {
				return nil, fmt.Errorf("%s in %s is no longer supported: table storage parameters are always managed, delete the key. "+
					"If tables have settings that are not in your schema files, copy them from `pgschema dump` first, or the next plan resets them",
					removedStorageParametersKey, filePath)
			}
		}
		return nil, fmt.Errorf("unknown key(s) in %s: %s (see %s)", filePath, strings.Join(keys, ", "), configDocsURL)
	}

	if err := config.Data.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %w (see %s)", filePath, err, configDocsURL)
	}

	// Only an entry that names one table: a pattern under [data] lists the
	// tables that [ignore] leaves. An entry that a "!" entry excludes again
	// lists nothing.
	for _, table := range config.Data.ExactTables() {
		if config.Data.IsDataTable(table) && config.Ignore.ShouldIgnoreTable(table) {
			return nil, fmt.Errorf("invalid %s: table %q is listed under [data] tables and matched by [ignore] tables; a table cannot be both managed and ignored (see %s)", filePath, table, configDocsURL)
		}
	}

	// An empty owner is not "unmanaged": with owner = "$UNSET" expanded by a
	// template, the run would silently stop managing ownership.
	owners := []struct{ table, name string }{
		{"schema", config.SchemaOwner()},
		{"database", config.DatabaseOwner()},
	}
	for _, owner := range owners {
		if md.IsDefined(owner.table, "owner") && owner.name == "" {
			return nil, fmt.Errorf("%s.owner in %s is empty: name a role, or delete the key to leave ownership unmanaged", owner.table, filePath)
		}
	}

	if err := config.Cluster.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w (see %s)", filePath, err, clusterDocsURL)
	}
	// A role being dropped cannot be the owner the same run hands things to.
	for _, owner := range owners {
		if config.Cluster.Retires(owner.name) {
			return nil, fmt.Errorf("%s: %s.owner names %s, which cluster.roles.%s declares absent", filePath, owner.table, owner.name, owner.name)
		}
	}

	if creators := config.DefaultPrivilegeCreators(); len(creators) > 0 {
		for _, name := range creators {
			if strings.TrimSpace(name) == "" || name == "public" || name == "none" {
				return nil, fmt.Errorf("%s: database.default_privileges requires a creator role name, got %q", filePath, name)
			}
			if config.Cluster.Retires(name) {
				return nil, fmt.Errorf("%s: database.default_privileges names %s, which cluster.roles.%s declares absent", filePath, name, name)
			}
		}
		slices.Sort(creators)
		config.Database.DefaultPrivileges = slices.Compact(creators)
	}

	logger.Get().Debug("loaded config file", "file", filePath)

	return &config, nil
}
