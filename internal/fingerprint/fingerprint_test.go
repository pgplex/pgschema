package fingerprint

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/pgplex/pgschema/ir"
)

func TestComputeFingerprint(t *testing.T) {
	// Create a simple IR for testing
	testIR := &ir.IR{
		Metadata: ir.Metadata{
			DatabaseVersion: "16.0",
		},
		Schemas: map[string]*ir.Schema{
			"public": {
				Name:       "public",
				Owner:      "postgres",
				Tables:     make(map[string]*ir.Table),
				Views:      make(map[string]*ir.View),
				Functions:  make(map[string]*ir.Function),
				Procedures: make(map[string]*ir.Procedure),
				Sequences:  make(map[string]*ir.Sequence),
				Types:      make(map[string]*ir.Type),
			},
		},
	}

	fingerprint, err := ComputeFingerprint(testIR, "public")
	if err != nil {
		t.Fatalf("ComputeFingerprint failed: %v", err)
	}

	// Check that fingerprint was computed
	if fingerprint.Hash == "" {
		t.Error("Fingerprint hash is empty")
	}

	// Just check that hash was computed - no other fields to verify
}

func TestComputeFingerprintWithTable(t *testing.T) {
	// Create IR with a table
	testIR := &ir.IR{
		Metadata: ir.Metadata{
			DatabaseVersion: "16.0",
		},
		Schemas: map[string]*ir.Schema{
			"public": {
				Name:  "public",
				Owner: "postgres",
				Tables: map[string]*ir.Table{
					"users": {
						Schema: "public",
						Name:   "users",
						Type:   ir.TableTypeBase,
						Columns: []*ir.Column{
							{
								Name:         "id",
								Position:     1,
								DataType:     "integer",
								IsNullable:   false,
								DefaultValue: nil,
							},
							{
								Name:         "name",
								Position:     2,
								DataType:     "text",
								IsNullable:   true,
								DefaultValue: nil,
							},
						},
						Constraints: make(map[string]*ir.Constraint),
						Indexes:     make(map[string]*ir.Index),
						Triggers:    make(map[string]*ir.Trigger),
						Policies:    make(map[string]*ir.RLSPolicy),
					},
				},
				Views:      make(map[string]*ir.View),
				Functions:  make(map[string]*ir.Function),
				Procedures: make(map[string]*ir.Procedure),
				Sequences:  make(map[string]*ir.Sequence),
				Types:      make(map[string]*ir.Type),
			},
		},
	}

	fingerprint, err := ComputeFingerprint(testIR, "public")
	if err != nil {
		t.Fatalf("ComputeFingerprint failed: %v", err)
	}

	// Just verify hash was computed for schema with table
	if fingerprint.Hash == "" {
		t.Error("Fingerprint hash is empty")
	}
}

func TestFingerprintConsistency(t *testing.T) {
	// Create the same IR twice and ensure fingerprints are identical
	createTestIR := func() *ir.IR {
		return &ir.IR{
			Metadata: ir.Metadata{
				DatabaseVersion: "16.0",
			},
			Schemas: map[string]*ir.Schema{
				"public": {
					Name:  "public",
					Owner: "postgres",
					Tables: map[string]*ir.Table{
						"test_table": {
							Schema: "public",
							Name:   "test_table",
							Type:   ir.TableTypeBase,
							Columns: []*ir.Column{
								{
									Name:         "id",
									Position:     1,
									DataType:     "integer",
									IsNullable:   false,
									DefaultValue: nil,
								},
							},
							Constraints: make(map[string]*ir.Constraint),
							Indexes:     make(map[string]*ir.Index),
							Triggers:    make(map[string]*ir.Trigger),
							Policies:    make(map[string]*ir.RLSPolicy),
						},
					},
					Views:      make(map[string]*ir.View),
					Functions:  make(map[string]*ir.Function),
					Procedures: make(map[string]*ir.Procedure),
					Sequences:  make(map[string]*ir.Sequence),
					Types:      make(map[string]*ir.Type),
				},
			},
		}
	}

	ir1 := createTestIR()
	ir2 := createTestIR()

	fingerprint1, err := ComputeFingerprint(ir1, "public")
	if err != nil {
		t.Fatalf("ComputeFingerprint failed for IR1: %v", err)
	}

	fingerprint2, err := ComputeFingerprint(ir2, "public")
	if err != nil {
		t.Fatalf("ComputeFingerprint failed for IR2: %v", err)
	}

	// Fingerprints should be identical (excluding timestamp)
	if fingerprint1.Hash != fingerprint2.Hash {
		t.Errorf("Fingerprint hashes differ:\nIR1: %s\nIR2: %s", fingerprint1.Hash, fingerprint2.Hash)
	}
}

func TestFingerprintSerialization(t *testing.T) {
	// Test that fingerprints can be properly serialized/deserialized
	testIR := &ir.IR{
		Metadata: ir.Metadata{
			DatabaseVersion: "16.0",
		},
		Schemas: map[string]*ir.Schema{
			"public": {
				Name:       "public",
				Owner:      "postgres",
				Tables:     make(map[string]*ir.Table),
				Views:      make(map[string]*ir.View),
				Functions:  make(map[string]*ir.Function),
				Procedures: make(map[string]*ir.Procedure),
				Sequences:  make(map[string]*ir.Sequence),
				Types:      make(map[string]*ir.Type),
			},
		},
	}

	originalFingerprint, err := ComputeFingerprint(testIR, "public")
	if err != nil {
		t.Fatalf("ComputeFingerprint failed: %v", err)
	}

	// Serialize to JSON
	data, err := json.Marshal(originalFingerprint)
	if err != nil {
		t.Fatalf("JSON marshaling failed: %v", err)
	}

	// Deserialize from JSON
	var deserializedFingerprint SchemaFingerprint
	err = json.Unmarshal(data, &deserializedFingerprint)
	if err != nil {
		t.Fatalf("JSON unmarshaling failed: %v", err)
	}

	// Check that hash matches
	if originalFingerprint.Hash != deserializedFingerprint.Hash {
		t.Errorf("Hash mismatch after serialization: %s != %s", originalFingerprint.Hash, deserializedFingerprint.Hash)
	}
}

func TestHashObject(t *testing.T) {
	// Test basic object hashing
	obj1 := map[string]interface{}{
		"name": "test",
		"type": "table",
	}

	obj2 := map[string]interface{}{
		"name": "test",
		"type": "table",
	}

	obj3 := map[string]interface{}{
		"name": "test2",
		"type": "table",
	}

	hash1, err := hashObject(obj1)
	if err != nil {
		t.Fatalf("hashObject failed for obj1: %v", err)
	}

	hash2, err := hashObject(obj2)
	if err != nil {
		t.Fatalf("hashObject failed for obj2: %v", err)
	}

	hash3, err := hashObject(obj3)
	if err != nil {
		t.Fatalf("hashObject failed for obj3: %v", err)
	}

	// Same objects should have same hash
	if hash1 != hash2 {
		t.Errorf("Identical objects have different hashes: %s != %s", hash1, hash2)
	}

	// Different objects should have different hashes
	if hash1 == hash3 {
		t.Errorf("Different objects have same hash: %s", hash1)
	}
}

// str returns a pointer to a row value; nil stands for SQL NULL.
func str(value string) *string { return &value }

// row returns a row of a table listed under [data].
func row(values ...*string) *ir.Row { return &ir.Row{Values: values} }

// refTable returns a table (code, name, note) keyed by code, as the inspector
// builds it for a table that is not listed under [data].
func refTable(name string) *ir.Table {
	return &ir.Table{
		Schema: "public",
		Name:   name,
		Type:   ir.TableTypeBase,
		Columns: []*ir.Column{
			{Name: "code", Position: 1, DataType: "text"},
			{Name: "name", Position: 2, DataType: "text", IsNullable: true},
			{Name: "note", Position: 3, DataType: "text", IsNullable: true},
		},
		Constraints: map[string]*ir.Constraint{
			name + "_pkey": {
				Schema:  "public",
				Table:   name,
				Name:    name + "_pkey",
				Type:    ir.ConstraintTypePrimaryKey,
				Columns: []*ir.ConstraintColumn{{Name: "code", Position: 1}},
			},
		},
	}
}

// managed marks a table as listed under [data] with the given rows, as the
// inspector does after reading them.
func managed(table *ir.Table, rows ...*ir.Row) *ir.Table {
	table.DataManaged = true
	table.Rows = append([]*ir.Row{}, rows...)
	return table
}

// hashOf returns the fingerprint of a public schema made of the tables.
func hashOf(t *testing.T, tables ...*ir.Table) string {
	t.Helper()
	schema := &ir.Schema{Name: "public", Owner: "postgres", Tables: map[string]*ir.Table{}}
	for _, table := range tables {
		schema.Tables[table.Name] = table
	}
	fingerprint, err := ComputeFingerprint(&ir.IR{Schemas: map[string]*ir.Schema{"public": schema}}, "public")
	if err != nil {
		t.Fatalf("ComputeFingerprint failed: %v", err)
	}
	return fingerprint.Hash
}

// TestFingerprintWithoutDataTablesIsUnchanged pins the fingerprint of a
// schema with no table listed under [data] to the value it had before rows
// took part in fingerprints: a plan file made without [data] must stay
// applicable. The literals were computed on the commit before that change.
func TestFingerprintWithoutDataTablesIsUnchanged(t *testing.T) {
	const oneTable = "265a7fef557adc2c29204e2b1245e171488b3254840208a4fe4a45abf8df432b"
	if got := hashOf(t, refTable("country")); got != oneTable {
		t.Errorf("fingerprint of a schema with one unmanaged table changed:\n got: %s\nwant: %s", got, oneTable)
	}
	const noTable = "eaec205cb5b91cf530c9f605df23ccf2bef86b21d572b3f9ab9c70218e133a5d"
	if got := hashOf(t); got != noTable {
		t.Errorf("fingerprint of a schema with no table changed:\n got: %s\nwant: %s", got, noTable)
	}
}

// readIgnoring returns the table as the inspector reads it with some columns
// under [data] ignore_columns: they are named in IgnoredDataColumns and their
// values are in no row. Each of full is a whole row of the database.
func readIgnoring(table *ir.Table, ignored []string, full ...[]*string) *ir.Table {
	table.DataManaged = true
	table.IgnoredDataColumns = ignored
	kept := map[string]bool{}
	for _, column := range table.DataColumns() {
		kept[column.Name] = true
	}
	table.Rows = []*ir.Row{}
	for _, values := range full {
		read := &ir.Row{}
		for i, column := range table.Columns {
			if kept[column.Name] {
				read.Values = append(read.Values, values[i])
			}
		}
		table.Rows = append(table.Rows, read)
	}
	return table
}

// TestFingerprintCoversDataRows checks that the fingerprint tells apart two
// states of the rows of a table listed under [data], whatever the difference.
// The schema is the same in both states of every case, so that only the rows,
// or what [data] says of them, can tell them apart.
func TestFingerprintCoversDataRows(t *testing.T) {
	france := func() *ir.Row { return row(str("FR"), str("France"), nil) }
	zealand := func() *ir.Row { return row(str("NZ"), str("New Zealand"), str("n")) }

	tests := []struct {
		name        string
		left, right []*ir.Table
	}{
		{
			name:  "one value of one row",
			left:  []*ir.Table{managed(refTable("country"), france(), zealand())},
			right: []*ir.Table{managed(refTable("country"), france(), row(str("NZ"), str("Aotearoa"), str("n")))},
		},
		{
			name:  "a row added at the end",
			left:  []*ir.Table{managed(refTable("country"), france())},
			right: []*ir.Table{managed(refTable("country"), france(), zealand())},
		},
		{
			name:  "the first row removed",
			left:  []*ir.Table{managed(refTable("country"), france(), zealand())},
			right: []*ir.Table{managed(refTable("country"), zealand())},
		},
		{
			name:  "NULL against the empty string",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), str("France"), nil))},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str("France"), str("")))},
		},
		{
			name:  "NULL against the empty string in the first of two rows",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), str("France"), nil), zealand())},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str("France"), str("")), zealand())},
		},
		{
			name:  "NULL and the empty string in each other's column",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), nil, str("")))},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str(""), nil))},
		},
		{
			name:  "a character moved between two columns",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), str("ab"), str("c")))},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str("a"), str("bc")))},
		},
		{
			// The bytes an encoding could put between two values are values too.
			name:  "a 0x01 byte moved between two columns",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), str("a\x01"), str("b")))},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str("a"), str("\x01b")))},
		},
		{
			name:  "a 0x00 byte moved between two columns",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), str("a\x00"), str("b")))},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str("a"), str("\x00b")))},
		},
		{
			name:  "a value moved between two rows",
			left:  []*ir.Table{managed(refTable("country"), row(str("FR"), str("a"), str("b")), row(str("NZ"), str(""), str("")))},
			right: []*ir.Table{managed(refTable("country"), row(str("FR"), str("a"), str("")), row(str("NZ"), str("b"), str("")))},
		},
		{
			name:  "no row against one row",
			left:  []*ir.Table{managed(refTable("country"))},
			right: []*ir.Table{managed(refTable("country"), france())},
		},
		{
			// Not listing the table any more must not pass for the table being empty.
			name:  "a listed table with no row against the table not listed",
			left:  []*ir.Table{managed(refTable("country"))},
			right: []*ir.Table{refTable("country")},
		},
		{
			name:  "the same rows in the other of two tables",
			left:  []*ir.Table{managed(refTable("country"), france()), refTable("region")},
			right: []*ir.Table{refTable("country"), managed(refTable("region"), france())},
		},
		{
			name:  "one value in the second of two listed tables",
			left:  []*ir.Table{managed(refTable("country"), france()), managed(refTable("region"), zealand())},
			right: []*ir.Table{managed(refTable("country"), france()), managed(refTable("region"), row(str("NZ"), str("Aotearoa"), str("n")))},
		},
		{
			name:  "a row moved from one listed table to the next",
			left:  []*ir.Table{managed(refTable("country"), france(), zealand()), managed(refTable("region"))},
			right: []*ir.Table{managed(refTable("country"), france()), managed(refTable("region"), zealand())},
		},
		{
			// The rows hold the same values: only the names of the columns say
			// which column they are of.
			name:  "another column ignored, with the same values",
			left:  []*ir.Table{readIgnoring(refTable("country"), []string{"note"}, []*string{str("FR"), str("x"), str("x")})},
			right: []*ir.Table{readIgnoring(refTable("country"), []string{"name"}, []*string{str("FR"), str("x"), str("x")})},
		},
		{
			name:  "a column ignored against none ignored",
			left:  []*ir.Table{readIgnoring(refTable("country"), []string{"note"}, []*string{str("FR"), str("France"), nil})},
			right: []*ir.Table{readIgnoring(refTable("country"), nil, []*string{str("FR"), str("France"), nil})},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			left, right := hashOf(t, tt.left...), hashOf(t, tt.right...)
			if left == right {
				t.Errorf("both states have fingerprint %s", left)
			}
		})
	}
}

// TestFingerprintOfEqualDataRows checks that reading the same rows twice gives
// the same fingerprint, and that a value [data] ignore_columns says to leave
// alone is not part of it.
func TestFingerprintOfEqualDataRows(t *testing.T) {
	read := func(note string) []*ir.Table {
		return []*ir.Table{
			readIgnoring(refTable("country"), []string{"note"},
				[]*string{str("FR"), str("France"), str(note)},
				[]*string{str("NZ"), nil, str(note)}),
			managed(refTable("region"), row(str("EU"), str("Europe"), nil)),
			refTable("unlisted"),
		}
	}

	want := hashOf(t, read("n")...)
	// Many times over: the tables are in a map, which has no order of its own.
	for range 50 {
		if got := hashOf(t, read("n")...); got != want {
			t.Fatalf("the same rows gave fingerprint %s, then %s", want, got)
		}
	}
	if got := hashOf(t, read("edited by someone else")...); got != want {
		t.Errorf("a value of an ignored column changed the fingerprint from %s to %s", want, got)
	}
	if unmanaged := hashOf(t, refTable("country"), refTable("region"), refTable("unlisted")); unmanaged == want {
		t.Errorf("listed tables with rows have the fingerprint of the schema alone, %s", want)
	}
}

// TestFingerprintWithDataRowsCoversSchema checks that the schema still takes
// part in the fingerprint once rows do: with a table listed under [data] the
// fingerprint is a hash of the schema hash and the rows, not of the rows alone.
func TestFingerprintWithDataRowsCoversSchema(t *testing.T) {
	rows := func() []*ir.Row { return []*ir.Row{row(str("FR"), str("France"), nil)} }

	text := managed(refTable("country"), rows()...)
	varchar := managed(refTable("country"), rows()...)
	varchar.Columns[2].DataType = "varchar"

	if left, right := hashOf(t, text), hashOf(t, varchar); left == right {
		t.Errorf("a column of another type, with the same rows, has the same fingerprint %s", left)
	}
}

// TestFingerprintRowEncoding pins the bytes that are hashed for the rows. A
// plan file carries the fingerprint, so a change to the encoding turns every
// saved plan of a schema with [data] tables into a stale one.
func TestFingerprintRowEncoding(t *testing.T) {
	// The schema hashes to this with or without rows: they are not in its JSON.
	schemaHash := hashOf(t, refTable("country"), refTable("région"), refTable("unlisted"))

	// A length is eight bytes, big-endian: seven of these and the length. It
	// counts bytes: é and ô are two each.
	const z = "\x00\x00\x00\x00\x00\x00\x00"
	encoded := schemaHash +
		// country, read without its ignored column note
		z + "\x07" + "country" +
		z + "\x02" + z + "\x04" + "code" + z + "\x04" + "name" +
		z + "\x03" +
		z + "\x02" + "\x01" + z + "\x02" + "CI" + "\x01" + z + "\x0e" + "Côte d'Ivoire" +
		z + "\x02" + "\x01" + z + "\x02" + "FR" + "\x00" + // FR, NULL
		z + "\x02" + "\x01" + z + "\x02" + "NZ" + "\x01" + z + "\x00" + // NZ, ''
		// région, which has no row
		z + "\x07" + "région" +
		z + "\x03" + z + "\x04" + "code" + z + "\x04" + "name" + z + "\x04" + "note" +
		z + "\x00"
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(encoded)))

	got := hashOf(t,
		refTable("unlisted"),
		managed(refTable("région")),
		readIgnoring(refTable("country"), []string{"note"},
			[]*string{str("CI"), str("Côte d'Ivoire"), str("left alone")},
			[]*string{str("FR"), nil, str("left alone")},
			[]*string{str("NZ"), str(""), nil}))
	if got != want {
		t.Errorf("fingerprint of the rows:\n got: %s\nwant: %s", got, want)
	}
}

// Roles and memberships are fingerprinted when [cluster] had them read, and
// leave the fingerprint of every other project as it was.
func TestComputeFingerprintWithCluster(t *testing.T) {
	state := func(cluster *ir.Cluster) *ir.IR {
		schemaIR := ir.NewIR()
		schemaIR.Schemas["public"] = &ir.Schema{Name: "public"}
		schemaIR.Cluster = cluster
		return schemaIR
	}
	hash := func(cluster *ir.Cluster) string {
		t.Helper()
		fp, err := ComputeFingerprint(state(cluster), "public")
		if err != nil {
			t.Fatalf("ComputeFingerprint() error = %v", err)
		}
		return fp.Hash
	}
	schemaOnly, err := hashObject(&ir.Schema{Name: "public"})
	if err != nil {
		t.Fatal(err)
	}
	if got := hash(nil); got != schemaOnly {
		t.Errorf("without [cluster] the fingerprint is the schema's alone: got %s, want %s", got, schemaOnly)
	}

	managed := func() *ir.Cluster {
		return &ir.Cluster{
			Roles:       map[string]*ir.Role{"app": {Name: "app", Inherit: true, ConnectionLimit: -1}},
			Memberships: []*ir.RoleMembership{{Role: "app", Member: "bob", Grantor: "dba", Inherit: true}},
		}
	}
	base := hash(managed())
	if base == schemaOnly {
		t.Errorf("managed roles are part of the fingerprint")
	}
	changedRole := managed()
	changedRole.Roles["app"].Login = true
	changedMembership := managed()
	changedMembership.Memberships[0].Inherit = false
	if hash(changedRole) == base || hash(changedMembership) == base {
		t.Errorf("a changed role or membership changes the fingerprint")
	}
	// Who is connected is not state: another role may apply the plan.
	otherUser := managed()
	otherUser.CurrentUser = "deploy_bot"
	otherUser.Existing = map[string]bool{"app": true}
	if hash(otherUser) != base {
		t.Errorf("the connected role is not part of the fingerprint")
	}
}

// The database's name counts as well as its owner: ALTER DATABASE names its
// database, so a plan saved for one must not pass the check on another.
func TestComputeFingerprintWithDatabase(t *testing.T) {
	hash := func(database *ir.Database) string {
		t.Helper()
		schemaIR := ir.NewIR()
		schemaIR.Schemas["public"] = &ir.Schema{Name: "public"}
		schemaIR.Database = database
		fp, err := ComputeFingerprint(schemaIR, "public")
		if err != nil {
			t.Fatalf("ComputeFingerprint() error = %v", err)
		}
		return fp.Hash
	}
	hashes := map[string]string{
		"not managed":    hash(nil),
		"managed":        hash(&ir.Database{Name: "app", Owner: "postgres"}),
		"other owner":    hash(&ir.Database{Name: "app", Owner: "app_owner"}),
		"other database": hash(&ir.Database{Name: "app2", Owner: "postgres"}),
	}
	seen := make(map[string]string)
	for name, value := range hashes {
		if other, ok := seen[value]; ok {
			t.Errorf("%s and %s have the same fingerprint", name, other)
		}
		seen[value] = name
	}
}
