package ir

import (
	"path/filepath"
	"strings"
)

// stripFunctionArgs removes the argument list from a function/procedure signature.
// e.g. "dblink_connect_u(text, text)" -> "dblink_connect_u"
func stripFunctionArgs(name string) string {
	if idx := strings.Index(name, "("); idx != -1 {
		return name[:idx]
	}
	return name
}

// IgnoreConfig represents the configuration for ignoring database objects.
// It is the [ignore] table of pgschema.toml: one key per object type, each a
// list of glob patterns.
type IgnoreConfig struct {
	Tables            []string `toml:"tables,omitempty"`
	Views             []string `toml:"views,omitempty"`
	Functions         []string `toml:"functions,omitempty"`
	Procedures        []string `toml:"procedures,omitempty"`
	Aggregates        []string `toml:"aggregates,omitempty"`
	Types             []string `toml:"types,omitempty"`
	Sequences         []string `toml:"sequences,omitempty"`
	Indexes           []string `toml:"indexes,omitempty"`
	Constraints       []string `toml:"constraints,omitempty"`
	Triggers          []string `toml:"triggers,omitempty"`
	Statistics        []string `toml:"statistics,omitempty"`
	Privileges        []string `toml:"privileges,omitempty"`
	DefaultPrivileges []string `toml:"default_privileges,omitempty"`
	Schemas           []string `toml:"schemas,omitempty"`
}

// ShouldIgnoreTable checks if a table should be ignored based on the patterns.
// Patterns match the unqualified table name (e.g. "temp_*").
func (c *IgnoreConfig) ShouldIgnoreTable(tableName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(tableName, c.Tables)
}

// ShouldIgnoreSchema checks if a schema should be ignored based on the schemas patterns.
func (c *IgnoreConfig) ShouldIgnoreSchema(schemaName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(schemaName, c.Schemas)
}

// ShouldIgnoreReferencedTable reports whether a table used as an FK target should
// be treated as ignored for plan-time stubbing.
//
// Cross-schema references (schema != targetSchema) match schemas patterns or
// schema-qualified table patterns such as "auth.users" / "auth.*". Bare table
// names are not matched across schemas, so ignoring local "users" does not
// stub auth.users. Same-schema references use ordinary table-name patterns.
func (c *IgnoreConfig) ShouldIgnoreReferencedTable(schema, table, targetSchema string) bool {
	if c == nil {
		return false
	}
	if schema != "" && schema != targetSchema {
		if c.ShouldIgnoreSchema(schema) {
			return true
		}
		return c.shouldIgnore(schema+"."+table, c.Tables)
	}
	return c.ShouldIgnoreTable(table)
}

// ShouldIgnoreView checks if a view should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreView(viewName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(viewName, c.Views)
}

// ShouldIgnoreFunction checks if a function should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreFunction(functionName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(functionName, c.Functions)
}

// ShouldIgnoreProcedure checks if a procedure should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreProcedure(procedureName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(procedureName, c.Procedures)
}

// ShouldIgnoreAggregate checks if an aggregate should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreAggregate(aggregateName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(aggregateName, c.Aggregates)
}

// ShouldIgnoreType checks if a type should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreType(typeName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(typeName, c.Types)
}

// ShouldIgnoreSequence checks if a sequence should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreSequence(sequenceName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(sequenceName, c.Sequences)
}

// ShouldIgnoreIndex checks if an index should be ignored based on the patterns
func (c *IgnoreConfig) ShouldIgnoreIndex(indexName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(indexName, c.Indexes)
}

// ShouldIgnoreConstraint checks if a constraint should be ignored based on the patterns.
// Patterns match on the constraint name, letting users preserve constraints that exist
// in the database but are managed out-of-band (e.g. manually re-added after a DMS migration).
func (c *IgnoreConfig) ShouldIgnoreConstraint(constraintName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(constraintName, c.Constraints)
}

// ShouldIgnoreTrigger checks if a trigger should be ignored based on the patterns.
// Patterns match on the trigger name, letting users exclude triggers created
// out-of-band (e.g. triggers that an extension automatically adds to tracked tables).
func (c *IgnoreConfig) ShouldIgnoreTrigger(triggerName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(triggerName, c.Triggers)
}

// ShouldIgnoreStatistic checks if an extended statistics object should be
// ignored based on the patterns. Patterns match on the statistics name.
func (c *IgnoreConfig) ShouldIgnoreStatistic(statisticName string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(statisticName, c.Statistics)
}

// ShouldIgnorePrivilegeByObjectType checks if a privilege should be ignored based on the object name
// and its type. When an object (function, table, etc.) is ignored via its section pattern,
// privileges on that object should also be ignored.
func (c *IgnoreConfig) ShouldIgnorePrivilegeByObjectType(objectName string, objectType string) bool {
	if c == nil {
		return false
	}
	switch objectType {
	case "TABLE":
		return c.shouldIgnore(objectName, c.Tables)
	case "VIEW":
		return c.shouldIgnore(objectName, c.Views)
	case "FUNCTION":
		return c.shouldIgnore(stripFunctionArgs(objectName), c.Functions)
	case "AGGREGATE":
		return c.ShouldIgnoreAggregate(unquoteIdentifier(nextIdentifier(objectName)))
	case "PROCEDURE":
		return c.shouldIgnore(stripFunctionArgs(objectName), c.Procedures)
	case "SEQUENCE":
		return c.shouldIgnore(objectName, c.Sequences)
	case "TYPE":
		return c.shouldIgnore(objectName, c.Types)
	}
	return false
}

// ShouldIgnorePrivilege checks if a privilege should be ignored based on the grantee role name
func (c *IgnoreConfig) ShouldIgnorePrivilege(grantee string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(grantee, c.Privileges)
}

// ShouldIgnoreDefaultPrivilege checks if a default privilege should be ignored based on the grantee role name
func (c *IgnoreConfig) ShouldIgnoreDefaultPrivilege(grantee string) bool {
	if c == nil {
		return false
	}
	return c.shouldIgnore(grantee, c.DefaultPrivileges)
}

// shouldIgnore checks if a name should be ignored based on the patterns
// Patterns support wildcards (*) and negation (!)
// Negation patterns (starting with !) take precedence over inclusion patterns
func (c *IgnoreConfig) shouldIgnore(name string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}

	matched := false

	// First pass: check for positive matches (inclusion patterns)
	for _, pattern := range patterns {
		if strings.HasPrefix(pattern, "!") {
			continue // Skip negation patterns in first pass
		}

		if matchPattern(pattern, name) {
			matched = true
			break
		}
	}

	// Second pass: check for negation patterns (exclusion from ignore)
	for _, pattern := range patterns {
		if !strings.HasPrefix(pattern, "!") {
			continue // Skip non-negation patterns in second pass
		}

		negPattern := pattern[1:] // Remove the '!' prefix
		if matchPattern(negPattern, name) {
			// Negation pattern matches, so don't ignore this item
			return false
		}
	}

	return matched
}

// matchPattern matches a glob-style pattern against a string
// Supports * wildcard matching
func matchPattern(pattern, name string) bool {
	// Use filepath.Match for glob pattern matching
	matched, err := filepath.Match(pattern, name)
	if err != nil {
		// If pattern is invalid, treat it as a literal match
		return pattern == name
	}
	return matched
}
