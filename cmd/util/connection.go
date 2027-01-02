package util

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pgplex/pgschema/internal/logger"
	"github.com/pgplex/pgschema/ir"
)

// ConnectionConfig holds database connection parameters
type ConnectionConfig struct {
	Host            string
	Port            int
	Database        string
	User            string
	Password        string
	SSLMode         string
	SSLCert         string
	SSLKey          string
	SSLRootCert     string
	ApplicationName string
	// Options are command-line options for the server session, as in
	// PGOPTIONS: "-c role=app_owner". Only the target takes them from the
	// environment, since they name settings and roles of that server.
	Options string
	// LockTimeout is the lock_timeout of every session, as PostgreSQL writes
	// it ("5s"). Empty leaves the server's own setting. Only the target has
	// one: its reads wait for the locks of the sessions that use it.
	LockTimeout string
	// Role is the role every session switches to with SET ROLE, the --role
	// flag. Empty stays the login. Only the target has one: the role need not
	// exist on a plan database.
	Role string
}

// Connect uses the supplied password and certificate paths, including empty
// values. Call WithTargetEnv first to inherit target credential defaults.
func Connect(config *ConnectionConfig) (*sql.DB, error) {
	return connect(config, "")
}

// connect is Connect with statements that every session runs after
// sessionSettings: the settings of the sessions that inspect a schema.
func connect(config *ConnectionConfig, settings string) (*sql.DB, error) {
	log := logger.Get()

	// pgx drops an empty user= and falls back to PGUSER, then to the OS user,
	// so an empty user would not mask the target's PGUSER the way the other
	// empty DSN values do.
	if config.User == "" {
		return nil, fmt.Errorf("database user is required")
	}

	log.Debug("Attempting database connection",
		"host", config.Host,
		"port", config.Port,
		"database", config.Database,
		"user", config.User,
		"sslmode", config.SSLMode,
		"application_name", config.ApplicationName,
	)

	parsed, err := parseConfig(config)
	if err != nil {
		return nil, err
	}
	session := *config
	conn := stdlib.OpenDB(*parsed, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		return pinSessionSettings(ctx, conn, &session, settings)
	}))

	// Test the connection with a timeout to fail fast if the database is unreachable
	pingCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := conn.PingContext(pingCtx); err != nil {
		log.Debug("Database ping failed", "error", err)
		conn.Close()
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	log.Debug("Database connection established successfully")
	return conn, nil
}

// parseConfig returns the driver's settings for the connection. pgx reads
// PGOPTIONS for every connection it parses, so the options are set from the
// config alone: a plan database must not get the target's. No options means no
// startup parameter at all, which a connection pooler may refuse.
func parseConfig(config *ConnectionConfig) (*pgx.ConnConfig, error) {
	parsed, err := pgx.ParseConfig(buildDSN(config))
	if err != nil {
		// pgx includes the DSN in parse errors, even for credential file errors.
		if parseErr, ok := err.(*pgconn.ParseConfigError); ok {
			parseErr.ConnString = "[redacted]"
		}
		return nil, fmt.Errorf("invalid database connection: %w", err)
	}
	delete(parsed.RuntimeParams, "options")
	if config.Options != "" {
		parsed.RuntimeParams["options"] = config.Options
	}
	return parsed, nil
}

// sessionSettings are set on every connection pgschema opens. A database or a
// role can have another default for either, and pgschema must read the same
// catalog text from every database it compares:
//
//   - standard_conforming_strings decides what a backslash in a string literal
//     means, in pgschema's own queries (the patterns that find a type modifier
//     or the OID in a routine's specific name) and in the SQL it runs, and
//     whether PostgreSQL doubles the backslashes of the literals it prints.
//     PostgreSQL 19 no longer turns it off; setting it on is accepted by every
//     version.
//   - quote_all_identifiers makes PostgreSQL quote every name it prints, in a
//     default, a constraint, an index or a view definition.
//
// They are sent as statements, not as startup parameters, which a connection
// pooler may refuse.
//
// The sessions that inspect a schema pin ir.InspectionSettings too, which
// decide how PostgreSQL prints the constants in that text (see inspectOnce).
// Those are left alone everywhere else, because they also decide what the
// literals of the schema files and of a migration mean.
const sessionSettings = "SET standard_conforming_strings = on; SET quote_all_identifiers = off"

// pinSessionSettings runs sessionSettings and the settings of the caller, if
// any, on a new connection, then switches to the role and sets the lock
// timeout if the config has them. The pool opens connections as it needs them,
// so each of them gets all of these, not only the first.
func pinSessionSettings(ctx context.Context, conn *pgx.Conn, config *ConnectionConfig, settings string) error {
	pinned := sessionSettings
	if settings != "" {
		pinned += "; " + settings
	}
	if _, err := conn.PgConn().Exec(ctx, pinned).ReadAll(); err != nil {
		return fmt.Errorf("failed to set session settings: %w", err)
	}
	if config.Role != "" {
		// Quoted, so the name is taken as written, like a name in pgschema.toml
		switchRole := `SET ROLE "` + strings.ReplaceAll(config.Role, `"`, `""`) + `"`
		if _, err := conn.PgConn().Exec(ctx, switchRole).ReadAll(); err != nil {
			return fmt.Errorf("--role %s: %w; the role must exist on the target database and %s must be a member of it, see https://www.pgschema.com/docs/cli/schema-database-owner#running-as-another-role", config.Role, err, config.User)
		}
	}
	if config.LockTimeout != "" {
		// standard_conforming_strings is on by now, so only quotes need doubling
		setting := "SET lock_timeout = '" + strings.ReplaceAll(config.LockTimeout, "'", "''") + "'"
		if _, err := conn.PgConn().Exec(ctx, setting).ReadAll(); err != nil {
			return fmt.Errorf("failed to set lock timeout: %w", err)
		}
	}
	return nil
}

// buildDSN constructs a PostgreSQL connection string from connection parameters
func buildDSN(config *ConnectionConfig) string {
	quote := func(value string) string {
		value = strings.ReplaceAll(value, "\\", "\\\\")
		return "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
	}
	mode := config.SSLMode
	if mode == "" {
		mode = "prefer"
	}
	// Explicit empty values mask target PG* credentials when pgx parses a
	// separate plan database connection in the same process.
	parts := []string{
		"host=" + quote(config.Host),
		fmt.Sprintf("port=%d", config.Port),
		"dbname=" + quote(config.Database),
		"user=" + quote(config.User),
		"password=" + quote(config.Password),
		"sslmode=" + quote(mode),
		"sslcert=" + quote(config.SSLCert),
		"sslkey=" + quote(config.SSLKey),
		"sslrootcert=" + quote(config.SSLRootCert),
	}
	if config.ApplicationName != "" {
		parts = append(parts, "application_name="+quote(config.ApplicationName))
	}

	// Set connect_timeout to fail fast if the database is unreachable.
	// This is a libpq parameter that pgx respects for TCP connection establishment.
	parts = append(parts, "connect_timeout=30")

	return strings.Join(parts, " ")
}

// ValidateSSLMode validates that the given sslmode is a valid PostgreSQL SSL mode.
func ValidateSSLMode(mode string) error {
	switch mode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
		return nil
	default:
		return fmt.Errorf("invalid sslmode %q: must be one of disable, allow, prefer, require, verify-ca, verify-full", mode)
	}
}

// maxInspectionConns caps the connections one schema inspection opens. The
// inspector runs up to 11 queries at once, and without a cap each one opens its
// own connection, which costs more than it saves when the server is nearby.
// Over a slow link, four connections stay within a few percent of no cap, while
// one or two are clearly slower.
const maxInspectionConns = 4

// GetIRFromDatabase gets the IR from a database with ignore configuration.
// managedSchema is the logical schema this IR represents when it differs
// from schemaName - the schema actually being connected to and introspected
// (see Inspector.SetManagedSchema). Pass "" when they're the same, which is
// every caller except the desired-state/temp-schema comparison path.
func GetIRFromDatabase(host string, port int, db, user, password, sslmode, schemaName, applicationName string, ignoreConfig *ir.IgnoreConfig, managedSchema string) (*ir.IR, error) {
	// Build database connection
	config := ConnectionConfig{
		Host:            host,
		Port:            port,
		Database:        db,
		User:            user,
		Password:        password,
		SSLMode:         sslmode,
		ApplicationName: applicationName,
	}.WithTargetEnv()

	return GetIRFromConnection(&config, schemaName, ignoreConfig, managedSchema)
}

// GetIRFromConnection inspects a database using the complete connection configuration.
func GetIRFromConnection(config *ConnectionConfig, schemaName string, ignoreConfig *ir.IgnoreConfig, managedSchema string) (*ir.IR, error) {
	return Config{Ignore: ignoreConfig}.InspectDatabase(config, schemaName, managedSchema)
}

// InspectDatabase builds the schema IR using the project's inspection settings.
// A dump may need individual object owners to interpret ACLs, but does
// not declare ownership. Use InspectTarget for ownership comparisons.
func (project Config) InspectDatabase(config *ConnectionConfig, schemaName, managedSchema string) (*ir.IR, error) {
	return project.inspect(config, schemaName, managedSchema, false)
}

// InspectTarget builds the IR of the target schema as plan compares it and as
// apply fingerprints it: InspectDatabase, plus the owners when the project
// manages ownership ([schema] owner), the database's owner when it manages that
// ([database] owner), and the managed roles and memberships when it has a
// [cluster] table.
func (project Config) InspectTarget(config *ConnectionConfig, schemaName string) (*ir.IR, error) {
	return project.inspect(config, schemaName, "", true)
}

// inspect reads the schema, again after each lock timeout when the connection
// has one: the read waits for the exclusive lock of a concurrent ALTER TABLE.
// Retries are reported on stderr, since stdout may carry the dump or the plan.
func (project Config) inspect(config *ConnectionConfig, schemaName, managedSchema string, target bool) (*ir.IR, error) {
	var schemaIR *ir.IR
	err := LockRetryFor(config.LockTimeout).Do(context.Background(), os.Stderr, func() error {
		var err error
		schemaIR, err = project.inspectOnce(config, schemaName, managedSchema, target)
		return err
	})
	return schemaIR, err
}

// target is set for the database a run changes. Only there are roles and
// ownership compared, and only for the sections the config has.
func (project Config) inspectOnce(config *ConnectionConfig, schemaName, managedSchema string, target bool) (*ir.IR, error) {
	// The target and the plan database are both read here, each under its own
	// time zone and output styles unless they are pinned.
	conn, err := connect(config, ir.InspectionSettings)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	// Keep as many idle connections as open ones: the default of two would
	// close and reopen connections between the inspector's query groups.
	conn.SetMaxOpenConns(maxInspectionConns)
	conn.SetMaxIdleConns(maxInspectionConns)

	ctx := context.Background()

	// Build IR using the IR system with ignore config
	inspector := ir.NewInspector(conn, project.Ignore)
	inspector.DataConfig = project.Data
	// Both dump and target inspection read global defaults. The temporary
	// plan schema has a nonempty managedSchema and must never supply them.
	dumpDefaults := !target && managedSchema == "" && len(project.DefaultPrivilegeCreators()) > 0
	if target || dumpDefaults {
		inspector.SetDefaultPrivilegeCreators(project.DefaultPrivilegeCreators())
	}
	if dumpDefaults {
		// Inspection omits grants to an object's own owner. Dump needs the
		// owner to distinguish that omission from an explicit exception.
		inspector.DumpObjectOwners = true
	}
	if managedSchema != "" {
		inspector.SetManagedSchema(managedSchema)
	}
	if target {
		inspector.ObserveObjectDefaults = true
		inspector.SetInspectSchemaOwner(project.SchemaOwner() != "")
		inspector.SetInspectDatabaseOwner(project.DatabaseOwner() != "")
		inspector.SetManagedCluster(project.Cluster)
	}

	// Default to public schema if none specified
	targetSchema := schemaName
	if targetSchema == "" {
		targetSchema = "public"
	}

	schemaIR, err := inspector.BuildIR(ctx, targetSchema)
	if err != nil {
		return nil, fmt.Errorf("failed to build IR: %w", err)
	}
	return schemaIR, nil
}
