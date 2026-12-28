package fingerprint

import (
	"encoding/json"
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
