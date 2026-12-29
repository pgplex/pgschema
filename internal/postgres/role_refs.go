package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pgplex/pgschema/cmd/util"
)

// pseudoRoles are grantee keywords that never name a real role.
var pseudoRoles = map[string]bool{
	"current_user": true,
	"current_role": true,
	"session_user": true,
}

// ExtractReferencedRoles returns the distinct role names the SQL needs to
// exist: grantees of GRANT ... TO and REVOKE ... FROM, roles named by
// CREATE/ALTER POLICY ... TO, and grantors of ALTER DEFAULT PRIVILEGES FOR ROLE.
// Pseudo-roles (PUBLIC, CURRENT_USER, CURRENT_ROLE, SESSION_USER) and the
// predefined pg_* roles are excluded. String literals, comments, and
// dollar-quoted bodies are skipped, so a role created inside a DO block is
// invisible here — only its later use is (issue #450).
func ExtractReferencedRoles(sql string) []string {
	return scanRoleReferences(sql).roles
}

// ExtractDefaultPrivilegeRoles returns just the roles whose default privileges
// the SQL changes. FOR ROLE (or FOR USER) can come before or after IN SCHEMA.
func ExtractDefaultPrivilegeRoles(sql string) []string {
	return scanRoleReferences(sql).grantors
}

type roleReferences struct {
	roles          []string
	grantors       []string
	defaultSchemas []string
}

func scanRoleReferences(sql string) roleReferences {
	var refs roleReferences
	seen := make(map[string]bool)
	grantors := make(map[string]bool)
	addList := func(tokens []sqlToken, grantor bool) []sqlToken {
		for len(tokens) > 0 {
			if !grantor && tokens[0].isKeyword("group") && len(tokens) > 1 {
				tokens = tokens[1:]
			}
			name := tokens[0].text
			// "current_user" is a real role. PostgreSQL treats "public"
			// as PUBLIC even when quoted.
			pseudo := name == "public" || (!tokens[0].quoted && pseudoRoles[name])
			if !pseudo && !seen[name] && !strings.HasPrefix(name, "pg_") {
				seen[name] = true
				refs.roles = append(refs.roles, name)
			}
			if grantor && !pseudo && !grantors[name] {
				grantors[name] = true
				refs.grantors = append(refs.grantors, name)
			}
			if len(tokens) < 2 || !tokens[1].isKeyword(",") {
				return tokens[1:]
			}
			tokens = tokens[2:]
		}
		return tokens
	}

	code := maskNonCode(sql)
	for _, stmt := range splitStatementSpans(code) {
		start := skipSpace(code, stmt.start)
		if !hasKeywordAt(code, start, "grant") && !hasKeywordAt(code, start, "revoke") &&
			!hasKeywordAt(code, start, "alter") && !hasKeywordAt(code, start, "create") {
			continue
		}
		tokens := tokenize(code[stmt.start:stmt.end])
		if len(tokens) < 3 {
			continue
		}
		if tokens[0].isKeyword("alter") && tokens[1].isKeyword("default") && tokens[2].isKeyword("privileges") {
			tokens = tokens[3:]
			// Consume each option's entire list before looking for the action.
			// REVOKE is also a valid unquoted role or schema name.
			for len(tokens) >= 2 && !tokens[0].isKeyword("grant") && !tokens[0].isKeyword("revoke") {
				if tokens[0].isKeyword("for") && (tokens[1].isKeyword("role") || tokens[1].isKeyword("user")) {
					tokens = addList(tokens[2:], true)
					continue
				}
				if tokens[0].isKeyword("in") && tokens[1].isKeyword("schema") {
					tokens = tokens[2:]
					for len(tokens) > 0 {
						refs.defaultSchemas = append(refs.defaultSchemas, tokens[0].text)
						tokens = tokens[1:]
						if len(tokens) == 0 || !tokens[0].isKeyword(",") {
							break
						}
						tokens = tokens[1:]
					}
					continue
				}
				tokens = tokens[1:]
			}
		}
		addList(granteeList(tokens), false)
	}
	return refs
}

// granteeList finds TO or FROM at statement level, outside any function
// signature, column list or policy expression.
func granteeList(tokens []sqlToken) []sqlToken {
	if len(tokens) < 2 {
		return nil
	}
	keyword := "to"
	switch {
	case tokens[0].isKeyword("grant"):
	case tokens[0].isKeyword("revoke"):
		keyword = "from"
	case (tokens[0].isKeyword("create") || tokens[0].isKeyword("alter")) && tokens[1].isKeyword("policy"):
		// ALTER POLICY ... ON [schema.]table RENAME TO names another
		// policy. RENAME alone could also be the table name.
		n := len(tokens)
		if n >= 8 && tokens[n-3].isKeyword("rename") && tokens[n-2].isKeyword("to") &&
			!tokens[n-4].isKeyword(".") && !tokens[n-4].isKeyword("on") {
			return nil
		}
	default:
		return nil
	}
	for i, token := range tokens {
		if token.depth == 0 && token.isKeyword(keyword) {
			return tokens[i+1:]
		}
	}
	return nil
}

func roleExists(ctx context.Context, conn *sql.Conn, role string) (bool, error) {
	var exists bool
	err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1)", role).Scan(&exists)
	return exists, err
}

// createRoleIfMissing creates a stub role and reports whether this call created
// it. A successful CREATE ROLE is the only proof of ownership: duplicate_object
// means the role pre-existed and is not ours to drop. Without CREATEROLE the
// create is refused before the existence check, so an existing role is then
// confirmed via pg_roles, while a missing one cannot be stubbed at all.
func createRoleIfMissing(ctx context.Context, conn *sql.Conn, role string) (bool, error) {
	_, err := util.ExecContextWithLogging(ctx, conn, "CREATE ROLE "+quoteIdent(role), "create stub role")
	if err == nil {
		return true, nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42710": // duplicate_object
			return false, nil
		case "42501": // insufficient_privilege
			if exists, qerr := roleExists(ctx, conn, role); qerr == nil && exists {
				return false, nil
			}
			return false, fmt.Errorf("failed to create stub role %q: %w\nHint: the plan database user needs CREATEROLE to stub roles referenced by the schema; grant it, or create the role in the plan database first", role, err)
		}
	}
	return false, fmt.Errorf("failed to create stub role %q: %w", role, err)
}
