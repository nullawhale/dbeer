package protocol

import (
	"encoding/json"
	"os"
	"strings"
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

func TestDuckDBDataComparisonScalarKeysOptIn(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-data-comparison-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		ScalarKeysCapability                string
		ScalarKeysDescribe, ScalarKeysStart json.RawMessage
		ScalarKeysDescriptors               DataDescriptors
		ScalarKeysSummary                   DataComparisonSummary
	}
	if json.Unmarshal(raw, &fixture) != nil || fixture.ScalarKeysCapability != DuckDBDataComparisonScalarKeysCapability {
		t.Fatal("invalid scalar keys fixture capability")
	}
	describe, err := ParseCommand(fixture.ScalarKeysDescribe)
	if err != nil || describe.DataComparison == nil || !describe.DataComparison.DuckDBScalarKeys || !describe.DataComparison.ValidDuckDBComparisonSides(true) {
		t.Fatal("native scalar-key describe was not admitted", err)
	}
	start, err := ParseCommand(fixture.ScalarKeysStart)
	if err != nil || start.DataComparison == nil || !start.DataComparison.DuckDBScalarKeys || !start.DataComparison.ValidDuckDBComparisonSides(false) {
		t.Fatal("native scalar-key start was not admitted", err)
	}
	d, summary := fixture.ScalarKeysDescriptors, fixture.ScalarKeysSummary
	if len(d.Source.Columns) != 6 || len(d.Target.Columns) != 6 || d.Source.Columns[2].PrimaryKey != 1 ||
		d.Target.Columns[0].PrimaryKey != 2 || summary.KeyColumns != 2 || summary.MappedColumns != len(d.Target.Columns) ||
		summary.Source.DescriptorDigest != d.Source.Digest || summary.Target.DescriptorDigest != d.Target.Digest ||
		!summary.Comparison.Complete || summary.Comparison.ChangedRows != 1 {
		t.Fatal("wire fixture did not represent ordered composite keys with exact read-only provenance")
	}
	for _, tc := range []struct {
		name, frame string
	}{
		{"legacy missing opt-in", strings.Replace(string(fixture.ScalarKeysStart), `"duckDBScalarKeys": true`, `"duckDBScalarKeys": false`, 1)},
		{"null", strings.Replace(string(fixture.ScalarKeysStart), `"duckDBScalarKeys": true`, `"duckDBScalarKeys": null`, 1)},
		{"string", strings.Replace(string(fixture.ScalarKeysStart), `"duckDBScalarKeys": true`, `"duckDBScalarKeys": "true"`, 1)},
		{"noncomparison control", `{"type":"data.status","requestId":"status","dataComparison":{"jobId":"job","duckDBScalarKeys":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseCommand([]byte(tc.frame)); err == nil {
				t.Fatal("out-of-scope scalar-key flag was admitted")
			}
		})
	}
	filters := []tc.Filter{{Column: "label", Operator: "isNotNull"}}
	start.DataComparison.Source.Filters = &filters
	frame, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCommand(frame); err == nil {
		t.Fatal("scalar-key opt-in acquired filter authority")
	}
	for _, side := range []*DataReadSide{describe.DataComparison.Source, describe.DataComparison.Target} {
		side.Connection = Connection{Engine: "postgresql", Host: "localhost", Port: 5432, Database: "test", User: "test", SSLMode: "disable"}
	}
	frame, err = json.Marshal(describe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCommand(frame); err == nil {
		t.Fatal("scalar-key flag entered an unrelated engine")
	}
}
