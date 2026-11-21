package protocol

import (
	"encoding/json"
	"os"
	"testing"

	tc "dbeer/helper/internal/tablecapture"
)

func TestDuckDBDataComparisonWireReadOnlyScope(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-data-comparison-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version         int
		Capability      string
		Describe, Start json.RawMessage
	}
	if json.Unmarshal(raw, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBDataComparisonCapability {
		t.Fatal("invalid native data comparison fixture")
	}
	describe, err := ParseCommand(fixture.Describe)
	if err != nil || describe.DataComparison == nil || !DuckDBComparisonSides(describe.DataComparison.Source, describe.DataComparison.Target, true, nil) {
		t.Fatal("ordinary read-only comparison describe was rejected", err)
	}
	for _, test := range []struct {
		name   string
		change func(*DataComparisonRequest)
	}{
		{"unmodified", nil},
		{"writable mode", func(r *DataComparisonRequest) { r.Source.Connection.Policy.ReadOnly = false }},
		{"managed writer", func(r *DataComparisonRequest) { r.Source.Connection.DuckDB.ReviewedWrites = true }},
		{"MCP file owner", func(r *DataComparisonRequest) {
			r.Source.Connection.DuckDBFileIdentity = &DuckDBAgentFileIdentity{Device: "1", Inode: "2"}
		}},
		{"structure purpose", func(r *DataComparisonRequest) { r.Source.Connection.SessionPurpose = "structure" }},
		{"same selected path", func(r *DataComparisonRequest) { r.Source.Connection.DuckDB.Path = r.Target.Connection.DuckDB.Path }},
		{"filter", func(r *DataComparisonRequest) { *r.Target.Filters = []tc.Filter{{Column: "value", Operator: "isNull"}} }},
		{"additional key", func(r *DataComparisonRequest) { r.Columns[1].Key = true }},
		{"no key", func(r *DataComparisonRequest) { r.Columns[0].Key = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			command, err := ParseCommand(fixture.Start)
			if err != nil || command.DataComparison == nil {
				t.Fatal("native read-only table comparison start was rejected", err)
			}
			if test.change != nil {
				test.change(command.DataComparison)
			}
			frame, err := json.Marshal(command)
			if err != nil {
				t.Fatal(err)
			}
			_, parse := ParseCommand(frame)
			if (parse == nil) != (test.change == nil) {
				t.Fatalf("unexpected scoped start validity: %v", parse)
			}
		})
	}
}
