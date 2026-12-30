package dump

import (
	"fmt"
	"os"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/dump"
	"github.com/pgplex/pgschema/ir"
	"github.com/spf13/cobra"
)

var (
	host          string
	port          int
	db            string
	user          string
	password      string
	schema        string
	multiFile     bool
	file          string
	noComments    bool
	sslmode       string
	qualifySchema bool
	lockTimeout   string
	setRole       string
)

// DumpConfig holds configuration for dump execution
type DumpConfig struct {
	Host          string
	Port          int
	DB            string
	User          string
	Password      string
	Schema        string
	MultiFile     bool
	File          string
	NoComments    bool
	QualifySchema bool
	SSLMode       string

	// ConfigFile is the project configuration file. Empty means pgschema.toml in
	// the current directory, if present.
	ConfigFile string

	// TargetConnection replaces all flat target connection fields when set.
	TargetConnection *util.ConnectionConfig
}

var DumpCmd = &cobra.Command{
	Use:          "dump",
	Short:        "Dump database schema for a specific schema",
	Long:         "Dump and output database schema information for a specific schema. Uses the --schema flag to target a particular schema (defaults to 'public').",
	RunE:         runDump,
	SilenceUsage: true,
	PreRunE:      util.PreRunEWithEnvVarsAndConnection(&db, &user, &host, &port),
}

func init() {
	DumpCmd.Flags().StringVar(&host, "host", "localhost", "Database server host (env: PGHOST)")
	DumpCmd.Flags().IntVar(&port, "port", 5432, "Database server port (env: PGPORT)")
	DumpCmd.Flags().StringVar(&db, "db", "", "Database name (required) (env: PGDATABASE)")
	DumpCmd.Flags().StringVar(&user, "user", "", "Database user name (required) (env: PGUSER)")
	DumpCmd.Flags().StringVar(&password, "password", "", "Database password (optional, can also use PGPASSWORD env var)")
	DumpCmd.Flags().StringVar(&schema, "schema", "public", "Schema name to dump (default: public)")
	DumpCmd.Flags().BoolVar(&multiFile, "multi-file", false, "Output schema to multiple files organized by object type")
	DumpCmd.Flags().StringVar(&file, "file", "", "Output file path (required when --multi-file is used)")
	DumpCmd.Flags().BoolVar(&noComments, "no-comments", false, "Do not output object comment headers")
	DumpCmd.Flags().BoolVar(&qualifySchema, "qualify-schema", false, "Always schema-qualify object identifiers and type references in the dump, even for the target schema (function/procedure parameter and return types are not yet qualified)")
	DumpCmd.Flags().StringVar(&setRole, "set-role", "", "Role to run as on the database, as SET ROLE does. The dump has what that role can see. The login must be a member of the role")
	DumpCmd.Flags().StringVar(&lockTimeout, "lock-timeout", "", "Maximum time to wait for a database lock while reading the schema (e.g., 30s, 5m, 1h). When set, a read that fails to acquire a lock is automatically retried with exponential backoff")
	DumpCmd.Flags().StringVar(&sslmode, "sslmode", "prefer", "SSL mode for database connection (disable, allow, prefer, require, verify-ca, verify-full) (env: PGSSLMODE)")
	util.AddCertificateFlags(DumpCmd, "", "PG")
	util.AddConfigFlag(DumpCmd)
}

// ExecuteDump executes the dump operation with the given configuration
func ExecuteDump(config *DumpConfig) (string, error) {
	// Validate flags
	if config.MultiFile && config.File == "" {
		// When --multi-file is used but no --file specified, emit warning and use single-file mode
		fmt.Fprintf(os.Stderr, "Warning: --multi-file flag requires --file to be specified. Fallback to single-file mode.\n")
		config.MultiFile = false
	}

	// Load project configuration
	projectConfig, err := util.LoadConfig(config.ConfigFile)
	if err != nil {
		return "", err
	}

	// Get IR from database using the shared utility
	target := config.TargetConnection
	if target == nil {
		resolved := util.ConnectionConfig{
			Host:            config.Host,
			Port:            config.Port,
			Database:        config.DB,
			User:            config.User,
			Password:        config.Password,
			SSLMode:         config.SSLMode,
			ApplicationName: "pgschema",
		}.WithTargetEnv()
		target = &resolved
	}
	schemaIR, err := projectConfig.InspectDatabase(target, config.Schema, "")
	if err != nil {
		return "", fmt.Errorf("failed to get database schema: %w", err)
	}

	// The dump is a desired state, so it is held to the [data] rules that plan
	// applies to one.
	if err := ir.ValidateDataTables(schemaIR, config.Schema, projectConfig.Data); err != nil {
		return "", err
	}
	if err := requireListedTables(schemaIR, config.Schema, projectConfig.Data); err != nil {
		return "", err
	}
	warnMissingParentRows(os.Stderr, schemaIR, config.Schema)

	// Generate the complete schema, preserving partitioned index identities.
	diffs, err := diff.GenerateDump(schemaIR, config.Schema, config.QualifySchema)
	if err != nil {
		return "", fmt.Errorf("failed to generate dump: %w", err)
	}

	// Create dump formatter
	formatter := dump.NewDumpFormatter(schemaIR.Metadata.DatabaseVersion, config.Schema, config.NoComments, config.QualifySchema)

	diffs = append(diffs, formatter.DataSteps(schemaIR)...)

	if config.MultiFile {
		// Multi-file mode - output to files
		err := formatter.FormatMultiFile(diffs, config.File)
		if err != nil {
			return "", fmt.Errorf("failed to create multi-file output: %w", err)
		}
		return "", nil
	} else {
		// Single file mode - return output as string
		output := formatter.FormatSingleFile(diffs)
		return output, nil
	}
}

func runDump(cmd *cobra.Command, args []string) error {
	configFile, err := util.ConfigFileFromFlag(cmd)
	if err != nil {
		return err
	}
	target, err := util.TargetFromFlags(cmd, util.ConnectionConfig{
		Host:            host,
		Port:            port,
		Database:        db,
		User:            user,
		Password:        password,
		SSLMode:         sslmode,
		ApplicationName: "pgschema",
		LockTimeout:     lockTimeout,
		Role:            setRole,
	})
	if err != nil {
		return err
	}
	config := &DumpConfig{
		TargetConnection: target,
		Schema:           schema,
		MultiFile:        multiFile,
		File:             file,
		NoComments:       noComments,
		QualifySchema:    qualifySchema,
		ConfigFile:       configFile,
	}

	// Execute dump
	output, err := ExecuteDump(config)
	if err != nil {
		return err
	}

	// Single-file mode returns the dump; multi-file mode has already written its files.
	if output == "" {
		return nil
	}
	if config.File != "" {
		if err := os.WriteFile(config.File, []byte(output), 0644); err != nil {
			return fmt.Errorf("failed to write dump to %s: %w", config.File, err)
		}
		return nil
	}
	fmt.Print(output)

	return nil
}
