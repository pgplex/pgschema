package dump

import (
	"fmt"
	"os"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/dump"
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
	SSLCert       string
	SSLKey        string
	SSLRootCert   string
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
	DumpCmd.Flags().StringVar(&sslmode, "sslmode", "prefer", "SSL mode for database connection (disable, allow, prefer, require, verify-ca, verify-full) (env: PGSSLMODE)")
	util.AddCertificateFlags(DumpCmd, "", "PG")
}

// ExecuteDump executes the dump operation with the given configuration
func ExecuteDump(config *DumpConfig) (string, error) {
	// Validate flags
	if config.MultiFile && config.File == "" {
		// When --multi-file is used but no --file specified, emit warning and use single-file mode
		fmt.Fprintf(os.Stderr, "Warning: --multi-file flag requires --file to be specified. Fallback to single-file mode.\n")
		config.MultiFile = false
	}

	// Load ignore configuration
	projectConfig, err := util.LoadConfig()
	if err != nil {
		return "", err
	}
	ignoreConfig := projectConfig.Ignore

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
			SSLCert:         config.SSLCert,
			SSLKey:          config.SSLKey,
			SSLRootCert:     config.SSLRootCert,
			ApplicationName: "pgschema",
		}.WithTargetEnv()
		target = &resolved
	}
	schemaIR, err := util.GetIRFromConnection(target, config.Schema, ignoreConfig, "")
	if err != nil {
		return "", fmt.Errorf("failed to get database schema: %w", err)
	}

	// Generate the complete schema, preserving partitioned index identities.
	diffs, err := diff.GenerateDump(schemaIR, config.Schema, config.QualifySchema)
	if err != nil {
		return "", fmt.Errorf("failed to generate dump: %w", err)
	}

	// Create dump formatter
	formatter := dump.NewDumpFormatter(schemaIR.Metadata.DatabaseVersion, config.Schema, config.NoComments, config.QualifySchema)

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
	// Derive final password: use flag if provided, otherwise check environment variable
	finalPassword := password
	if finalPassword == "" {
		if envPassword := os.Getenv("PGPASSWORD"); envPassword != "" {
			finalPassword = envPassword
		}
	}

	// Derive final sslmode: use flag if explicitly set, otherwise check environment variable
	finalSSLMode := sslmode
	if cmd == nil || !cmd.Flags().Changed("sslmode") {
		if envSSLMode := os.Getenv("PGSSLMODE"); envSSLMode != "" {
			finalSSLMode = envSSLMode
		}
	}

	// Validate sslmode
	if err := util.ValidateSSLMode(finalSSLMode); err != nil {
		return err
	}

	// Create config from command-line flags
	target := &util.ConnectionConfig{
		Host:            host,
		Port:            port,
		Database:        db,
		User:            user,
		Password:        finalPassword,
		SSLMode:         finalSSLMode,
		ApplicationName: "pgschema",
	}
	target.SSLCert, target.SSLKey, target.SSLRootCert = util.CertificatePaths(cmd, "", "PG")
	config := &DumpConfig{
		TargetConnection: target,
		Schema:           schema,
		MultiFile:        multiFile,
		File:             file,
		NoComments:       noComments,
		QualifySchema:    qualifySchema,
	}

	// Execute dump
	output, err := ExecuteDump(config)
	if err != nil {
		return err
	}

	// Print output to stdout (only in single-file mode)
	if output != "" {
		fmt.Print(output)
	}

	return nil
}
