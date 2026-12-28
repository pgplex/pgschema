package fingerprint

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/pgplex/pgschema/ir"
)

// SchemaFingerprint represents a fingerprint of a database schema state
type SchemaFingerprint struct {
	Hash string `json:"hash"` // SHA256 of normalized IR
}

// ComputeFingerprint generates a fingerprint for the given IR and schema
func ComputeFingerprint(schemaIR *ir.IR, schemaName string) (*SchemaFingerprint, error) {
	// Get the target schema, default to "public" if not found
	targetSchema := schemaIR.Schemas[schemaName]
	if targetSchema == nil && schemaName == "public" {
		// Handle case where public schema might not exist in IR
		for _, schema := range schemaIR.Schemas {
			if schema.Name == "public" {
				targetSchema = schema
				break
			}
		}
	}

	// Compute hash of the entire target schema, and of what [cluster] and
	// [database] manage when it was read. Without either the hash is the
	// schema's alone, as it always was.
	var fingerprinted any = targetSchema
	if schemaIR.Cluster != nil || schemaIR.Database != nil {
		fingerprinted = struct {
			Schema   *ir.Schema   `json:"schema"`
			Cluster  *ir.Cluster  `json:"cluster,omitempty"`
			Database *ir.Database `json:"database,omitempty"`
		}{targetSchema, schemaIR.Cluster, schemaIR.Database}
	}
	hash, err := hashObject(fingerprinted)
	if err != nil {
		return nil, fmt.Errorf("failed to compute schema hash: %w", err)
	}

	return &SchemaFingerprint{
		Hash: hash,
	}, nil
}

// hashObject computes a SHA256 hash of any object
func hashObject(obj interface{}) (string, error) {
	data, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}

	hash := sha256.Sum256(data)
	return fmt.Sprintf("%x", hash), nil
}

// String returns a human-readable representation of the fingerprint
func (f *SchemaFingerprint) String() string {
	if len(f.Hash) >= 8 {
		return fmt.Sprintf("Schema fingerprint: %s", f.Hash[:8])
	}
	return fmt.Sprintf("Schema fingerprint: %s", f.Hash)
}
