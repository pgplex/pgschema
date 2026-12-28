package plan

import (
	"testing"

	"github.com/pgplex/pgschema/internal/version"
	"github.com/pgplex/pgschema/ir"
	"github.com/stretchr/testify/require"
)

func TestDataGuards(t *testing.T) {
	before := rowTestTable("country", []string{"code", "name", "retired"}, rowValues("AU", "Australia", "x"), rowValues("NZ", "New Zealand", "y"))
	after := rowTestTable("country", []string{"code", "active", "name"}, rowValues("AU", "true", "Australia"))
	def := "'false'"
	after.Columns[1].DefaultValue = &def
	p := rowTestPlan(t, []*ir.Table{before}, []*ir.Table{after})
	require.Equal(t, version.DataPlanFormat, p.Version)
	require.ErrorContains(t, p.ValidateDataGuards("other"), "schema")
	require.Equal(t, []DataGuard{{
		Table: "country", Columns: []string{"code", "name"}, KeyCount: 1,
		Digest: ir.RowDigest(before.Rows, []int{0, 1}), Deletes: true, UpdatedColumns: []string{"active"},
	}}, reloaded(t, p).DataGuards)
	unchanged := rowTestPlan(t, []*ir.Table{before}, []*ir.Table{before})
	encoded, err := unchanged.ToJSON()
	require.NoError(t, err)
	require.NotContains(t, encoded, "data_guards")
	require.Equal(t, version.PlanFormat(), unchanged.Version)
}

func TestRejectIncompleteDataGuards(t *testing.T) {
	for name, damage := range map[string]func(*Plan){
		"missing":        func(p *Plan) { p.DataGuards = nil },
		"old format":     func(p *Plan) { p.Version = version.PlanFormat() },
		"wrong table":    func(p *Plan) { p.DataGuards[0].Table = "other" },
		"duplicate":      func(p *Plan) { p.DataGuards = append(p.DataGuards, p.DataGuards[0]) },
		"no key":         func(p *Plan) { p.DataGuards[0].KeyCount = 0 },
		"missing digest": func(p *Plan) { p.DataGuards[0].Digest = "" },
		"missing delete": func(p *Plan) { p.DataGuards[0].Deletes = false },
		"missing update": func(p *Plan) { p.DataGuards[0].UpdatedColumns = []string{"wrong"} },
		"two groups":     func(p *Plan) { p.Groups = append(p.Groups, p.Groups[0]) },
		"directive":      func(p *Plan) { p.Groups[0].Steps[0].Directive = &Directive{} },
	} {
		t.Run(name, func(t *testing.T) {
			columns := []string{"id", "name"}
			p := rowTestPlan(t, []*ir.Table{rowTestTable("t", columns, rowValues("1", "a"), rowValues("2", "b"))}, []*ir.Table{rowTestTable("t", columns, rowValues("1", "z"))})
			damage(p)
			data, err := p.ToJSON()
			require.NoError(t, err)
			_, err = FromJSON([]byte(data))
			require.Error(t, err, "%s", data)
		})
	}
}
