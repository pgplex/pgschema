package util

import (
	"fmt"
	"os"
	"path/filepath"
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

	// legacyIgnoreFileName is the standalone ignore file that the [ignore] table
	// of pgschema.toml replaced.
	legacyIgnoreFileName = ".pgschemaignore"

	// configDocsURL documents the file format; appended to load errors.
	configDocsURL = "https://www.pgschema.com/cli/ignore"
)

// Config represents the structure of pgschema.toml.
type Config struct {
	// ManageTableStorageParameters includes table WITH options in dumps, plans and fingerprints.
	ManageTableStorageParameters bool `toml:"manage_table_storage_parameters"`

	// Ignore lists the objects excluded from dump, plan, and apply. It is nil
	// when the file has no [ignore] table.
	Ignore *ir.IgnoreConfig `toml:"ignore,omitempty"`

	// Data lists the tables whose rows are part of the schema. It is nil when
	// the file has no [data] table.
	Data *ir.DataConfig `toml:"data,omitempty"`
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
	// A leftover .pgschemaignore must not be skipped silently: the objects it
	// used to hide would show up in the next plan as objects to drop.
	// Split, not Dir or Abs: those clean the path, and collapsing "link/.."
	// names a different directory than the one the config is read from when
	// link is a symlink.
	// Lstat, not Stat: a dangling or unreadable symlink is still a leftover
	// entry, and any lookup failure other than "not found" must stop the
	// command rather than be read as "no legacy file".
	dir, _ := filepath.Split(filePath)
	legacyPath := dir + legacyIgnoreFileName
	if _, err := os.Lstat(legacyPath); err == nil {
		return nil, fmt.Errorf("%s is no longer supported as of pgschema 2.0.0: move its rules into the [ignore] table of %s and delete it. "+
			"Each section such as `[tables]` with `patterns = [...]` becomes a `tables = [...]` key under `[ignore]`, "+
			"see %s", legacyPath, filePath, configDocsURL)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to check for a leftover %s: %w", legacyIgnoreFileName, err)
	}

	// Only the default file may be absent. A required file goes straight to the
	// decode below, which fails if it is missing.
	// Lstat again: only a missing entry means "no config". A dangling symlink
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

	logger.Get().Debug("loaded config file", "file", filePath)

	return &config, nil
}
