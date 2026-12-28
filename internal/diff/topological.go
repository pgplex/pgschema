package diff

import (
	"sort"
	"strings"

	"github.com/pgplex/pgschema/ir"
)

// TopologicallySortTables sorts tables across all schemas in dependency order
// Tables that are referenced by foreign keys will come before the tables that reference them
func TopologicallySortTables(tables []*ir.Table) []*ir.Table {
	if len(tables) <= 1 {
		return tables
	}

	// Build maps for efficient lookup
	tableMap := make(map[string]*ir.Table)
	var insertionOrder []string
	for _, table := range tables {
		key := table.Schema + "." + table.Name
		tableMap[key] = table
		insertionOrder = append(insertionOrder, key)
	}

	// Build dependency graph. Partition and inheritance edges are hard: a
	// child's CREATE TABLE names its parent and cannot be postponed. Foreign
	// key edges are soft: the constraint can be added after both tables
	// exist, which is how a cycle through them is broken.
	inDegree := make(map[string]int)
	hardInDegree := make(map[string]int)
	adjList := make(map[string][]string)
	hardEdge := make(map[string]bool)

	// Initialize
	for key := range tableMap {
		inDegree[key] = 0
		adjList[key] = []string{}
	}
	addHardEdge := func(keyB, keyA string) {
		if _, exists := tableMap[keyB]; exists && keyA != keyB {
			adjList[keyB] = append(adjList[keyB], keyA)
			inDegree[keyA]++
			hardInDegree[keyA]++
			hardEdge[keyB+"->"+keyA] = true
		}
	}

	// Build edges: if tableA has a foreign key to tableB, add edge tableB -> tableA
	// Also: if tableA is a partition child of tableB, add edge tableB -> tableA
	for keyA, tableA := range tableMap {
		// Partition parent → child dependency
		if tableA.PartitionOf != "" {
			parentSchema := tableA.PartitionOfSchema
			if parentSchema == "" {
				parentSchema = tableA.Schema
			}
			addHardEdge(parentSchema+"."+tableA.PartitionOf, keyA)
		}

		// Inheritance parent → child dependency (see inherit.go)
		for _, parent := range tableA.Inherits {
			addHardEdge(parent.Schema+"."+parent.Name, keyA)
		}

		for _, constraint := range tableA.Constraints {
			if constraint.Type == ir.ConstraintTypeForeignKey && constraint.ReferencedTable != "" {
				// Build referenced table key
				referencedSchema := constraint.ReferencedSchema
				if referencedSchema == "" {
					referencedSchema = tableA.Schema // Default to same schema
				}
				keyB := referencedSchema + "." + constraint.ReferencedTable

				// Only add edge if referenced table exists in our set and is different
				if _, exists := tableMap[keyB]; exists && keyA != keyB {
					adjList[keyB] = append(adjList[keyB], keyA)
					inDegree[keyA]++
				}
			}
		}
	}

	// Kahn's algorithm with deterministic cycle breaking
	var queue []string
	var result []string
	processed := make(map[string]bool, len(tableMap))

	// Seed queue with nodes that have no incoming edges
	for key, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, key)
		}
	}
	sort.Strings(queue)

	for len(result) < len(tableMap) {
		if len(queue) == 0 {
			// Cycle detected: pick the next unprocessed table using original insertion order
			//
			// CYCLE BREAKING STRATEGY:
			// Setting inDegree[next] = 0 effectively declares "this table has no remaining dependencies"
			// for the purpose of breaking the cycle. This is safe because:
			//
			// 1. The 'processed' map prevents any table from being added to the result twice, even if
			//    its inDegree becomes zero or negative multiple times (see line 92 check).
			//
			// 2. For circular foreign key dependencies (e.g., A↔B), the table creation order doesn't
			//    matter because pgschema follows PostgreSQL's pattern of creating tables first and
			//    adding foreign key constraints afterwards via ALTER TABLE statements.
			//
			// 3. Using insertion order (alphabetical by schema.name) ensures deterministic output
			//    when multiple valid orderings exist.
			//
			// This approach aligns with PostgreSQL's pg_dump, which breaks dependency cycles by
			// separating table creation from constraint creation.
			//
			// Only the soft (foreign key) edges may be cut: among the
			// unprocessed tables, the first in insertion order that no longer
			// waits on a partition or inheritance parent.
			next := ""
			for _, key := range insertionOrder {
				if !processed[key] && hardInDegree[key] <= 0 {
					next = key
					break
				}
			}
			if next == "" {
				next = nextInOrder(insertionOrder, processed)
			}
			if next == "" {
				break
			}
			queue = append(queue, next)
			inDegree[next] = 0
		}

		current := queue[0]
		queue = queue[1:]
		if processed[current] {
			continue
		}
		processed[current] = true
		result = append(result, current)

		neighbors := append([]string(nil), adjList[current]...)
		sort.Strings(neighbors)

		for _, neighbor := range neighbors {
			inDegree[neighbor]--
			// A pair joined by both an inheritance and a foreign key edge
			// appears twice among the neighbors; count the hard edge once
			if hardEdge[current+"->"+neighbor] {
				hardInDegree[neighbor]--
				delete(hardEdge, current+"->"+neighbor)
			}
			// Add neighbor to queue if all its dependencies are satisfied.
			// The '!processed[neighbor]' check is critical: it prevents re-adding tables
			// that have already been processed, even if their inDegree becomes <= 0 again
			// due to cycle breaking (where we artificially set inDegree to 0).
			if inDegree[neighbor] <= 0 && !processed[neighbor] {
				queue = append(queue, neighbor)
				sort.Strings(queue)
			}
		}
	}

	// Convert result back to table slice
	sortedTables := make([]*ir.Table, 0, len(result))
	for _, key := range result {
		sortedTables = append(sortedTables, tableMap[key])
	}

	return sortedTables
}

// topologicallySortViews sorts views across all schemas in dependency order
// Views that depend on other views will come after their dependencies
func topologicallySortViews(views []*ir.View) []*ir.View {
	if len(views) <= 1 {
		return views
	}

	// Build maps for efficient lookup
	viewMap := make(map[string]*ir.View)
	var insertionOrder []string
	for _, view := range views {
		key := view.Schema + "." + view.Name
		viewMap[key] = view
		insertionOrder = append(insertionOrder, key)
	}

	// Build dependency graph
	inDegree := make(map[string]int)
	adjList := make(map[string][]string)

	// Initialize
	for key := range viewMap {
		inDegree[key] = 0
		adjList[key] = []string{}
	}

	// Build edges: if viewA depends on viewB, add edge viewB -> viewA
	for keyA, viewA := range viewMap {
		for keyB, viewB := range viewMap {
			if keyA != keyB && viewDependsOnView(viewA, viewB.Name) {
				adjList[keyB] = append(adjList[keyB], keyA)
				inDegree[keyA]++
			}
		}
	}

	// Kahn's algorithm with deterministic cycle breaking
	var queue []string
	var result []string
	processed := make(map[string]bool, len(viewMap))

	for key, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, key)
		}
	}
	sort.Strings(queue)

	for len(result) < len(viewMap) {
		if len(queue) == 0 {
			// Cycle detected: See detailed explanation in TopologicallySortTables.
			// Views with circular dependencies are uncommon but possible via recursive CTEs
			// or mutual references in view definitions. We apply the same cycle-breaking
			// strategy: pick next in insertion order and set inDegree to 0.
			next := nextInOrder(insertionOrder, processed)
			if next == "" {
				break
			}
			queue = append(queue, next)
			inDegree[next] = 0
		}

		current := queue[0]
		queue = queue[1:]
		if processed[current] {
			continue
		}
		processed[current] = true
		result = append(result, current)

		neighbors := append([]string(nil), adjList[current]...)
		sort.Strings(neighbors)

		for _, neighbor := range neighbors {
			inDegree[neighbor]--
			// Add neighbor to queue if all its dependencies are satisfied.
			// The '!processed[neighbor]' check is critical: it prevents re-adding views
			// that have already been processed, even if their inDegree becomes <= 0 again
			// due to cycle breaking (where we artificially set inDegree to 0).
			if inDegree[neighbor] <= 0 && !processed[neighbor] {
				queue = append(queue, neighbor)
				sort.Strings(queue)
			}
		}
	}

	// Convert result back to view slice
	sortedViews := make([]*ir.View, 0, len(result))
	for _, key := range result {
		sortedViews = append(sortedViews, viewMap[key])
	}

	return sortedViews
}

// reverseSlice returns a new slice with elements in reverse order
func reverseSlice[T any](slice []T) []T {
	reversed := make([]T, len(slice))
	for i, v := range slice {
		reversed[len(slice)-1-i] = v
	}
	return reversed
}

func nextInOrder(order []string, processed map[string]bool) string {
	for _, key := range order {
		if !processed[key] {
			return key
		}
	}
	return ""
}

// topologicallySortTypes sorts types across all schemas in dependency order
// Types that are referenced by composite types will come before the types that reference them
func topologicallySortTypes(types []*ir.Type) []*ir.Type {
	if len(types) <= 1 {
		return types
	}

	typeMap, insertionOrder, adjList := buildTypeGraph(types)

	inDegree := make(map[string]int, len(typeMap))
	for key := range typeMap {
		inDegree[key] = 0
	}
	for _, dependents := range adjList {
		for _, dependent := range dependents {
			inDegree[dependent]++
		}
	}

	// Kahn's algorithm with deterministic cycle breaking
	var queue []string
	var result []string
	processed := make(map[string]bool, len(typeMap))

	// Seed queue with nodes that have no incoming edges
	for key, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, key)
		}
	}
	sort.Strings(queue)

	for len(result) < len(typeMap) {
		if len(queue) == 0 {
			// Cycle detected: pick the next unprocessed type using original insertion order
			//
			// CYCLE BREAKING STRATEGY FOR TYPES:
			// Setting inDegree[next] = 0 effectively declares "this type has no remaining dependencies"
			// for the purpose of breaking the cycle. This is safe because:
			//
			// 1. The 'processed' map prevents any type from being added to the result twice, even if
			//    its inDegree becomes zero or negative multiple times (see line 344 check).
			//
			// 2. For circular type dependencies in PostgreSQL, the dependency cycle can only occur
			//    through composite types referencing each other. Unlike table foreign keys, type
			//    dependencies cannot be added after creation - the entire type definition must be
			//    complete at CREATE TYPE time.
			//
			// 3. PostgreSQL itself prohibits creating types with true circular dependencies
			//    (composite type A containing type B, which contains type A) because it would
			//    result in infinite size. The only cycles that can occur in practice involve
			//    array types or indirection (e.g., A contains B[], B contains A[]), which
			//    PostgreSQL allows because arrays don't expand the size infinitely.
			//
			// 4. Using insertion order (alphabetical by schema.name) ensures deterministic output
			//    when multiple valid orderings exist.
			//
			// For types with unavoidable circular references (via arrays), the order doesn't
			// affect correctness since PostgreSQL's type system handles these internally.
			next := nextInOrder(insertionOrder, processed)
			if next == "" {
				break
			}
			queue = append(queue, next)
			inDegree[next] = 0
		}

		current := queue[0]
		queue = queue[1:]
		if processed[current] {
			continue
		}
		processed[current] = true
		result = append(result, current)

		neighbors := append([]string(nil), adjList[current]...)
		sort.Strings(neighbors)

		for _, neighbor := range neighbors {
			inDegree[neighbor]--
			// Add neighbor to queue if all its dependencies are satisfied.
			// The '!processed[neighbor]' check is critical: it prevents re-adding types
			// that have already been processed, even if their inDegree becomes <= 0 again
			// due to cycle breaking (where we artificially set inDegree to 0).
			if inDegree[neighbor] <= 0 && !processed[neighbor] {
				queue = append(queue, neighbor)
				sort.Strings(queue)
			}
		}
	}

	// Convert result back to type slice
	sortedTypes := make([]*ir.Type, 0, len(result))
	for _, key := range result {
		sortedTypes = append(sortedTypes, typeMap[key])
	}

	return sortedTypes
}

// buildTypeGraph maps the types by graph key and returns their insertion
// order and the dependency edges: adjList[dep] lists the keys of the types that
// reference dep (a composite attribute, a domain base type, a range subtype),
// so dep must be created first and dropped last. A reference to a range's
// multirange counts as a reference to the range, which creates it.
func buildTypeGraph(types []*ir.Type) (typeMap map[string]*ir.Type, insertionOrder []string, adjList map[string][]string) {
	typeMap = make(map[string]*ir.Type, len(types))
	adjList = make(map[string][]string, len(types))
	for _, t := range types {
		key := typeGraphKey(t.Schema, t.Name)
		typeMap[key] = t
		insertionOrder = append(insertionOrder, key)
		adjList[key] = []string{}
	}

	multirangeOwner := make(map[string]string)
	for key, t := range typeMap {
		if t.Kind == ir.TypeKindRange && t.MultirangeTypeName != "" {
			if owner := extractTypeName(t.MultirangeTypeName, t.Schema); owner != "" {
				multirangeOwner[owner] = key
			}
		}
	}

	addEdge := func(keyA, dataType, schema string) {
		referencedType := extractTypeName(dataType, schema)
		if referencedType == "" {
			return
		}
		if _, exists := typeMap[referencedType]; !exists {
			referencedType = multirangeOwner[referencedType]
		}
		if _, exists := typeMap[referencedType]; exists && keyA != referencedType {
			adjList[referencedType] = append(adjList[referencedType], keyA)
		}
	}
	for keyA, typeA := range typeMap {
		switch typeA.Kind {
		case ir.TypeKindComposite:
			for _, col := range typeA.Columns {
				addEdge(keyA, col.DataType, typeA.Schema)
			}
		case ir.TypeKindDomain:
			addEdge(keyA, typeA.BaseType, typeA.Schema)
		case ir.TypeKindRange:
			addEdge(keyA, typeA.Subtype, typeA.Schema)
		}
	}
	return typeMap, insertionOrder, adjList
}

// dependentTypes returns the types among all that depend, directly or through
// other types, on one of the seeds, in the order of all. The seeds themselves
// are not included.
func dependentTypes(all []*ir.Type, seeds []*ir.Type) []*ir.Type {
	if len(seeds) == 0 || len(all) == 0 {
		return nil
	}
	_, _, adjList := buildTypeGraph(all)
	reached := make(map[string]bool, len(seeds))
	var queue []string
	for _, seed := range seeds {
		key := typeGraphKey(seed.Schema, seed.Name)
		reached[key] = true
		queue = append(queue, key)
	}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, dependent := range adjList[current] {
			if !reached[dependent] {
				reached[dependent] = true
				queue = append(queue, dependent)
			}
		}
	}
	seedKeys := make(map[string]bool, len(seeds))
	for _, seed := range seeds {
		seedKeys[typeGraphKey(seed.Schema, seed.Name)] = true
	}
	var result []*ir.Type
	for _, t := range all {
		key := typeGraphKey(t.Schema, t.Name)
		if reached[key] && !seedKeys[key] {
			result = append(result, t)
		}
	}
	return result
}

// typeGraphKey builds the lookup key used to identify a type in the dependency
// graph. It joins schema and name with a NUL byte, which cannot appear in a
// PostgreSQL identifier, so distinct (schema, name) pairs never collide even when
// an identifier legally contains a '.' (e.g. schema "a.b" type "c" vs schema "a"
// type "b.c").
func typeGraphKey(schema, name string) string {
	return schema + "\x00" + name
}

// extractTypeName maps a data type string to its dependency-graph key
// (see typeGraphKey). It handles array notation (e.g., "status_type[]") and
// schema prefixes.
func extractTypeName(dataType, defaultSchema string) string {
	if dataType == "" {
		return ""
	}

	// Remove array notation
	typeName := dataType
	for len(typeName) > 2 && typeName[len(typeName)-2:] == "[]" {
		typeName = typeName[:len(typeName)-2]
	}

	// Strip a trailing typmod suffix (e.g. "(10,2)") that the inspector appends
	// when qualifying user-defined scalar types, so it matches the bare typeMap
	// key. Only a purely numeric/comma/space typmod is stripped, so a quoted
	// identifier that legally contains parentheses (which ends in '"', not ')')
	// is left intact.
	if i := strings.LastIndexByte(typeName, '('); i > 0 && strings.HasSuffix(typeName, ")") {
		inner := typeName[i+1 : len(typeName)-1]
		if inner != "" && strings.IndexFunc(inner, func(r rune) bool {
			return !(r >= '0' && r <= '9' || r == ',' || r == ' ')
		}) == -1 {
			typeName = typeName[:i]
		}
	}

	// Check if it's a schema-qualified name. The inspector emits user-defined
	// type references via quote_ident (e.g. public."user"), so normalize each
	// component by stripping quote_ident quoting before building the key.
	if idx := findLastUnquotedDot(typeName); idx != -1 {
		return typeGraphKey(unquoteIdent(typeName[:idx]), unquoteIdent(typeName[idx+1:]))
	}

	// Not qualified - use default schema
	return typeGraphKey(unquoteIdent(defaultSchema), unquoteIdent(typeName))
}

// findLastUnquotedDot finds the last '.' that is not inside a double-quoted
// identifier, returning -1 if none. This avoids splitting on a dot that is part
// of a quoted identifier (e.g. the name in public."odd.name").
func findLastUnquotedDot(s string) int {
	inQuote := false
	last := -1
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			inQuote = !inQuote
		case s[i] == '.' && !inQuote:
			last = i
		}
	}
	return last
}

// unquoteIdent removes quote_ident double-quoting from a single identifier
// (e.g. "user" -> user, "Weird""Name" -> Weird"Name). Bare identifiers are
// returned unchanged so this is safe on already-unquoted names.
func unquoteIdent(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return s
}

// topologicallySortFunctions sorts functions across all schemas in dependency order
// Functions that are referenced by other functions will come before the functions that reference them
func topologicallySortFunctions(functions []*ir.Function) []*ir.Function {
	if len(functions) <= 1 {
		return functions
	}

	// Build maps for efficient lookup
	funcMap := make(map[string]*ir.Function)
	var insertionOrder []string
	for _, fn := range functions {
		key := fn.Schema + "." + fn.Name + "(" + fn.GetArguments() + ")"
		funcMap[key] = fn
		insertionOrder = append(insertionOrder, key)
	}

	// Build dependency graph
	inDegree := make(map[string]int)
	adjList := make(map[string][]string)

	// Initialize
	for key := range funcMap {
		inDegree[key] = 0
		adjList[key] = []string{}
	}

	// Build edges: if funcA depends on funcB, add edge funcB -> funcA
	for keyA, funcA := range funcMap {
		for _, depKey := range funcA.Dependencies {
			// depKey is already schema-qualified: schema.name(args)
			if _, exists := funcMap[depKey]; exists && keyA != depKey {
				adjList[depKey] = append(adjList[depKey], keyA)
				inDegree[keyA]++
			}
		}
	}

	// Kahn's algorithm with deterministic cycle breaking
	var queue []string
	var result []string
	processed := make(map[string]bool, len(funcMap))

	// Seed queue with nodes that have no incoming edges
	for key, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, key)
		}
	}
	sort.Strings(queue)

	for len(result) < len(funcMap) {
		if len(queue) == 0 {
			// Cycle detected: pick the next unprocessed function using original insertion order
			//
			// CYCLE BREAKING STRATEGY FOR FUNCTIONS:
			// Setting inDegree[next] = 0 effectively declares "this function has no remaining dependencies"
			// for the purpose of breaking the cycle. This is safe because:
			//
			// 1. The 'processed' map prevents any function from being added to the result twice, even if
			//    its inDegree becomes zero or negative multiple times (see processed[current] check below).
			//
			// 2. PostgreSQL allows mutually recursive functions through CREATE OR REPLACE FUNCTION.
			//    When functions A and B call each other, the creation order doesn't matter because
			//    PostgreSQL validates function bodies at call time, not at creation time (for most languages).
			//
			// 3. Using insertion order (alphabetical by schema.name(args)) ensures deterministic output
			//    when multiple valid orderings exist.
			//
			// This approach aligns with how PostgreSQL handles function dependencies - it doesn't
			// require strict ordering for mutually dependent functions.
			next := nextInOrder(insertionOrder, processed)
			if next == "" {
				break
			}
			queue = append(queue, next)
			inDegree[next] = 0
		}

		current := queue[0]
		queue = queue[1:]
		if processed[current] {
			continue
		}
		processed[current] = true
		result = append(result, current)

		neighbors := append([]string(nil), adjList[current]...)
		sort.Strings(neighbors)

		for _, neighbor := range neighbors {
			inDegree[neighbor]--
			if inDegree[neighbor] <= 0 && !processed[neighbor] {
				queue = append(queue, neighbor)
				sort.Strings(queue)
			}
		}
	}

	// Convert result back to function slice
	sortedFunctions := make([]*ir.Function, 0, len(result))
	for _, key := range result {
		sortedFunctions = append(sortedFunctions, funcMap[key])
	}

	return sortedFunctions
}

// topologicallySortModifiedTables sorts modified tables based on constraint dependencies
// Tables with added UNIQUE/PK constraints that are referenced by other tables' added FKs
// will come before those tables
//
// Changes to a partition gaining a column also follow the parent.
// tables keys every table of the desired state by schema.name; it resolves an
// inheritance child's nearest modified ancestors through parents that have no
// changes of their own (see inherit.go).
//
// It also returns the added foreign keys whose ordering edge had to be cut to
// break a cycle: they are created in the post-add step, once the key they
// reference exists, instead of with their table's changes.
func topologicallySortModifiedTables(tableDiffs []*tableDiff, tables map[string]*ir.Table) ([]*tableDiff, []*deferredConstraint) {
	if len(tableDiffs) <= 1 {
		return tableDiffs, nil
	}
	var cutFKs []*deferredConstraint

	// Build maps for efficient lookup
	tableDiffMap := make(map[string]*tableDiff)
	var insertionOrder []string
	for _, td := range tableDiffs {
		key := td.Table.Schema + "." + td.Table.Name
		tableDiffMap[key] = td
		insertionOrder = append(insertionOrder, key)
	}

	// Parent-child edges are hard: a cycle through a foreign key is broken
	// by postponing the foreign key, so the parent still changes first.
	inDegree := make(map[string]int)
	hardInDegree := make(map[string]int)
	adjList := make(map[string][]string)
	hardEdge := make(map[string]bool)

	// Initialize
	for key := range tableDiffMap {
		inDegree[key] = 0
		adjList[key] = []string{}
	}

	// fkEdges records, per soft edge tableB -> tableA, the foreign keys of
	// tableA that need tableB's new key, to defer them if the edge is cut
	fkEdges := make(map[string][]*ir.Constraint)

	// Build edges: if tableA adds a FK to tableB's newly-added UNIQUE/PK, add edge tableB -> tableA
	for keyA, tdA := range tableDiffMap {
		// A child-local object may need a column an ancestor is adding.
		ancestors := nearestModifiedAncestors(tdA.Table, tableDiffMap, tables)
		if len(tdA.PartitionAddedColumns) > 0 || tdA.AfterPartitionParent {
			// A parent with nothing left to do itself has no diff; go past it
			parentKey := partitionParentKey(tdA.Table)
			for tableDiffMap[parentKey] == nil && tables[parentKey] != nil {
				parentKey = partitionParentKey(tables[parentKey])
			}
			if tableDiffMap[parentKey] != nil {
				ancestors = append(ancestors, parentKey)
			}
		}
		for _, keyB := range ancestors {
			if keyA != keyB {
				adjList[keyB] = append(adjList[keyB], keyA)
				inDegree[keyA]++
				hardInDegree[keyA]++
				hardEdge[keyB+"->"+keyA] = true
			}
		}

		// Look at FK constraints being added to tableA
		for _, fkConstraint := range tdA.AddedConstraints {
			if fkConstraint.Type != ir.ConstraintTypeForeignKey {
				continue
			}

			// Build referenced table key
			referencedSchema := fkConstraint.ReferencedSchema
			if referencedSchema == "" {
				referencedSchema = tdA.Table.Schema
			}
			keyB := referencedSchema + "." + fkConstraint.ReferencedTable

			// Check if referenced table exists in our modified tables set
			tdB, exists := tableDiffMap[keyB]
			if !exists || keyA == keyB {
				continue
			}

			// Check if tableB is adding a UNIQUE or PK constraint that matches the FK reference
			for _, constraint := range tdB.AddedConstraints {
				if constraint.Type != ir.ConstraintTypeUnique && constraint.Type != ir.ConstraintTypePrimaryKey {
					continue
				}

				// Check if this constraint matches the FK's referenced columns
				if constraintMatchesFKReference(constraint, fkConstraint) {
					// Add edge: tableB (with new UNIQUE/PK) -> tableA (with new FK)
					adjList[keyB] = append(adjList[keyB], keyA)
					inDegree[keyA]++
					fkEdges[keyB+"->"+keyA] = append(fkEdges[keyB+"->"+keyA], fkConstraint)
					break
				}
			}
		}
	}

	// Kahn's algorithm with deterministic cycle breaking
	var queue []string
	var result []string
	processed := make(map[string]bool, len(tableDiffMap))

	// Seed queue with nodes that have no incoming edges
	for key, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, key)
		}
	}
	sort.Strings(queue)

	for len(result) < len(tableDiffMap) {
		if len(queue) == 0 {
			// Cycle detected: pick the next unprocessed table using original
			// insertion order, among those not waiting on an inheritance parent
			next := ""
			for _, key := range insertionOrder {
				if !processed[key] && hardInDegree[key] <= 0 {
					next = key
					break
				}
			}
			if next == "" {
				next = nextInOrder(insertionOrder, processed)
			}
			if next == "" {
				break
			}
			// The foreign keys behind the soft edges still pointing at next
			// wait for the post-add step
			for keyB := range tableDiffMap {
				if !processed[keyB] {
					for _, fk := range fkEdges[keyB+"->"+next] {
						cutFKs = append(cutFKs, &deferredConstraint{table: tableDiffMap[next].Table, constraint: fk})
					}
				}
			}
			queue = append(queue, next)
			inDegree[next] = 0
		}

		current := queue[0]
		queue = queue[1:]
		if processed[current] {
			continue
		}
		processed[current] = true
		result = append(result, current)

		neighbors := append([]string(nil), adjList[current]...)
		sort.Strings(neighbors)

		for _, neighbor := range neighbors {
			inDegree[neighbor]--
			if hardEdge[current+"->"+neighbor] {
				hardInDegree[neighbor]--
				delete(hardEdge, current+"->"+neighbor)
			}
			if inDegree[neighbor] <= 0 && !processed[neighbor] {
				queue = append(queue, neighbor)
				sort.Strings(queue)
			}
		}
	}

	// Convert result back to tableDiff slice
	sortedTableDiffs := make([]*tableDiff, 0, len(result))
	for _, key := range result {
		sortedTableDiffs = append(sortedTableDiffs, tableDiffMap[key])
	}

	return sortedTableDiffs, cutFKs
}

// topologicallySortDeferredConstraints sorts deferred FK constraints in dependency
// order. An FK that references a UNIQUE/PK constraint on table B must come after any
// FK on table B (which may, in turn, reference a UNIQUE/PK on table C, and so on).
//
// The dependency graph is built from table-level FK references: if FK_A's table has
// any FK referencing table B, then FK_B (any deferred FK on table B) must come before
// FK_A. This ensures that tables referenced by FKs have their own deferred FKs
// satisfied first, enabling chains like:
//
//	C → B (FK on table C references B's PK)
//	B → A (FK on table B references A's newly-added UNIQUE)
//
// Order: B's FK (to A) before C's FK (to B).
//
// When no dependency exists, falls back to alphabetical by constraint path for
// deterministic output.
// nearestModifiedAncestors returns the schema.name keys of the inheritance
// ancestors of table that have a diff, walking up through ancestors that
// have none.
func nearestModifiedAncestors(table *ir.Table, tableDiffMap map[string]*tableDiff, tables map[string]*ir.Table) []string {
	var found []string
	visited := map[string]bool{}
	var walk func(t *ir.Table)
	walk = func(t *ir.Table) {
		for _, parent := range t.Inherits {
			key := parent.Schema + "." + parent.Name
			if visited[key] {
				continue
			}
			visited[key] = true
			if _, modified := tableDiffMap[key]; modified {
				found = append(found, key)
				continue
			}
			if parentTable := tables[key]; parentTable != nil {
				walk(parentTable)
			}
		}
	}
	walk(table)
	sort.Strings(found)
	return found
}

func topologicallySortDeferredConstraints(deferred []*deferredConstraint) []*deferredConstraint {
	if len(deferred) <= 1 {
		return deferred
	}

	// Build keyed lookup by constraint path. Use NUL-byte separators so that
	// quoted identifiers containing dots (e.g. "a.b".c) don't collide with
	// unquoted dotted paths (a."b.c") — same pattern as typeGraphKey.
	byGraphKey := make(map[string]*deferredConstraint)
	var insertionOrder []string
	for _, dc := range deferred {
		key := constraintGraphKey(dc.constraint)
		byGraphKey[key] = dc
		insertionOrder = append(insertionOrder, key)
	}

	// Pre-index deferred constraints by their table for O(n) graph building:
	// tableKey -> list of constraint graph keys on that table.
	byTable := make(map[string][]string)
	for graphKey, dc := range byGraphKey {
		tk := tableKey(dc.constraint.Schema, dc.constraint.Table)
		byTable[tk] = append(byTable[tk], graphKey)
	}

	// Build dependency graph: if FK_A references table B, and there is at least
	// one deferred FK on table B, then the deferred FK(s) on B must come before FK_A.
	inDegree := make(map[string]int, len(byGraphKey))
	adjList := make(map[string][]string, len(byGraphKey))
	for graphKey := range byGraphKey {
		inDegree[graphKey] = 0
	}

	for graphKeyA, dcA := range byGraphKey {
		fk := dcA.constraint
		if fk.Type != ir.ConstraintTypeForeignKey || fk.ReferencedTable == "" {
			continue
		}
		refSchema := fk.ReferencedSchema
		if refSchema == "" {
			refSchema = fk.Schema
		}
		refTableKey := tableKey(refSchema, fk.ReferencedTable)

		// O(1) lookup: find deferred FKs on the referenced table.
		for _, graphKeyB := range byTable[refTableKey] {
			if graphKeyA == graphKeyB {
				continue
			}
			adjList[graphKeyB] = append(adjList[graphKeyB], graphKeyA)
			inDegree[graphKeyA]++
		}
	}

	// Kahn's algorithm with deterministic cycle breaking
	var queue []string
	var result []string
	processed := make(map[string]bool, len(byGraphKey))

	for graphKey, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, graphKey)
		}
	}
	sort.Strings(queue)

	for len(result) < len(byGraphKey) {
		if len(queue) == 0 {
			next := nextInOrder(insertionOrder, processed)
			if next == "" {
				break
			}
			queue = append(queue, next)
			inDegree[next] = 0
		}

		current := queue[0]
		queue = queue[1:]
		if processed[current] {
			continue
		}
		processed[current] = true
		result = append(result, current)

		neighbors := append([]string(nil), adjList[current]...)
		sort.Strings(neighbors)

		for _, neighbor := range neighbors {
			inDegree[neighbor]--
			if inDegree[neighbor] <= 0 && !processed[neighbor] {
				queue = append(queue, neighbor)
				sort.Strings(queue)
			}
		}
	}

	sorted := make([]*deferredConstraint, 0, len(result))
	for _, graphKey := range result {
		sorted = append(sorted, byGraphKey[graphKey])
	}
	return sorted
}

// constraintGraphKey builds a NUL-separated key for a constraint that is safe
// against identifier collisions. The dot-joined constraintPathKey can produce
// the same string for distinct constraints when quoted identifiers contain dots
// (e.g. schema "a.b" table "c" constraint "d" vs schema "a" table "b.c"
// constraint "d"). NUL cannot appear in a PostgreSQL identifier.
func constraintGraphKey(c *ir.Constraint) string {
	return c.Schema + "\x00" + c.Table + "\x00" + c.Name
}

// tableKey builds a NUL-separated key for a (schema, table) pair that is safe
// against identifier collisions, matching the convention of constraintGraphKey.
func tableKey(schema, table string) string {
	return schema + "\x00" + table
}

// sortConstraintsByType orders constraints by type for deterministic, safe DDL
// emission: PRIMARY KEY, UNIQUE, FOREIGN KEY, CHECK, EXCLUDE. This ensures that
// UNIQUE constraints exist before FKs that reference them (both within a single
// table and when constraints from multiple tables are interleaved). Within the
// same type, constraints are sorted by name for deterministic output.
func sortConstraintsByType(constraints []*ir.Constraint) {
	sort.Slice(constraints, func(i, j int) bool {
		oi, oj := constraintTypeOrder(constraints[i]), constraintTypeOrder(constraints[j])
		if oi != oj {
			return oi < oj
		}
		return constraints[i].Name < constraints[j].Name
	})
}

// constraintTypeOrder returns a sort order for constraint types. Lower values
// are emitted first.
func constraintTypeOrder(c *ir.Constraint) int {
	switch c.Type {
	case ir.ConstraintTypePrimaryKey:
		return 0
	case ir.ConstraintTypeUnique:
		return 1
	case ir.ConstraintTypeForeignKey:
		return 2
	case ir.ConstraintTypeCheck:
		return 3
	case ir.ConstraintTypeExclusion:
		return 4
	default:
		return 5
	}
}

// constraintMatchesFKReference checks if a UNIQUE/PK constraint matches the columns
// referenced by a foreign key constraint.
// In PostgreSQL, composite foreign keys must reference columns in the same order as they
// appear in the referenced unique/primary key constraint.
// For example, FK (col1, col2) can only reference UNIQUE (col1, col2), not UNIQUE (col2, col1).
func constraintMatchesFKReference(uniqueConstraint, fkConstraint *ir.Constraint) bool {
	// Must have same number of columns
	if len(uniqueConstraint.Columns) != len(fkConstraint.ReferencedColumns) {
		return false
	}

	// Sort both constraint columns by position to ensure order-preserving comparison
	uniqueCols := sortConstraintColumnsByPosition(uniqueConstraint.Columns)
	refCols := sortConstraintColumnsByPosition(fkConstraint.ReferencedColumns)

	// Check if columns match in the same order (position by position)
	for i := 0; i < len(uniqueCols); i++ {
		if uniqueCols[i].Name != refCols[i].Name {
			return false
		}
	}

	return true
}

// buildFunctionBodyDependencies scans function bodies for function calls and populates
// the Dependencies field. This supplements dependencies from pg_depend, which doesn't
// track references inside SQL function bodies.
func buildFunctionBodyDependencies(functions []*ir.Function) {
	if len(functions) <= 1 {
		return
	}

	// Build lookup maps by function name (both qualified and unqualified)
	// Map to the full key format used by Dependencies: schema.name(args)
	type funcInfo struct {
		fn  *ir.Function
		key string
	}
	functionLookup := make(map[string]funcInfo)

	for _, fn := range functions {
		key := fn.Schema + "." + fn.Name + "(" + fn.GetArguments() + ")"
		name := functionLookupKeyPart(fn.Name)

		// Store under unqualified name
		functionLookup[name] = funcInfo{fn: fn, key: key}

		// Store under qualified name
		if fn.Schema != "" {
			functionLookup[functionGraphKey(fn.Schema, fn.Name)] = funcInfo{fn: fn, key: key}
		}
	}

	// For each function, scan its body for function calls
	for _, fn := range functions {
		if fn.Definition == "" {
			continue
		}

		fnKey := fn.Schema + "." + fn.Name + "(" + fn.GetArguments() + ")"

		matches := functionCallRegex.FindAllStringSubmatch(fn.Definition, -1)
		for _, match := range matches {
			if len(match) < 2 {
				continue
			}
			identifier := normalizeFunctionIdentifier(match[1])
			if identifier == "" {
				continue
			}

			// Resolve the referenced function. A schema-qualified call is looked
			// up directly. An unqualified call is resolved against the caller's
			// own schema first (the closest approximation of its search_path);
			// only then against the bare name, which is a single slot shared by
			// every schema and would otherwise let a same-named function in
			// another schema win over the caller's own.
			var info funcInfo
			var found bool

			if strings.Contains(identifier, "\x00") {
				info, found = functionLookup[identifier]
			} else {
				if fn.Schema != "" {
					info, found = functionLookup[functionGraphKey(fn.Schema, identifier)]
				}
				if !found {
					info, found = functionLookup[identifier]
				}
			}

			// If found and not self-reference, add dependency
			if found && info.key != fnKey {
				// Check if dependency already exists
				alreadyExists := false
				for _, existing := range fn.Dependencies {
					if existing == info.key {
						alreadyExists = true
						break
					}
				}
				if !alreadyExists {
					fn.Dependencies = append(fn.Dependencies, info.key)
				}
			}
		}
	}
}
