package plan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/fingerprint"
	"github.com/pgplex/pgschema/internal/include"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/ir"
	"github.com/spf13/cobra"
)

var (
	planHost     string
	planPort     int
	planDB       string
	planUser     string
	planPassword string
	planSchema   string
	planFile     string
	outputHuman  string
	outputJSON   string
	outputSQL    string
	planNoColor  bool

	// Plan database flags (optional - if not provided, uses embedded postgres)
	planDBHost     string
	planDBPort     int
	planDBDatabase string
	planDBUser     string
	planDBPassword string

	planSSLMode     string
	planDBSSLMode   string
	planLockTimeout string
	planSetRole     string
)

var PlanCmd = &cobra.Command{
	Use:          "plan",
	Short:        "Generate migration plan for a specific schema",
	Long:         "Generate a migration plan to apply a desired schema state to a target database schema. Compares the desired state (from --file) with the current state of a specific schema (specified by --schema, defaults to 'public').",
	RunE:         runPlan,
	SilenceUsage: true,
	PreRunE:      util.PreRunEWithEnvVarsAndConnection(&planDB, &planUser, &planHost, &planPort),
}

func init() {
	// Target database connection flags
	PlanCmd.Flags().StringVar(&planHost, "host", "localhost", "Database server host (env: PGHOST)")
	PlanCmd.Flags().IntVar(&planPort, "port", 5432, "Database server port (env: PGPORT)")
	PlanCmd.Flags().StringVar(&planDB, "db", "", "Database name (required) (env: PGDATABASE)")
	PlanCmd.Flags().StringVar(&planUser, "user", "", "Database user name (required) (env: PGUSER)")
	PlanCmd.Flags().StringVar(&planPassword, "password", "", "Database password (optional, can also use PGPASSWORD env var)")
	PlanCmd.Flags().StringVar(&planSchema, "schema", "public", "Schema name")

	// Desired state schema file flag
	PlanCmd.Flags().StringVar(&planFile, "file", "", "Path to desired state SQL schema file (required)")

	// Plan database connection flags (optional - for using external database instead of embedded postgres)
	PlanCmd.Flags().StringVar(&planDBHost, "plan-host", "", "Plan database host (env: PGSCHEMA_PLAN_HOST). If provided, uses external database instead of embedded postgres")
	PlanCmd.Flags().IntVar(&planDBPort, "plan-port", 5432, "Plan database port (env: PGSCHEMA_PLAN_PORT)")
	PlanCmd.Flags().StringVar(&planDBDatabase, "plan-db", "", "Plan database name (env: PGSCHEMA_PLAN_DB)")
	PlanCmd.Flags().StringVar(&planDBUser, "plan-user", "", "Plan database user (env: PGSCHEMA_PLAN_USER)")
	PlanCmd.Flags().StringVar(&planDBPassword, "plan-password", "", "Plan database password (env: PGSCHEMA_PLAN_PASSWORD)")
	PlanCmd.Flags().StringVar(&planDBSSLMode, "plan-sslmode", "prefer", "Plan database SSL mode (env: PGSCHEMA_PLAN_SSLMODE)")

	// SSL mode flag
	PlanCmd.Flags().StringVar(&planSSLMode, "sslmode", "prefer", "SSL mode for database connection (disable, allow, prefer, require, verify-ca, verify-full) (env: PGSSLMODE)")
	util.AddCertificateFlags(PlanCmd, "", "PG")
	util.AddCertificateFlags(PlanCmd, "plan-", "PGSCHEMA_PLAN_")
	util.AddConfigFlag(PlanCmd)

	// Output flags
	PlanCmd.Flags().StringVar(&outputHuman, "output-human", "", "Output human-readable format to stdout or file path")
	PlanCmd.Flags().StringVar(&outputJSON, "output-json", "", "Output JSON format to stdout or file path")
	PlanCmd.Flags().StringVar(&outputSQL, "output-sql", "", "Output SQL format to stdout or file path")
	PlanCmd.Flags().BoolVar(&planNoColor, "no-color", false, "Disable colored output")
	PlanCmd.Flags().StringVar(&planSetRole, "set-role", "", "Role to run as on the target database, as SET ROLE does. New objects belong to it. The login must be a member of the role")
	PlanCmd.Flags().StringVar(&planLockTimeout, "lock-timeout", "", "Maximum time to wait for a database lock while reading the schema (e.g., 30s, 5m, 1h). When set, a read that fails to acquire a lock is automatically retried with exponential backoff")

	PlanCmd.MarkFlagRequired("file")
}

func runPlan(cmd *cobra.Command, args []string) error {
	configFile, err := util.ConfigFileFromFlag(cmd)
	if err != nil {
		return err
	}
	target, err := util.TargetFromFlags(cmd, util.ConnectionConfig{
		Host:            planHost,
		Port:            planPort,
		Database:        planDB,
		User:            planUser,
		Password:        planPassword,
		SSLMode:         planSSLMode,
		ApplicationName: "pgschema",
	})
	if err != nil {
		return err
	}
	config := &PlanConfig{
		TargetConnection: target,
		ApplicationName:  target.ApplicationName,
		Schema:           planSchema,
		File:             planFile,
		ConfigFile:       configFile,
		LockTimeout:      planLockTimeout,
		SetRole:          planSetRole,
	}
	config.PlanDBConnection, err = util.PlanDBFromFlags(cmd, util.ConnectionConfig{
		Host:            planDBHost,
		Port:            planDBPort,
		Database:        planDBDatabase,
		User:            planDBUser,
		Password:        planDBPassword,
		SSLMode:         planDBSSLMode,
		ApplicationName: target.ApplicationName,
	})
	if err != nil {
		return err
	}

	// Create desired state provider (embedded postgres or external database)
	provider, err := CreateDesiredStateProvider(config)
	if err != nil {
		return err
	}
	defer provider.Stop()

	// Generate plan
	migrationPlan, err := GeneratePlan(config, provider)
	if err != nil {
		return err
	}

	// Determine which outputs to generate
	outputs, err := determineOutputs()
	if err != nil {
		return err
	}

	// Process each output
	for _, output := range outputs {
		if err := processOutput(migrationPlan, output, cmd); err != nil {
			return err
		}
	}

	return nil
}

// PlanConfig holds configuration for plan generation
type PlanConfig struct {
	Host            string
	Port            int
	DB              string
	User            string
	Password        string
	Schema          string
	File            string
	ApplicationName string
	SSLMode         string

	// LockTimeout is the lock_timeout of the target sessions, which the plan
	// database never gets. When set, a read that times out is retried.
	LockTimeout string

	// SetRole is the role the target sessions switch to, which the plan
	// database never does. The plan records it for apply.
	SetRole string

	// ConfigFile is the project configuration file. Empty means pgschema.toml in
	// the current directory, if present.
	ConfigFile string

	// TargetConnection replaces all flat target connection fields when set.
	TargetConnection *util.ConnectionConfig

	// Plan database configuration (optional - for external database)
	PlanDBHost     string
	PlanDBPort     int
	PlanDBDatabase string
	PlanDBUser     string
	PlanDBPassword string
	PlanDBSSLMode  string

	// PlanDBConnection replaces all flat external plan database fields when set.
	PlanDBConnection *util.ConnectionConfig
}

// TargetConfig returns a copy so callers can safely reuse their configuration.
func (c *PlanConfig) TargetConfig() util.ConnectionConfig {
	target := c.targetConnection()
	if c.LockTimeout != "" {
		target.LockTimeout = c.LockTimeout
	}
	if c.SetRole != "" {
		target.Role = c.SetRole
	}
	return target
}

func (c *PlanConfig) targetConnection() util.ConnectionConfig {
	if c.TargetConnection != nil {
		return *c.TargetConnection
	}
	return util.ConnectionConfig{
		Host:            c.Host,
		Port:            c.Port,
		Database:        c.DB,
		User:            c.User,
		Password:        c.Password,
		SSLMode:         c.SSLMode,
		ApplicationName: c.ApplicationName,
	}.WithTargetEnv()
}

func (c *PlanConfig) externalConnection() (util.ConnectionConfig, bool) {
	if c.PlanDBConnection != nil {
		return *c.PlanDBConnection, true
	}
	return util.ConnectionConfig{
		Host:            c.PlanDBHost,
		Port:            c.PlanDBPort,
		Database:        c.PlanDBDatabase,
		User:            c.PlanDBUser,
		Password:        c.PlanDBPassword,
		SSLMode:         c.PlanDBSSLMode,
		ApplicationName: c.ApplicationName,
	}, c.PlanDBHost != ""
}

// CreateDesiredStateProvider creates either an embedded PostgreSQL instance or connects to an external database
// for validating the desired state schema. The caller is responsible for calling Stop() on the returned provider.
func CreateDesiredStateProvider(config *PlanConfig) (postgres.DesiredStateProvider, error) {
	// Detect target database PostgreSQL version (needed for both embedded and external)
	// and its extension installation schemas (needed for the external database's
	// extension schema consistency check, issue #518) in a single connection.
	target := config.TargetConfig()
	targetMajorVersion, targetExtensions, err := postgres.DetectMajorVersionAndExtensions(&target)
	if err != nil {
		return nil, fmt.Errorf("failed to detect PostgreSQL version: %w", err)
	}

	if external, ok := config.externalConnection(); ok {
		externalConfig := &postgres.ExternalDatabaseConfig{
			Connection:         &external,
			TargetMajorVersion: targetMajorVersion,
			TargetExtensions:   targetExtensions,
		}
		return postgres.NewExternalDatabase(externalConfig)
	}

	// Otherwise, use embedded PostgreSQL, mirroring the target's extensions (issue #584).
	// Only the embedded path is limited to the versions embedded-postgres ships.
	pgVersion, err := postgres.MapToEmbeddedPostgresVersion(targetMajorVersion)
	if err != nil {
		return nil, err
	}
	return CreateEmbeddedPostgresForPlan(config, pgVersion, targetExtensions)
}

// CreateEmbeddedPostgresForPlan creates a temporary embedded PostgreSQL instance
// for validating the desired state schema. The instance should be stopped by the caller.
// targetExtensions (name -> schema) are installed into the instance before the
// desired state is applied so extension types resolve without CREATE EXTENSION.
func CreateEmbeddedPostgresForPlan(config *PlanConfig, pgVersion postgres.PostgresVersion, targetExtensions map[string]string) (*postgres.EmbeddedPostgres, error) {
	target := config.TargetConfig()
	if target.User == "" {
		return nil, fmt.Errorf("target database user must not be empty when creating embedded postgres")
	}

	// Start embedded PostgreSQL with matching version.
	// Use the target database username so that role references match between
	// the desired state (embedded) and current state (target database).
	// This ensures ALTER DEFAULT PRIVILEGES FOR ROLE <user> works correctly
	// and that implicit owner roles match the target database. (issue #303)
	embeddedConfig := &postgres.EmbeddedPostgresConfig{
		Version:    pgVersion,
		Database:   "pgschema_temp",
		Username:   target.User,
		Password:   "pgschema",
		Extensions: targetExtensions,
	}
	embeddedPG, err := postgres.StartEmbeddedPostgres(embeddedConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to start embedded PostgreSQL: %w", err)
	}

	return embeddedPG, nil
}

func (c *PlanConfig) providerConnection(provider postgres.DesiredStateProvider) util.ConnectionConfig {
	if c.PlanDBConnection != nil {
		return *c.PlanDBConnection
	}
	if external, ok := provider.(*postgres.ExternalDatabase); ok {
		return external.ConnectionConfig()
	}
	// Legacy providers expose only the endpoint and login details.
	cfg, external := c.externalConnection()
	if !external {
		cfg = util.ConnectionConfig{SSLMode: "disable", ApplicationName: c.ApplicationName}
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = provider.GetConnectionDetails()
	return cfg
}

// GeneratePlan generates a migration plan from configuration.
// The caller must provide a non-nil provider instance for validating the desired state schema.
// The caller is responsible for managing the provider lifecycle (creation and cleanup).
func GeneratePlan(config *PlanConfig, provider postgres.DesiredStateProvider) (*plan.Plan, error) {
	// Load project configuration
	projectConfig, err := util.LoadConfig(config.ConfigFile)
	if err != nil {
		return nil, err
	}
	ignoreConfig := projectConfig.Ignore

	// Process desired state file with include directives
	processor := include.NewProcessor(filepath.Dir(config.File))
	desiredState, err := processor.ProcessFile(config.File)
	if err != nil {
		return nil, fmt.Errorf("failed to process desired state schema file: %w", err)
	}

	// Warn about and drop statements that cannot change the plan, before they
	// reach role validation or the plan database (issues #602, #603).
	desiredState, globalRules, err := splitPlanStatements(warningWriter, desiredState, projectConfig.DefaultPrivilegeCreators())
	if err != nil {
		return nil, err
	}
	warnPlanRoleGrants(warningWriter, desiredState, config.providerConnection(provider).User)

	// Get current state from target database
	target := config.TargetConfig()
	currentStateIR, err := projectConfig.InspectTarget(&target, config.Schema)
	if err != nil {
		return nil, fmt.Errorf("failed to get current state from database: %w", err)
	}

	// Compute fingerprint of current database state
	sourceFingerprint, err := fingerprint.ComputeFingerprint(currentStateIR, config.Schema)
	if err != nil {
		return nil, fmt.Errorf("failed to compute source fingerprint: %w", err)
	}

	ctx := context.Background()
	// Clone ignored FK targets from the target database into the plan SQL so
	// REFERENCES auth.users (and same-schema ignored tables) can apply without
	// those tables appearing in the desired schema file (issue #548).
	if ignoreConfig != nil {
		desiredState, err = prependIgnoredTableStubs(ctx, &target, ignoreConfig, config.Schema, desiredState)
		if err != nil {
			return nil, fmt.Errorf("failed to stub ignored foreign key targets: %w", err)
		}
	}

	// Stub cross-schema partition parents so PARTITION OF references resolve
	// in the plan database (issue #552).
	desiredState, partitionParents, err := prependPartitionParentStubs(ctx, &target, config.Schema, desiredState)
	if err != nil {
		return nil, fmt.Errorf("failed to stub cross-schema partition parents: %w", err)
	}

	// Only stub roles that exist on the target or will be created in this plan.
	if err := validateReferencedRoles(ctx, &target, desiredState, projectConfig, globalRules); err != nil {
		return nil, err
	}

	schemaOwner := projectConfig.SchemaOwner()
	if err := validateOwner(ctx, &target, "schema", schemaOwner, projectConfig.Cluster); err != nil {
		return nil, err
	}
	databaseOwner := projectConfig.DatabaseOwner()
	if err := validateOwner(ctx, &target, "database", databaseOwner, projectConfig.Cluster); err != nil {
		return nil, err
	}

	// Roles and memberships: [cluster] compared with the target's catalogs.
	// Done before the plan database is touched, so a config the target
	// cannot satisfy fails early.
	rolesFirst, rolesLast, err := diff.GenerateClusterMigration(projectConfig.Cluster, currentStateIR.Cluster)
	if err != nil {
		return nil, err
	}

	var globalSteps []diff.Diff
	var desiredDefaults *ir.GlobalDefaults
	if db := currentStateIR.Database; db != nil && db.DefaultPrivileges != nil {
		for _, name := range projectConfig.DefaultPrivilegeCreators() {
			if !db.DefaultPrivileges.Creators[name] && !projectConfig.Cluster.Creates(name) {
				return nil, diff.MissingRoleError(name, "is a [database] default_privileges creator in pgschema.toml")
			}
		}
		desiredDefaults, err = db.DefaultPrivileges.Desired(globalRules, ignoreConfig)
		if err != nil {
			return nil, err
		}
		globalSteps = diff.GlobalDefaultSteps(db.DefaultPrivileges, desiredDefaults)
	}

	desiredState, exceptions, err := postgres.MarkDefaultExceptions(desiredState, config.Schema, desiredDefaults, ignoreConfig)
	if err != nil {
		return nil, err
	}
	if _, external := provider.(*postgres.ExternalDatabase); external && len(exceptions) > 0 {
		return nil, fmt.Errorf("object privileges overriding database-wide defaults require temporary roles; use the embedded plan database")
	}
	// Markers only represent grantees which passed the project's ignore
	// rules. Keep them visible even with privileges = ["*", "!reader"].
	inspection := *projectConfig
	if len(exceptions) > 0 && ignoreConfig != nil {
		ignore := *ignoreConfig
		ignore.Privileges = slices.Clone(ignore.Privileges)
		for marker := range exceptions {
			ignore.Privileges = append(ignore.Privileges, "!"+marker)
		}
		inspection.Ignore = &ignore
	}
	desiredStateIR, schemaToInspect, err := loadDesiredState(ctx, config, provider, &inspection, desiredState)
	if err != nil {
		return nil, err
	}

	if desiredDefaults != nil {
		desiredStateIR.Database = &ir.Database{DefaultPrivileges: desiredDefaults}
	}

	// Normalize schema names in the IR from temporary schema to target schema.
	// At this point, the IR contains schema names like "pgschema_tmp_20251030_154501_123456789"
	// because that's where objects were created. We need to replace these with the target
	// schema name (e.g., "public") so that generated DDL references the correct schema.
	// Without this normalization, DDL would reference non-existent temporary schemas and fail.
	if schemaToInspect != config.Schema {
		normalizeSchemaNames(desiredStateIR, schemaToInspect, config.Schema, currentStateIR.Metadata.QuotedSchemaName)
	}
	if desiredSchema, ok := desiredStateIR.GetSchema(config.Schema); ok {
		restorePartitionParents(desiredSchema, partitionParents)
		exceptions.Collect(desiredSchema, desiredDefaults)
	}

	// Only the desired state is held to the [data] rules. A target database
	// that breaks one is repaired by this plan: checking currentStateIR as
	// well would fail before the plan that removes the problem is made.
	if err := ir.ValidateDataTables(desiredStateIR, config.Schema, projectConfig.Data); err != nil {
		return nil, err
	}
	// What takes both states to decide: see validateDataState.
	if err := validateDataState(currentStateIR, desiredStateIR, config.Schema, projectConfig.Data); err != nil {
		return nil, err
	}
	warnListedTablesWithoutRows(warningWriter, desiredStateIR, config.Schema)

	// Only the namespace changes owner. Object grants to that role
	// must still be compared like any other grants.
	if schema, ok := desiredStateIR.GetSchema(config.Schema); ok {
		schema.Owner = schemaOwner
	}
	// The fingerprint above was taken before this trims the current state.
	keepPlanRoleGrants(currentStateIR, config.Schema, config.providerConnection(provider).User)
	// By the time the schema's steps run, the database has its new owner, and
	// so has a schema that belongs to pg_database_owner.
	if schema, ok := currentStateIR.GetSchema(config.Schema); ok && databaseOwner != "" {
		schema.DatabaseOwner = databaseOwner
	}

	// Extract the target database's major version (e.g. "PostgreSQL 18.1" -> 18)
	// to gate version-specific DDL and rewrites. Zero (unknown) is handled
	// differently by the two consumers: the diff assumes a current server and
	// may emit DDL that older servers reject (e.g. SET EXPRESSION AS, PG17+),
	// while the plan rewrites fall back to their version-portable patterns.
	targetMajorVersion := 0
	if v, ok := strings.CutPrefix(currentStateIR.Metadata.DatabaseVersion, "PostgreSQL "); ok {
		fmt.Sscanf(v, "%d", &targetMajorVersion)
	}

	// Generate diff (current -> desired) using IR directly
	diffs, err := diff.GenerateMigrationForTarget(currentStateIR, desiredStateIR, config.Schema, targetMajorVersion)
	if err != nil {
		return nil, fmt.Errorf("failed to generate migration: %w", err)
	}
	// Create roles and grant access before changing ownership or privileges.
	// Keep access through the schema steps before reducing memberships.
	databaseSteps := diff.GenerateDatabaseMigration(databaseOwner, currentStateIR.Database)
	diffs = slices.Concat(rolesFirst, databaseSteps, globalSteps, diffs, rolesLast)

	// Create plan from diffs with fingerprint
	migrationPlan := plan.NewPlanWithFingerprint(diffs, sourceFingerprint, targetMajorVersion, currentStateIR)
	migrationPlan.SetRole = config.SetRole

	if err := rejectForeignKeyActions(migrationPlan.DataGuards, currentStateIR, desiredStateIR, config.Schema); err != nil {
		return nil, err
	}
	return migrationPlan, nil
}

// loadDesiredState loads the schema files into the plan database and inspects
// the result. The IR it returns still names the schema of the plan database
// that the files were loaded into, which is the second result; GeneratePlan
// renames it to the target schema.
func loadDesiredState(ctx context.Context, config *PlanConfig, provider postgres.DesiredStateProvider, projectConfig *util.Config, desiredState string) (*ir.IR, string, error) {
	// Roles are shared across databases. A placeholder on an external plan
	// host could create the very role whose absence the plan just recorded.
	applySchema := provider.ApplySchema
	if external, ok := provider.(*postgres.ExternalDatabase); ok && (projectConfig.Cluster != nil ||
		projectConfig.SchemaOwner() != "" || projectConfig.DatabaseOwner() != "" || len(projectConfig.DefaultPrivilegeCreators()) > 0) {
		applySchema = external.ApplySchemaWithExistingRoles
	}
	if err := applySchema(ctx, config.Schema, desiredState, dataLoadSettings(projectConfig.Data)); err != nil {
		return nil, "", fmt.Errorf("failed to apply desired state: %w", err)
	}

	// Inspect the provider database to get desired state IR
	inspection := config.providerConnection(provider)

	// Get the temporary schema name where desired state SQL was applied.
	// Both embedded and external database providers use temporary schemas with unique timestamps
	// (e.g., pgschema_tmp_20251030_154501_123456789) to ensure isolation and prevent conflicts.
	schemaToInspect := provider.GetSchemaName()
	if schemaToInspect == "" {
		schemaToInspect = config.Schema
	}

	// managedSchema is config.Schema (not schemaToInspect): when the provider
	// uses a temporary comparison schema, schemaToInspect is that temp
	// schema's literal name, but config.Schema is the real schema it stands
	// in for - the Inspector needs both to correctly scope extension-owned
	// type handling to the real schema, not the temp one (PR #608 review
	// feedback; see Inspector.SetManagedSchema).
	desiredStateIR, err := projectConfig.InspectDatabase(&inspection, schemaToInspect, config.Schema)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get desired state: %w", err)
	}

	if err := warnUnmanagedRows(ctx, warningWriter, &inspection, desiredStateIR, schemaToInspect, projectConfig.Data); err != nil {
		return nil, "", err
	}

	// Remove the temporary schema and any schema-only stubs before apply.
	if external, ok := provider.(*postgres.ExternalDatabase); ok {
		external.DropDesiredState(ctx)
	}

	// Before the temporary schema is renamed: its name in a row is the trace
	// of a rewrite, and the rename does not touch rows.
	if schemaToInspect != config.Schema {
		if err := rejectRowsChangedByLoad(desiredStateIR, schemaToInspect); err != nil {
			return nil, "", err
		}
	}
	return desiredStateIR, schemaToInspect, nil
}

// outputSpec represents a single output specification
type outputSpec struct {
	format string // "human", "json", or "sql"
	target string // "stdout" or file path
}

// determineOutputs parses the output flags and returns the list of outputs to generate
func determineOutputs() ([]outputSpec, error) {
	var outputs []outputSpec
	stdoutCount := 0

	// Check each output flag
	if outputHuman != "" {
		if outputHuman == "stdout" {
			stdoutCount++
		}
		outputs = append(outputs, outputSpec{format: "human", target: outputHuman})
	}

	if outputJSON != "" {
		if outputJSON == "stdout" {
			stdoutCount++
		}
		outputs = append(outputs, outputSpec{format: "json", target: outputJSON})
	}

	if outputSQL != "" {
		if outputSQL == "stdout" {
			stdoutCount++
		}
		outputs = append(outputs, outputSpec{format: "sql", target: outputSQL})
	}

	// Validate only one stdout
	if stdoutCount > 1 {
		return nil, fmt.Errorf("only one output format can use stdout")
	}

	// Default behavior: if no outputs specified, output human to stdout
	if len(outputs) == 0 {
		outputs = append(outputs, outputSpec{format: "human", target: "stdout"})
	}

	return outputs, nil
}

// processOutput writes the plan in the specified format to the target destination
func processOutput(migrationPlan *plan.Plan, output outputSpec, cmd *cobra.Command) error {
	var content string
	var err error

	// Generate content based on format
	switch output.format {
	case "human":
		// For human format, use colored output when writing to stdout, unless explicitly disabled
		useColor := output.target == "stdout" && !planNoColor
		content = migrationPlan.HumanColored(useColor)
	case "json":
		// Check if debug flag is set on the root command
		debug, _ := cmd.Root().PersistentFlags().GetBool("debug")
		content, err = migrationPlan.ToJSONWithDebug(debug)
		if err != nil {
			return fmt.Errorf("failed to generate JSON output: %w", err)
		}
		content += "\n"
	case "sql":
		content = migrationPlan.ToSQL(plan.SQLFormatRaw)
	default:
		return fmt.Errorf("unknown output format: %s", output.format)
	}

	// Write to target
	if output.target == "stdout" {
		fmt.Print(content)
	} else {
		// Write to file
		if err := os.WriteFile(output.target, []byte(content), 0644); err != nil {
			return fmt.Errorf("failed to write %s output to %s: %w", output.format, output.target, err)
		}
	}

	return nil
}

// normalizeSchemaNames replaces all occurrences of fromSchema with toSchema in the IR.
//
// Context:
// During plan generation, desired state SQL is applied to a temporary schema with a unique
// timestamped name (e.g., pgschema_tmp_20251030_154501_123456789). This temporary schema
// ensures isolation and prevents conflicts when running concurrent plan operations or when
// using an external database for plan validation.
//
// When the database is inspected after applying the SQL, the IR will contain schema names
// matching the temporary schema. However, the generated DDL needs to reference the target
// schema (e.g., "public") where the migration will actually be applied.
//
// This function performs a comprehensive schema name replacement across all IR objects:
// - Tables, views, functions, procedures, types, sequences, aggregates
// - Constraints (including foreign key referenced schemas)
// - Indexes, triggers, policies
// - Dependencies, cross-references, and LIKE clauses
// - Aggregate support-function references (SFUNC/FINALFUNC/...) and signature/type strings
//
// Without this normalization, generated DDL would reference non-existent temporary schemas
// and fail when applied to the target database.
func normalizeSchemaNames(irData *ir.IR, fromSchema, toSchema, quotedToSchema string) {
	replaceString := newSchemaStringReplacer(fromSchema, toSchema)
	quotedFromSchema := irData.Metadata.QuotedSchemaName
	if quotedFromSchema == "" {
		quotedFromSchema = ir.QuoteIdentifier(fromSchema)
	}
	// stripQualifiers removes same-schema function/type qualifiers from expressions.
	// After replaceString converts temp schema references to toSchema, expressions may
	// contain "toSchema.func_name(" or "::toSchema.type" which are redundant same-schema
	// qualifiers. The initial normalizeIR (run by the inspector) couldn't strip these
	// because it ran with the temp schema name, not the target schema. See issue #283.
	shadowedOperators := make(map[string]bool, len(irData.Metadata.ShadowedOperators))
	for _, name := range irData.Metadata.ShadowedOperators {
		shadowedOperators[name] = true
	}
	shadowedTypes := make(map[string]bool, len(irData.Metadata.ShadowedTypes))
	for _, name := range irData.Metadata.ShadowedTypes {
		shadowedTypes[name] = true
	}
	stripQualifiers := newSameSchemaQualifierStripper(toSchema, shadowedOperators, shadowedTypes)

	// Normalize schema names in Schemas map
	if schema, exists := irData.Schemas[fromSchema]; exists {
		delete(irData.Schemas, fromSchema)
		schema.Name = toSchema
		irData.Schemas[toSchema] = schema

		// Normalize schema names in all objects within this schema
		// Tables
		for _, table := range schema.Tables {
			table.Schema = toSchema

			// Normalize constraint schemas
			for _, constraint := range table.Constraints {
				if constraint.BackingIndex != nil && constraint.BackingIndex.Schema == fromSchema {
					constraint.BackingIndex.Schema = toSchema
				}
				// Normalize the constraint's own schema field
				if constraint.Schema == fromSchema {
					constraint.Schema = toSchema
				}
				// Normalize referenced schema in foreign key constraints
				if constraint.ReferencedSchema == fromSchema {
					constraint.ReferencedSchema = toSchema
				}
				constraint.CheckClause = stripQualifiers(replaceString(constraint.CheckClause))
			}

			// Normalize schema references in table dependencies
			for i := range table.Dependencies {
				if table.Dependencies[i].Schema == fromSchema {
					table.Dependencies[i].Schema = toSchema
				}
			}

			// Normalize partition parent schema reference and bound expression
			if table.PartitionOfSchema == fromSchema {
				table.PartitionOfSchema = toSchema
			}
			for i := range table.Inherits {
				if table.Inherits[i].Schema == fromSchema {
					table.Inherits[i].Schema = toSchema
				}
			}
			for i := range table.AllInheritanceChildren {
				if table.AllInheritanceChildren[i].Schema == fromSchema {
					table.AllInheritanceChildren[i].Schema = toSchema
				}
			}
			if table.PartitionBound != "" {
				table.PartitionBound = stripQualifiers(replaceString(table.PartitionBound))
			}
			// The key is deparsed with the table's schema on the search_path, so a
			// qualifier of that schema is only there because the bare name would
			// resolve to something else, and it has to stay.
			table.PartitionKey = replaceString(table.PartitionKey)

			// Normalize schema references in LIKE clauses
			for i := range table.LikeClauses {
				if table.LikeClauses[i].SourceSchema == fromSchema {
					table.LikeClauses[i].SourceSchema = toSchema
				}
			}

			// Normalize column data types and expressions
			for _, column := range table.Columns {
				column.DataType = replaceString(column.DataType)
				column.Collation = replaceString(column.Collation)
				if column.DefaultValue != nil {
					*column.DefaultValue = stripQualifiers(replaceString(*column.DefaultValue))
				}
				if column.GeneratedExpr != nil {
					*column.GeneratedExpr = stripQualifiers(replaceString(*column.GeneratedExpr))
				}
			}
			// Unmanaged parent defaults must use the same schema context as
			// child defaults, otherwise inherited expressions look like overrides.
			for _, column := range table.PartitionParentColumns {
				if column.DefaultValue != nil {
					*column.DefaultValue = stripQualifiers(replaceString(*column.DefaultValue))
				}
			}

			for j := range table.AllPartitionChildren {
				if table.AllPartitionChildren[j].Schema == fromSchema {
					table.AllPartitionChildren[j].Schema = toSchema
				}
			}

			// Normalize schema names in indexes
			for _, index := range table.Indexes {
				if index.Schema == fromSchema {
					index.Schema = toSchema
				}
				if index.ParentIndexSchema == fromSchema {
					index.ParentIndexSchema = toSchema
				}
				for j := range index.AttachedPartitions {
					if index.AttachedPartitions[j].Schema == fromSchema {
						index.AttachedPartitions[j].Schema = toSchema
					}
				}
				index.Where = stripQualifiers(replaceString(index.Where))
				for _, col := range index.Columns {
					col.Operator = ir.StripSchemaQualifiers(replaceString(col.Operator), toSchema)
					col.Collation = replaceString(col.Collation)
					if index.IsExpression {
						col.Name = stripQualifiers(replaceString(col.Name))
					}
				}
			}

			// Normalize schema names in triggers
			for _, trigger := range table.Triggers {
				if trigger.Schema == fromSchema {
					trigger.Schema = toSchema
				}
				trigger.Function = replaceString(trigger.Function)
				trigger.Condition = stripQualifiers(replaceString(trigger.Condition))
			}

			// Normalize schema names in RLS policies
			for _, policy := range table.Policies {
				if policy.Schema == fromSchema {
					policy.Schema = toSchema
				}
				policy.Using = stripQualifiers(replaceString(policy.Using))
				policy.WithCheck = stripQualifiers(replaceString(policy.WithCheck))
			}
		}

		// Views
		for _, view := range schema.Views {
			view.Schema = toSchema
			view.Definition = stripQualifiers(replaceString(view.Definition))

			// Normalize schema names in materialized view indexes
			for _, index := range view.Indexes {
				if index.Schema == fromSchema {
					index.Schema = toSchema
				}
				index.Where = stripQualifiers(replaceString(index.Where))
				for _, col := range index.Columns {
					col.Operator = ir.StripSchemaQualifiers(replaceString(col.Operator), toSchema)
					col.Collation = replaceString(col.Collation)
					if index.IsExpression {
						col.Name = stripQualifiers(replaceString(col.Name))
					}
				}
			}

			// Normalize schema names in view triggers (e.g., INSTEAD OF triggers)
			for _, trigger := range view.Triggers {
				if trigger.Schema == fromSchema {
					trigger.Schema = toSchema
				}
				trigger.Function = stripQualifiers(replaceString(trigger.Function))
				trigger.Condition = stripQualifiers(replaceString(trigger.Condition))
			}
		}

		// Functions
		for _, fn := range schema.Functions {
			fn.Schema = toSchema
			fn.IdentityArguments = replaceString(fn.IdentityArguments)
			fn.ReturnType = replaceString(fn.ReturnType)
			fn.QualifiedDefinition = remapParsedRoutineBody(fn.QualifiedDefinition, quotedFromSchema, quotedToSchema)
			// Migrations already know the target schema. Keep bound references
			// explicit so they resolve regardless of the apply search path.
			if fn.QualifiedDefinition != "" {
				fn.Definition = fn.QualifiedDefinition
			} else {
				fn.Definition = replaceString(fn.Definition)
			}
			for i := range fn.SetConfig {
				fn.SetConfig[i] = replaceString(fn.SetConfig[i])
			}
			for _, param := range fn.Parameters {
				param.DataType = replaceString(param.DataType)
				// Parameter defaults are deparsed like column defaults and
				// compared verbatim; normalize them the same way (#697).
				if param.DefaultValue != nil {
					*param.DefaultValue = stripQualifiers(replaceString(*param.DefaultValue))
				}
			}
			// Normalize function dependencies for topological sorting
			for i := range fn.Dependencies {
				fn.Dependencies[i] = replaceString(fn.Dependencies[i])
			}
			for i := range fn.TypeDependencies {
				fn.TypeDependencies[i] = replaceString(fn.TypeDependencies[i])
			}
		}

		// Procedures
		for _, proc := range schema.Procedures {
			proc.Schema = toSchema
			proc.IdentityArguments = replaceString(proc.IdentityArguments)
			proc.QualifiedDefinition = remapParsedRoutineBody(proc.QualifiedDefinition, quotedFromSchema, quotedToSchema)
			if proc.QualifiedDefinition != "" {
				proc.Definition = proc.QualifiedDefinition
			} else {
				proc.Definition = replaceString(proc.Definition)
			}
			for i := range proc.SetConfig {
				proc.SetConfig[i] = replaceString(proc.SetConfig[i])
			}
			for _, param := range proc.Parameters {
				param.DataType = replaceString(param.DataType)
				if param.DefaultValue != nil {
					*param.DefaultValue = stripQualifiers(replaceString(*param.DefaultValue))
				}
			}
		}

		// Types
		for _, typ := range schema.Types {
			typ.Schema = toSchema
			typ.BaseType = replaceString(typ.BaseType)
			typ.Default = replaceString(typ.Default)
			typ.Subtype = replaceString(typ.Subtype)
			typ.MultirangeTypeName = replaceString(typ.MultirangeTypeName)
			typ.SubtypeOpclass = replaceString(typ.SubtypeOpclass)
			typ.Collation = replaceString(typ.Collation)
			for _, col := range typ.Columns {
				col.DataType = replaceString(col.DataType)
			}
			for _, constraint := range typ.Constraints {
				constraint.Definition = replaceString(constraint.Definition)
			}
		}

		// Sequences
		for _, seq := range schema.Sequences {
			seq.Schema = toSchema
			seq.DataType = replaceString(seq.DataType)
			seq.OwnedByTable = replaceString(seq.OwnedByTable)
		}

		// Aggregates. Support-function references are stored unqualified when they share
		// the aggregate's schema, so they carry no temporary-schema prefix; applying
		// replaceString is still safe (the distinctive temp name simply won't match) and
		// keeps cross-schema type/argument references correct.
		for _, agg := range schema.Aggregates {
			agg.Schema = toSchema
			agg.Arguments = replaceString(agg.Arguments)
			agg.Signature = replaceString(agg.Signature)
			agg.ReturnType = replaceString(agg.ReturnType)
			agg.TransitionFunction = replaceString(agg.TransitionFunction)
			agg.StateType = replaceString(agg.StateType)
			if agg.InitialCondition != nil {
				v := replaceString(*agg.InitialCondition)
				agg.InitialCondition = &v
			}
			agg.FinalFunction = replaceString(agg.FinalFunction)
			agg.CombineFunction = replaceString(agg.CombineFunction)
			agg.SerialFunction = replaceString(agg.SerialFunction)
			agg.DeserialFunction = replaceString(agg.DeserialFunction)
			agg.MTransitionFunction = replaceString(agg.MTransitionFunction)
			agg.MInvTransitionFunction = replaceString(agg.MInvTransitionFunction)
			agg.MStateType = replaceString(agg.MStateType)
			agg.MFinalFunction = replaceString(agg.MFinalFunction)
			if agg.MInitialCondition != nil {
				v := replaceString(*agg.MInitialCondition)
				agg.MInitialCondition = &v
			}
			agg.SortOperator = replaceString(agg.SortOperator)
		}

		// The Aggregates map is keyed by "name(arguments)". Because Arguments was just
		// normalized, rebuild the map so the keys stay consistent with the fields (and
		// therefore match the current-state IR during diffing). In practice the identity
		// argument types are unqualified for same-schema types, so this is usually a no-op,
		// but re-keying makes the invariant robust to cross-schema argument types.
		if len(schema.Aggregates) > 0 {
			rekeyed := make(map[string]*ir.Aggregate, len(schema.Aggregates))
			for _, agg := range schema.Aggregates {
				rekeyed[agg.Name+"("+agg.Arguments+")"] = agg
			}
			schema.Aggregates = rekeyed
		}

		// Functions and procedures are keyed by "name(argument types)" too. A
		// same-schema argument type a pg_catalog type shadows keeps its
		// (temporary) schema qualifier (issue #701), so map it in the keys as well.
		if len(schema.Functions) > 0 {
			rekeyed := make(map[string]*ir.Function, len(schema.Functions))
			for key, fn := range schema.Functions {
				rekeyed[replaceString(key)] = fn
			}
			schema.Functions = rekeyed
		}
		if len(schema.Procedures) > 0 {
			rekeyed := make(map[string]*ir.Procedure, len(schema.Procedures))
			for key, proc := range schema.Procedures {
				rekeyed[replaceString(key)] = proc
			}
			schema.Procedures = rekeyed
		}
		// Function/procedure privilege signatures keep the qualifier of a
		// shadowed argument type (issue #701), so map it to toSchema too.
		for _, priv := range schema.Privileges {
			if priv.ObjectType == ir.PrivilegeObjectTypeFunction || priv.ObjectType == ir.PrivilegeObjectTypeProcedure {
				priv.ObjectName = replaceString(priv.ObjectName)
			}
		}
		for _, revoked := range schema.RevokedDefaultPrivileges {
			if revoked.ObjectType == ir.PrivilegeObjectTypeFunction || revoked.ObjectType == ir.PrivilegeObjectTypeProcedure {
				revoked.ObjectName = replaceString(revoked.ObjectName)
			}
		}
	}
}

// newSchemaStringReplacer creates a string replacement function for normalizing schema names.
// It handles four replacement patterns in decreasing specificity to ensure correct schema
// name substitution across all SQL contexts.
//
// Context:
// During plan generation, temporary schemas are created with unique timestamped names
// (e.g., "pgschema_tmp_20251030_154501_123456789"). After inspecting the temporary schema,
// all references to this temporary schema must be replaced with the target schema name
// (e.g., "public") so that generated DDL references the correct deployment target.
//
// Replacement Patterns (in order):
//  1. `"fromSchema".` → `"toSchema".`  - Quoted schema qualifications (e.g., "pgschema_tmp_...".employees)
//  2. `fromSchema.`  → `toSchema.`     - Unquoted schema qualifications (e.g., pgschema_tmp_....employees)
//  3. `"fromSchema"` → `"toSchema"`    - Quoted schema references (e.g., in TYPE "pgschema_tmp_..."."status")
//  4. `fromSchema`   → `toSchema`      - Unquoted standalone references (e.g., in expressions)
//
// Why Replacement Order Matters:
// For general-purpose string replacement, processing more specific patterns (with dots) before
// less specific ones prevents double-replacement issues. For example, if replacing "temp" with
// "public", processing the bare word first could incorrectly transform "temp".table to "public".table
// before the quoted pattern gets a chance to match.
//
// Why This Implementation is Safe:
// For our specific use case with temporary schemas, the replacement order is inherently safe
// because temporary schema names are highly distinctive:
//
//   - Format: "pgschema_tmp_YYYYMMDD_HHMMSS_RRRRRRRR" (where R is a random suffix)
//   - The long, unique temporary name cannot be a substring of typical target schemas like "public"
//   - The timestamp + random suffix ensure no accidental matches with user data or identifiers
//   - The "_tmp_" marker prevents confusion with user-defined schemas
//
// This distinctive naming means that substring overlap issues that affect generic schema
// replacements (like "temp" → "public") cannot occur here. The order follows best practices
// for defensive programming and code clarity.
//
// Examples:
//
//	fromSchema: "pgschema_tmp_20251030_154501_123456789"
//	toSchema:   "public"
//
//	Input:  pgschema_tmp_20251030_154501_123456789.employees
//	Output: public.employees
//
//	Input:  "pgschema_tmp_20251030_154501_123456789".users
//	Output: "public".users
//
//	Input:  EXECUTE FUNCTION "pgschema_tmp_20251030_154501_123456789".update_time()
//	Output: EXECUTE FUNCTION "public".update_time()
//
//	Input:  TYPE pgschema_tmp_20251030_154501_123456789.status
//	Output: TYPE public.status
func newSchemaStringReplacer(fromSchema, toSchema string) func(string) string {
	if fromSchema == "" || toSchema == "" || fromSchema == toSchema {
		return func(s string) string { return s }
	}

	replacements := []string{
		fmt.Sprintf(`"%s".`, fromSchema), fmt.Sprintf(`"%s".`, toSchema),
		fmt.Sprintf(`%s.`, fromSchema), fmt.Sprintf(`%s.`, toSchema),
		fmt.Sprintf(`"%s"`, fromSchema), fmt.Sprintf(`"%s"`, toSchema),
		fromSchema, toSchema,
	}

	replacer := strings.NewReplacer(replacements...)
	return func(input string) string {
		if input == "" {
			return input
		}
		return replacer.Replace(input)
	}
}

// PostgreSQL deparses parsed SQL bodies without comments and uses doubled
// quotes for identifiers and string constants.
var parsedRoutineToken = regexp.MustCompile(`'(?:[^']|'')*'|"(?:[^"]|"")*"|[a-z_][a-z_0-9$]*`)
var routineObjectIDCast = regexp.MustCompile(`^::(?:regclass|regcollation|regconfig|regdictionary|regoper|regoperator|regproc|regprocedure|regtype)(?:[^a-z_0-9$]|$)`)

// remapParsedRoutineBody rewrites qualified identifiers and scalar object
// references such as 'tmp.seq'::regclass. String constants have their own
// quoting rules, and ordinary text literals must keep their original values.
func remapParsedRoutineBody(body, quotedFrom, quotedTo string) string {
	if body == "" || quotedFrom == "" || quotedFrom == quotedTo {
		return body
	}
	escapeLiteral := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	literalPrefix := "'" + escapeLiteral(quotedFrom) + "."
	if !strings.Contains(body, quotedFrom+".") && !strings.Contains(body, literalPrefix) {
		return body
	}
	literalReplacement := "'" + escapeLiteral(quotedTo) + "."
	var result strings.Builder
	start := 0
	for _, loc := range parsedRoutineToken.FindAllStringIndex(body, -1) {
		token := body[loc[0]:loc[1]]
		rest := body[loc[1]:]
		switch {
		case token == quotedFrom && strings.HasPrefix(rest, "."):
			token = quotedTo
		case strings.HasPrefix(token, literalPrefix) && routineObjectIDCast.MatchString(rest):
			token = literalReplacement + strings.TrimPrefix(token, literalPrefix)
		default:
			continue
		}
		result.WriteString(body[start:loc[0]])
		result.WriteString(token)
		start = loc[1]
	}
	result.WriteString(body[start:])
	return result.String()
}

// newSameSchemaQualifierStripper creates a function that strips redundant same-schema
// qualifiers from SQL expressions. After normalizeSchemaNames replaces temp schema names
// with the target schema, expressions may contain "schema.func_name(" or "::schema.type"
// where the qualifier matches the object's own schema. These are redundant and must be
// stripped to match how the target database's inspector would produce them. See issue #283.
//
// shadowedOperators names the operators that must keep their qualifier because
// an unqualified reference would resolve to a pg_catalog operator instead (see
// ir.Metadata.ShadowedOperators).
func newSameSchemaQualifierStripper(schema string, shadowedOperators, shadowedTypes map[string]bool) func(string) string {
	if schema == "" {
		return func(s string) string { return s }
	}
	// The deparsers render the schema bare or in quote_ident form ("My Schema").
	prefixes := []string{schema + "."}
	if quoted := ir.QuoteIdentifier(schema); quoted != schema {
		prefixes = append(prefixes, quoted+".")
	}
	quotedPrefixes := make([]string, len(prefixes))
	for i, p := range prefixes {
		quotedPrefixes[i] = regexp.QuoteMeta(p)
	}
	prefixAlternatives := `(?:` + strings.Join(quotedPrefixes, "|") + `)`
	// The object name after the qualifier is bare or quote_ident form too.
	funcPattern := regexp.MustCompile(prefixAlternatives + `([a-zA-Z_][a-zA-Z0-9_$]*|"(?:[^"]|"")+")\(`)
	typePattern := regexp.MustCompile(`::` + prefixAlternatives)
	// OPERATOR(schema.op): ruleutils qualifies an operator whenever its schema
	// is not on the deparsing session's search_path. The plan database is
	// inspected with only the temporary schema on the path, so an operator in
	// the target schema (e.g. hstore's -> installed in public) comes out as
	// OPERATOR(public.->) while the target side prints the bare operator.
	// Operator names use only the characters PostgreSQL allows (issue #697).
	operatorPattern := regexp.MustCompile(`OPERATOR\(` + prefixAlternatives + `([` + regexp.QuoteMeta(ir.OperatorNameChars) + `]+)\)`)
	replaceQualifiers := func(s string) string {
		s = funcPattern.ReplaceAllString(s, `${1}(`)
		s = operatorPattern.ReplaceAllStringFunc(s, func(match string) string {
			// match is "OPERATOR(" + prefix + name + ")"; the name is the
			// trailing run of operator characters.
			nameStart := len(match) - 1
			for nameStart > 0 && strings.IndexByte(ir.OperatorNameChars, match[nameStart-1]) >= 0 {
				nameStart--
			}
			name := match[nameStart : len(match)-1]
			if shadowedOperators[name] {
				return match
			}
			return name
		})
		// A kept qualifier may be the raw name newSchemaStringReplacer wrote
		// ("My Schema."), so write it in quote_ident form.
		return ir.StripCastQualifiers(s, typePattern, shadowedTypes, "::"+ir.QuoteIdentifier(schema)+".")
	}
	containsPrefix := func(s string) bool {
		for _, p := range prefixes {
			if strings.Contains(s, p) {
				return true
			}
		}
		return false
	}
	// quotedPrefixLen returns the length of the quote_ident-form schema prefix
	// starting at s[i], or 0 when none starts there.
	quotedPrefixLen := func(s string, i int) int {
		for _, p := range prefixes[1:] {
			if strings.HasPrefix(s[i:], p) {
				return len(p)
			}
		}
		return 0
	}
	// endsWithPrefix reports whether s[:i] ends with a schema qualifier, so a
	// quoted identifier starting at s[i] is the qualified object's own name.
	endsWithPrefix := func(s string, i int) bool {
		for _, p := range prefixes {
			if strings.HasSuffix(s[:i], p) {
				return true
			}
		}
		return false
	}
	// closingQuote returns the index of the quote that closes the literal or
	// identifier opened at s[i]; a doubled quote inside is an escape.
	closingQuote := func(s string, i int) int {
		quote := s[i]
		for i++; i < len(s); i++ {
			if s[i] != quote {
				continue
			}
			if i+1 < len(s) && s[i+1] == quote {
				i++
				continue
			}
			break
		}
		return min(i, len(s)-1)
	}
	return func(s string) string {
		if s == "" || !containsPrefix(s) {
			return s
		}

		// Replace only outside single-quoted literals and double-quoted
		// identifiers; a doubled quote inside either is an escape. Two quoted
		// tokens are not opaque: the quoted schema itself ("My Schema".) and
		// a quoted object name right after a qualifier (public."My Func"().
		// Both stay in the replaceable segment so the patterns can see the
		// whole qualified reference.
		var result strings.Builder
		result.Grow(len(s))
		segmentStart := 0
		for i := 0; i < len(s); i++ {
			quote := s[i]
			if quote != '\'' && quote != '"' {
				continue
			}
			if quote == '"' {
				if n := quotedPrefixLen(s, i); n > 0 {
					i += n - 1
					continue
				}
				if endsWithPrefix(s, i) {
					i = closingQuote(s, i)
					continue
				}
			}

			result.WriteString(replaceQualifiers(s[segmentStart:i]))
			literalStart := i
			i = closingQuote(s, i)
			result.WriteString(s[literalStart : i+1])
			segmentStart = i + 1
		}
		result.WriteString(replaceQualifiers(s[segmentStart:]))
		return result.String()
	}
}
