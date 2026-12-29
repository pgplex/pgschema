package diff

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// DatabaseOwnerRole owns the public schema of a new database (PostgreSQL 15+).
// Its only member is the database owner, so a schema it owns follows that role.
const DatabaseOwnerRole = "pg_database_owner"

// NewOwner returns the role an ownership step gives its object to. sql is the
// step's statement as the diff writes it: ALTER ... OWNER TO role;
func NewOwner(sql string) (string, bool) {
	return trailingRole(sql, " OWNER TO ")
}

// MembershipGrantor returns the explicit grantor of a PostgreSQL 16+
// membership revoke, including when its name contains GRANTED BY.
func MembershipGrantor(sql string) (string, bool) {
	return trailingRole(sql, " GRANTED BY ")
}

func trailingRole(sql, clause string) (string, bool) {
	statement := strings.TrimSuffix(strings.TrimSpace(sql), ";")
	if !strings.HasSuffix(statement, `"`) {
		at := strings.LastIndex(statement, clause)
		if at < 0 || strings.ContainsAny(statement[at+len(clause):], `" `) {
			return "", false
		}
		return statement[at+len(clause):], true
	}
	// A quoted name can hold the clause itself, so find where it opens
	start := len(statement) - 2
	for start >= 0 {
		if statement[start] != '"' {
			start--
		} else if start > 0 && statement[start-1] == '"' {
			start -= 2
		} else {
			break
		}
	}
	if start < 0 || !strings.HasSuffix(statement[:start], clause) {
		return "", false
	}
	return strings.ReplaceAll(statement[start+1:len(statement)-1], `""`, `"`), true
}

// ownedObject is an object with an owner of its own, and how to change it.
// Indexes, triggers, policies and attached sequences follow their table.
type ownedObject struct {
	ownerType DiffType   // step type of its ownership change
	key       string     // identity within the schema, unique across kinds
	path      string     // step path, as the object's other steps spell it
	keyword   string     // object kind after CREATE, DROP and ALTER
	name      string     // name as DDL spells it, with a routine's arguments
	source    DiffSource // the IR object
	owner     string     // current owner; "" on the desired side or when unknown
	// also names what PostgreSQL made for the object and this server version
	// does not hand over with it; each gets its own ALTER
	also []string
	// alsoOwner is the current owner of what PostgreSQL made for the object,
	// when it is another role than owner
	alsoOwner string
}

// objectType is the type of the object's own steps ("function").
func (o ownedObject) objectType() string {
	return strings.TrimSuffix(o.ownerType.String(), ".owner")
}

// listedUnderParent reports whether the summary lists the ownership change
// under its table, view or materialized view, which is counted once however
// many of its parts change.
func (o ownedObject) listedUnderParent() bool {
	switch o.ownerType {
	case DiffTypeTableOwner, DiffTypeViewOwner, DiffTypeMaterializedViewOwner:
		return true
	}
	return false
}

// step gives the object, and what PostgreSQL made for it, to owner.
func (o ownedObject) step(owner string, operation DiffOperation) Diff {
	return o.stepFor(append([]string{o.name}, o.also...), owner, operation)
}

// stepFor gives the named parts of the object to owner.
func (o ownedObject) stepFor(names []string, owner string, operation DiffOperation) Diff {
	var statements []SQLStatement
	for _, name := range names {
		statements = append(statements, SQLStatement{
			SQL:                 fmt.Sprintf("ALTER %s %s OWNER TO %s;", o.keyword, name, ir.QuoteIdentifier(owner)),
			CanRunInTransaction: true,
		})
	}
	return Diff{
		Statements: statements,
		Type:       o.ownerType,
		Operation:  operation,
		Path:       o.path,
		Source:     o.source,
	}
}

func tableOwnerKey(name string) string { return "table\x00" + name }

// ownerScope is what naming an owned object depends on.
type ownerScope struct {
	targetSchema  string
	qualifySchema bool
	majorVersion  int // of the target server, 0 if unknown
	// Names that a pg_catalog routine or type shadows. A statement that
	// left the schema off one of them would name the built-in instead, and
	// a superuser would change the owner of that.
	shadowedFunctions map[string]bool
	shadowedTypes     map[string]bool
}

// rangeOwnerReachesMultirange is the first major version where ALTER TYPE ...
// OWNER TO on a range type also changes its multirange type. Before it the
// multirange keeps its owner and takes an ALTER TYPE of its own, which later
// versions refuse.
const rangeOwnerReachesMultirange = 17

// ownedObjectOf resolves a step's source to the owned object it is about. A
// diff wrapper stands for the object's desired side.
func (scope ownerScope) ownedObjectOf(source DiffSource) (ownedObject, bool) {
	targetSchema, qualifySchema := scope.targetSchema, scope.qualifySchema
	name := func(schema, name string) string {
		return qualifyEntityNameMode(schema, name, targetSchema, qualifySchema)
	}
	routineName := func(schema, name string) string {
		return qualifyEntityNameMode(schema, name, targetSchema, qualifySchema || scope.shadowedFunctions[name])
	}
	typeName := func(schema, name string) string {
		return qualifyEntityNameMode(schema, name, targetSchema, qualifySchema || scope.shadowedTypes[name])
	}
	switch s := source.(type) {
	case *tableDiff:
		return scope.ownedObjectOf(s.Table)
	case *viewDiff:
		return scope.ownedObjectOf(s.New)
	case *functionDiff:
		return scope.ownedObjectOf(s.New)
	case *procedureDiff:
		return scope.ownedObjectOf(s.New)
	case *aggregateDiff:
		return scope.ownedObjectOf(s.New)
	case *sequenceDiff:
		return scope.ownedObjectOf(s.New)
	case *typeDiff:
		return scope.ownedObjectOf(s.New)
	case *ir.Table:
		if s == nil || s.IsExternal {
			return ownedObject{}, false
		}
		return ownedObject{ownerType: DiffTypeTableOwner, key: tableOwnerKey(s.Name), path: Path(s.Schema, s.Name), keyword: "TABLE", name: name(s.Schema, s.Name), source: s, owner: s.Owner}, true
	case *ir.View:
		if s == nil {
			return ownedObject{}, false
		}
		if s.Materialized {
			return ownedObject{ownerType: DiffTypeMaterializedViewOwner, key: "materialized_view\x00" + s.Name, path: Path(s.Schema, s.Name), keyword: "MATERIALIZED VIEW", name: name(s.Schema, s.Name), source: s, owner: s.Owner}, true
		}
		return ownedObject{ownerType: DiffTypeViewOwner, key: "view\x00" + s.Name, path: Path(s.Schema, s.Name), keyword: "VIEW", name: name(s.Schema, s.Name), source: s, owner: s.Owner}, true
	case *ir.Function:
		if s == nil {
			return ownedObject{}, false
		}
		// The catalog's own spelling of the arguments. The parsed parameters
		// lose part of an unnamed type whose quoted name has a space in it.
		arguments := s.IdentityArguments
		if arguments == "" {
			arguments = s.GetArguments()
		}
		signature := "(" + arguments + ")"
		return ownedObject{ownerType: DiffTypeFunctionOwner, key: "function\x00" + s.Name + signature, path: Path(s.Schema, s.Name), keyword: "FUNCTION", name: routineName(s.Schema, s.Name) + signature, source: s, owner: s.Owner}, true
	case *ir.Procedure:
		if s == nil {
			return ownedObject{}, false
		}
		signature := "(" + formatProcedureParametersForDrop(s) + ")"
		return ownedObject{ownerType: DiffTypeProcedureOwner, key: "procedure\x00" + s.Name + "(" + s.GetArguments() + ")", path: Path(s.Schema, s.Name), keyword: "PROCEDURE", name: routineName(s.Schema, s.Name) + signature, source: s, owner: s.Owner}, true
	case *ir.Aggregate:
		if s == nil {
			return ownedObject{}, false
		}
		signature := "(" + aggregateArgs(s.Arguments) + ")"
		return ownedObject{ownerType: DiffTypeAggregateOwner, key: "aggregate\x00" + s.Name + signature, path: Path(s.Schema, s.Name), keyword: "AGGREGATE", name: routineName(s.Schema, s.Name) + signature, source: s, owner: s.Owner}, true
	case *ir.Sequence:
		if s == nil {
			return ownedObject{}, false
		}
		return ownedObject{ownerType: DiffTypeSequenceOwner, key: "sequence\x00" + s.Name, path: Path(s.Schema, s.Name), keyword: "SEQUENCE", name: name(s.Schema, s.Name), source: s, owner: s.Owner}, true
	case *ir.Type:
		if s == nil {
			return ownedObject{}, false
		}
		if s.Kind == ir.TypeKindDomain {
			return ownedObject{ownerType: DiffTypeDomainOwner, key: "type\x00" + s.Name, path: Path(s.Schema, s.Name), keyword: "DOMAIN", name: typeName(s.Schema, s.Name), source: s, owner: s.Owner}, true
		}
		object := ownedObject{ownerType: DiffTypeTypeOwner, key: "type\x00" + s.Name, path: Path(s.Schema, s.Name), keyword: "TYPE", name: typeName(s.Schema, s.Name), source: s, owner: s.Owner, alsoOwner: s.MultirangeOwner}
		if s.Kind == ir.TypeKindRange && s.MultirangeTypeName != "" && scope.majorVersion > 0 && scope.majorVersion < rangeOwnerReachesMultirange {
			object.also = []string{stripSchemaPrefixMode(s.MultirangeTypeName, targetSchema, qualifySchema)}
		}
		return object, true
	}
	return ownedObject{}, false
}

// ownedObjects lists the owned objects of a schema in a fixed order. Each is
// keyed by its kind and its key in the schema, which is how the diff tells
// objects apart: a routine's key carries its argument types.
func (scope ownerScope) ownedObjects(schema *ir.Schema) []ownedObject {
	var objects []ownedObject
	add := func(schemaKey string, source DiffSource) {
		if object, ok := scope.ownedObjectOf(source); ok {
			kind, _, _ := strings.Cut(object.key, "\x00")
			object.key = kind + "\x00" + schemaKey
			objects = append(objects, object)
		}
	}
	for _, key := range sortedKeys(schema.Types) {
		add(key, schema.Types[key])
	}
	for _, key := range sortedKeys(schema.Sequences) {
		add(key, schema.Sequences[key])
	}
	for _, key := range sortedKeys(schema.Tables) {
		add(key, schema.Tables[key])
	}
	for _, key := range sortedKeys(schema.Functions) {
		add(key, schema.Functions[key])
	}
	for _, key := range sortedKeys(schema.Procedures) {
		add(key, schema.Procedures[key])
	}
	for _, key := range sortedKeys(schema.Aggregates) {
		add(key, schema.Aggregates[key])
	}
	for _, key := range sortedKeys(schema.Views) {
		add(key, schema.Views[key])
	}
	return objects
}

// ownerStatementKind tells what a statement does to an object of the given
// kind: "create" makes a new one, "replace" keeps an existing one and its
// owner, "drop" removes it. Anything else, a comment or an ALTER, is "".
func ownerStatementKind(sql, keyword string) string {
	head := strings.TrimSpace(sql)
	if len(head) > 64 {
		head = head[:64]
	}
	head = strings.ToUpper(head)
	switch {
	case strings.HasPrefix(head, "DROP "+keyword+" "):
		return "drop"
	case strings.HasPrefix(head, "CREATE OR REPLACE "+keyword+" "):
		return "replace"
	case strings.HasPrefix(head, "CREATE "+keyword+" "),
		keyword == "TABLE" && strings.HasPrefix(head, "CREATE UNLOGGED TABLE "):
		return "create"
	}
	return ""
}

// managedOwner returns the role the desired state gives the target schema and
// its objects, or "" when ownership is not managed.
func managedOwner(newIR *ir.IR, targetSchema string) string {
	if schema, ok := newIR.Schemas[targetSchema]; ok {
		return schema.Owner
	}
	return ""
}

// addOwnershipSteps adds the ALTER ... OWNER TO steps a plan needs when the
// desired state names an owner for the schema ([schema] owner).
//
// An object the plan creates belongs to whoever applies the plan, so its
// ownership step follows its CREATE. That holds for an object dropped and
// created again, and not for CREATE OR REPLACE over an existing object, which
// keeps the owner. The schema and the existing objects whose owner differs
// are changed first, ahead of every other step: a sequence can only be
// attached to a table with the same owner.
func addOwnershipSteps(steps []Diff, oldIR, newIR *ir.IR, scope ownerScope) []Diff {
	targetSchema := scope.targetSchema
	owner := managedOwner(newIR, targetSchema)
	if owner == "" {
		return steps
	}
	newSchema := newIR.Schemas[targetSchema]
	oldSchema, ok := oldIR.Schemas[targetSchema]
	if !ok {
		oldSchema = &ir.Schema{Name: targetSchema}
	}

	// The diff tells objects apart by their key in the schema, so a step's
	// object is matched to that key through the IR object it carries.
	schemaKeys := make(map[DiffSource]string)
	desired := scope.ownedObjects(newSchema)
	current := make(map[string]ownedObject)
	for _, object := range scope.ownedObjects(oldSchema) {
		current[object.key] = object
		schemaKeys[object.source] = object.key
	}
	for _, object := range desired {
		schemaKeys[object.source] = object.key
	}
	objectOf := func(source DiffSource) (ownedObject, bool) {
		object, ok := scope.ownedObjectOf(source)
		if !ok {
			return object, false
		}
		if key, known := schemaKeys[object.source]; known {
			object.key = key
		}
		return object, true
	}

	// Walk the plan: the object a step is about exists or not as its
	// statements run, starting from the current state.
	exists := make(map[string]bool, len(current))
	for key := range current {
		exists[key] = true
	}
	createdBy := make([]bool, len(steps)) // the step leaves a new object behind
	created := make(map[string]bool)
	changed := make(map[string]bool) // the plan has a step of the object's own type
	for i, step := range steps {
		object, ok := objectOf(step.Source)
		if !ok {
			continue
		}
		if step.Type.String() == object.objectType() {
			changed[object.key] = true
		}
		for _, statement := range step.Statements {
			switch ownerStatementKind(statement.SQL, object.keyword) {
			case "drop":
				exists[object.key] = false
			case "replace":
				createdBy[i] = createdBy[i] || !exists[object.key]
				exists[object.key] = true
			case "create":
				createdBy[i] = true
				exists[object.key] = true
			}
		}
		if createdBy[i] {
			created[object.key] = true
		}
	}

	var first []Diff
	// A schema owned by pg_database_owner already belongs to the desired owner
	// when that role owns the database.
	followsDatabase := oldSchema.Owner == DatabaseOwnerRole && oldSchema.DatabaseOwner == owner
	if oldSchema.Owner != "" && oldSchema.Owner != owner && !followsDatabase {
		first = append(first, Diff{
			Statements: []SQLStatement{{
				SQL:                 fmt.Sprintf("ALTER SCHEMA %s OWNER TO %s;", ir.QuoteIdentifier(targetSchema), ir.QuoteIdentifier(owner)),
				CanRunInTransaction: true,
			}},
			Type:      DiffTypeSchemaOwner,
			Operation: DiffOperationAlter,
			Path:      Path(targetSchema),
			Source:    &schemaDiff{Old: oldSchema, New: newSchema},
		})
	}
	changedFirst := make(map[string]bool)
	for _, object := range desired {
		was, existed := current[object.key]
		if !existed || was.owner == "" || created[object.key] {
			continue
		}
		// What still has another owner: the object, and what PostgreSQL made
		// for it, which can have been left behind by an earlier ALTER
		var names []string
		if was.owner != owner {
			names = append(names, object.name)
		}
		if alsoOwner := cmp.Or(was.alsoOwner, was.owner); alsoOwner != owner {
			names = append(names, object.also...)
		}
		if len(names) == 0 {
			continue
		}
		step := object.stepFor(names, owner, DiffOperationAlter)
		// A function whose body also changes is one changed function
		step.Continuation = changed[object.key] && !object.listedUnderParent()
		first = append(first, step)
		changedFirst[object.key] = true
	}

	out := make([]Diff, 0, len(first)+len(steps)+len(created))
	out = append(out, first...)
	for i, step := range steps {
		out = append(out, step)
		object, ok := objectOf(step.Source)
		if !ok {
			continue
		}
		// Both carry on the change the step before them lists
		if createdBy[i] {
			ownerStep := object.step(owner, DiffOperationCreate)
			ownerStep.Continuation = true
			out = append(out, ownerStep)
		} else if releasedSequenceNeedsOwner(step, object, oldSchema, owner, changedFirst) {
			ownerStep := object.step(owner, DiffOperationAlter)
			ownerStep.Continuation = true
			out = append(out, ownerStep)
		}
	}
	return out
}

// releasedSequenceNeedsOwner reports whether step releases a sequence from its
// table (OWNED BY NONE) and leaves it with another owner than the desired one.
// An attached sequence has its table's owner and cannot be given another, so
// it is only after the release that its owner can change. A table whose owner
// the plan changes first has taken its sequences along.
func releasedSequenceNeedsOwner(step Diff, object ownedObject, oldSchema *ir.Schema, owner string, changedFirst map[string]bool) bool {
	if object.ownerType != DiffTypeSequenceOwner {
		return false
	}
	released := false
	for _, statement := range step.Statements {
		if strings.HasSuffix(strings.TrimSpace(statement.SQL), " OWNED BY NONE;") {
			released = true
		}
	}
	if !released {
		return false
	}
	sequence, ok := object.source.(*ir.Sequence)
	if !ok {
		return false
	}
	was, ok := oldSchema.Sequences[sequence.Name]
	if !ok || was.OwnedByTable == "" {
		return false
	}
	table, ok := oldSchema.Tables[was.OwnedByTable]
	if !ok || table.Owner == "" || table.Owner == owner {
		return false
	}
	return !changedFirst[tableOwnerKey(table.Name)]
}
