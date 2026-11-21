package protocol

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

func TestDuckDBReviewedChangesWireScope(t *testing.T) {
	fixtureBytes, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-changes-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int
		Preview json.RawMessage
		Source  ResultSource
	}
	if err := json.Unmarshal(fixtureBytes, &fixture); err != nil || fixture.Version != 1 {
		t.Fatalf("invalid reviewed changes fixture: %v", err)
	}
	command, err := ParseCommand(fixture.Preview)
	if err != nil || command.Changes == nil || !command.Changes.Valid() {
		t.Fatalf("invalid reviewed changes preview: %v", err)
	}
	request := command.Changes
	change := request.Changes[0]
	oldID, null, ok := change.Original[1].DuckDBBigInt()
	newValue, newNull, newOK := change.Values[0].Value.DuckDBBigInt()
	if oldID != math.MinInt64 || null || !ok || newValue != math.MaxInt64 || newNull || !newOK ||
		request.SourceServerIdentity != fixture.Source.SourceServerIdentity || len(fixture.Source.Columns) != 2 ||
		!fixture.Source.Columns[0].Editable || fixture.Source.Columns[1].Editable || fixture.Source.Columns[1].PrimaryKey != 1 {
		t.Fatal("native exact values or managed source binding were altered")
	}
	if _, err := json.Marshal(fixture.Source); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*ChangesRequest)
	}{
		{"absent provenance", func(r *ChangesRequest) { r.SourceServerIdentity = "" }},
		{"stable storage token", func(r *ChangesRequest) { r.Changes[0].StorageToken = "opaque" }},
		{"mixed engine", func(r *ChangesRequest) { r.Columns[1].Engine = "mariadb" }},
		{"write alias", func(r *ChangesRequest) { r.Columns[1].NativeType = "INT8" }},
		{"delete", func(r *ChangesRequest) { r.Changes[0].Kind = "delete"; r.Changes[0].Values = nil }},
		{"insert", func(r *ChangesRequest) { r.Changes[0].Kind = "insert"; r.Changes[0].Original = nil }},
		{"default", func(r *ChangesRequest) { r.Changes[0].Values[0].Value = CellValue{Kind: "default"} }},
		{"noncanonical number", func(r *ChangesRequest) { n := "-0"; r.Changes[0].Values[0].Value.Value = &n }},
		{"overflow", func(r *ChangesRequest) { n := "9223372036854775808"; r.Changes[0].Values[0].Value.Value = &n }},
	} {
		t.Run(test.name, func(t *testing.T) {
			command, err := ParseCommand(fixture.Preview)
			if err != nil || command.Changes == nil {
				t.Fatal("review fixture missing")
			}
			test.mutate(command.Changes)
			var frame map[string]json.RawMessage
			if err := json.Unmarshal(fixture.Preview, &frame); err != nil {
				t.Fatal(err)
			}
			frame["changes"], err = json.Marshal(command.Changes)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			if command.Changes.Valid() {
				t.Fatal("out-of-scope reviewed changes accepted")
			}
			if _, err := ParseCommand(raw); err == nil {
				t.Fatal("out-of-scope reviewed changes accepted on the wire")
			}
		})
	}
}
