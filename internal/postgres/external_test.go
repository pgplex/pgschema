package postgres

import "testing"

// buildDesiredStateSearchPath must order the managed schema before "public"
// (not after), so its priority matches the real apply session's
// "<schema>, public" search_path (see cmd/apply/apply.go). Putting it after
// public would let a same-named object in public shadow the managed
// schema's extension type during planning while the real target resolves
// it the other way around (PR #608 review feedback).
func TestBuildDesiredStateSearchPath(t *testing.T) {
	tests := []struct {
		name             string
		tempSchema       string
		schema           string
		extensionSchemas map[string]string
		want             string
	}{
		{
			name:             "managed schema hosts an extension - inserted before public",
			tempSchema:       "pgschema_tmp_xxx",
			schema:           "domain",
			extensionSchemas: map[string]string{"vector": "domain"},
			want:             `"pgschema_tmp_xxx", "domain", public`,
		},
		{
			name:             "managed schema does not host an extension",
			tempSchema:       "pgschema_tmp_xxx",
			schema:           "domain",
			extensionSchemas: map[string]string{"vector": "other_schema"},
			want:             `"pgschema_tmp_xxx", public`,
		},
		{
			name:             "no extensions installed at all",
			tempSchema:       "pgschema_tmp_xxx",
			schema:           "domain",
			extensionSchemas: map[string]string{},
			want:             `"pgschema_tmp_xxx", public`,
		},
		{
			name:             "managed schema is public - never duplicated",
			tempSchema:       "pgschema_tmp_xxx",
			schema:           "public",
			extensionSchemas: map[string]string{"vector": "public"},
			want:             `"pgschema_tmp_xxx", public`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildDesiredStateSearchPath(tt.tempSchema, tt.schema, tt.extensionSchemas); got != tt.want {
				t.Errorf("buildDesiredStateSearchPath(%q, %q, %v) = %q, want %q", tt.tempSchema, tt.schema, tt.extensionSchemas, got, tt.want)
			}
		})
	}
}

// filterConfirmedExtensionSchemas must keep only extensions present in both
// maps. getExtensionSchemas only sees the plan database, and
// validateExtensionSchemas explicitly permits an extension present on only
// one side, so without this filter a plan-only extension would let a bare
// type reference resolve during planning that the real target could never
// resolve at apply time (PR #608 review feedback).
func TestFilterConfirmedExtensionSchemas(t *testing.T) {
	tests := []struct {
		name             string
		planSchemas      map[string]string
		targetExtensions map[string]string
		want             map[string]string
	}{
		{
			name:             "extension present on both sides is kept",
			planSchemas:      map[string]string{"vector": "domain"},
			targetExtensions: map[string]string{"vector": "domain"},
			want:             map[string]string{"vector": "domain"},
		},
		{
			name:             "plan-only extension is dropped",
			planSchemas:      map[string]string{"vector": "domain"},
			targetExtensions: map[string]string{},
			want:             map[string]string{},
		},
		{
			name:             "target-only extension is irrelevant and absent from the result",
			planSchemas:      map[string]string{},
			targetExtensions: map[string]string{"vector": "domain"},
			want:             map[string]string{},
		},
		{
			name:             "mixed - only the confirmed one survives",
			planSchemas:      map[string]string{"vector": "domain", "hstore": "exts"},
			targetExtensions: map[string]string{"vector": "domain"},
			want:             map[string]string{"vector": "domain"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterConfirmedExtensionSchemas(tt.planSchemas, tt.targetExtensions)
			if len(got) != len(tt.want) {
				t.Fatalf("filterConfirmedExtensionSchemas(%v, %v) = %v, want %v", tt.planSchemas, tt.targetExtensions, got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("filterConfirmedExtensionSchemas(%v, %v) = %v, want %v", tt.planSchemas, tt.targetExtensions, got, tt.want)
				}
			}
		})
	}
}

// An external plan database (--plan-host) is not limited to the versions
// embedded-postgres ships binaries for, so it accepts PostgreSQL 19 as well
// as 14-18 (issue #766). Versions pgschema does not support stay refused.
func TestCheckExternalMajorVersion(t *testing.T) {
	for _, major := range []int{14, 15, 16, 17, 18, 19} {
		if err := checkExternalMajorVersion(major); err != nil {
			t.Errorf("PostgreSQL %d with an external plan database: want accepted, got %v", major, err)
		}
	}
	for _, major := range []int{0, 13, 20} {
		if err := checkExternalMajorVersion(major); err == nil {
			t.Errorf("PostgreSQL %d with an external plan database: want refused, got accepted", major)
		}
	}
}
