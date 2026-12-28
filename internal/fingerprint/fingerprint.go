package fingerprint

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/pgplex/pgschema/ir"
)

// SchemaFingerprint represents a fingerprint of a database schema state
type SchemaFingerprint struct {
	Hash string `json:"hash"` // SHA256 of normalized IR
}

// ComputeFingerprint generates a fingerprint for the given IR and schema.
//
// The fingerprint is the hash of the schema as JSON. When the schema has a
// table listed under [data], the rows of those tables are hashed into it as
// well (see hashWithRows): a plan shows the rows it changes with the values
// it read, and is stale once a row is something else. A schema without such
// a table has the fingerprint it had before rows took part.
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

	if tables := dataTables(targetSchema); len(tables) > 0 {
		hash = hashWithRows(hash, tables)
	}

	return &SchemaFingerprint{
		Hash: hash,
	}, nil
}

// dataTables returns the tables of the schema that are listed under [data],
// in name order. One with no row is among them: Table.DataManaged says that
// a table is listed, whatever it holds.
func dataTables(schema *ir.Schema) []*ir.Table {
	if schema == nil {
		return nil
	}
	var tables []*ir.Table
	for _, name := range slices.Sorted(maps.Keys(schema.Tables)) {
		if table := schema.Tables[name]; table.DataManaged {
			tables = append(tables, table)
		}
	}
	return tables
}

// hashWithRows returns the SHA256 of the schema hash followed by the rows of
// the tables, which are the ones listed under [data], in name order.
//
// Rows are not part of the JSON of the schema, so they are written here, in
// an encoding that no two states share: every string is preceded by its
// length in bytes and every list by its number of elements, each as eight
// bytes, big-endian. In order:
//
//	the schema hash, 64 hexadecimal digits
//	for each table:
//	    the name of the table
//	    the names of the columns that make up a row (Table.DataColumns)
//	    the rows, in the order of Table.Rows, the one of the primary key
//	        each row: its values, in the order of the columns
//	            each value: the byte 0 for NULL, or the byte 1 and the text
//
// The marker byte tells NULL from the empty string, the lengths keep a value
// from running into the next, the column names say which column a value is
// of when [data] ignore_columns leaves some out, and the table name says
// which table the rows are of. Every value in Table.Rows takes part: the
// fingerprint is taken of a database that no step has changed yet.
func hashWithRows(schemaHash string, tables []*ir.Table) string {
	h := sha256.New()
	io.WriteString(h, schemaHash)
	for _, table := range tables {
		writeString(h, table.Name)
		columns := table.DataColumns()
		writeLength(h, len(columns))
		for _, column := range columns {
			writeString(h, column.Name)
		}
		writeLength(h, len(table.Rows))
		for _, row := range table.Rows {
			writeLength(h, len(row.Values))
			for _, value := range row.Values {
				if value == nil {
					h.Write([]byte{0})
					continue
				}
				h.Write([]byte{1})
				writeString(h, *value)
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// writeLength writes a length as eight bytes, big-endian. The writer is a
// hash, whose Write never fails.
func writeLength(h io.Writer, length int) {
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(length)))
}

// writeString writes the length of a string in bytes, then the string.
func writeString(h io.Writer, s string) {
	writeLength(h, len(s))
	io.WriteString(h, s)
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
