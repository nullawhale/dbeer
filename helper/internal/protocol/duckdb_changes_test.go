package protocol

import (
	"encoding/json"
	"math"
	"os"
	"strings"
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
		{"delete with assignment", func(r *ChangesRequest) { r.Changes[0].Kind = "delete" }},
		{"incomplete insert", func(r *ChangesRequest) { r.Changes[0].Kind = "insert"; r.Changes[0].Original = nil }},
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

func TestDuckDBReviewedTypedChangesWireExactScalars(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-typed-rows-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Preview    json.RawMessage
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBReviewedTypedRowsCapability {
		t.Fatal("invalid DuckDB typed change fixture", err)
	}
	read := func() *ChangesRequest {
		t.Helper()
		command, err := ParseCommand(fixture.Preview)
		if err != nil || command.Changes == nil {
			t.Fatal("canonical typed values did not survive framing", err)
		}
		return command.Changes
	}
	request := read()
	if len(request.Columns) != 6 || len(request.Changes) != 1 || *request.Changes[0].Original[3].Value != "before\x00é" ||
		*request.Changes[0].Original[4].Value != "" || request.Changes[0].Values[0].Value.Kind != "null" ||
		*request.Changes[0].Values[1].Value.Value != "" || *request.Changes[0].Values[2].Value.Value != "AP8=" {
		t.Fatal("wire did not distinguish literal text, empty binary and SQL NULL")
	}
	changeText := func(text string) CellValue { return CellValue{Kind: "text", Value: &text} }
	for _, test := range []struct {
		label  string
		mutate func(*ChangesRequest)
	}{
		{"integer overflow", func(r *ChangesRequest) { r.Changes[0].Original[1] = changeText("-2147483649") }},
		{"boolean spelling", func(r *ChangesRequest) { r.Changes[0].Original[2] = changeText("True") }},
		{"plain text as blob", func(r *ChangesRequest) { r.Changes[0].Original[4] = changeText("AP8=") }},
		{"noncanonical Base64", func(r *ChangesRequest) { text := "AP9="; r.Changes[0].Original[4].Value = &text }},
		{"oversized text", func(r *ChangesRequest) {
			r.Changes[0].Original[3] = changeText(strings.Repeat("x", MaxDuckDBChangeValueBytes+1))
		}},
		{"decimal rounded by scale", func(r *ChangesRequest) {
			r.Changes[0].Values[3].Value = changeText("1.000000000000000000001")
		}},
		{"decimal precision overflow", func(r *ChangesRequest) {
			r.Changes[0].Values[3].Value = changeText("1000000000000000000.00000000000000000000")
		}},
		{"negative zero", func(r *ChangesRequest) { r.Changes[0].Values[3].Value = changeText("-0.00000000000000000000") }},
		{"typed SQL fragment", func(r *ChangesRequest) { r.Columns[5].NativeType = "DECIMAL(38,20); DROP TABLE t" }},
		{"duplicate assignment", func(r *ChangesRequest) { r.Changes[0].Values[1] = r.Changes[0].Values[0] }},
		{"implicit default", func(r *ChangesRequest) { r.Changes[0].Values[0].Value = CellValue{Kind: "default"} }},
	} {
		t.Run(test.label, func(t *testing.T) {
			request := read()
			test.mutate(request)
			if request.Valid() {
				t.Fatal("invalid typed change was accepted")
			}
		})
	}
}

func TestDuckDBReviewedTypedChangesWireKeyOnlyWithoutBigInt(t *testing.T) {
	raw := []byte(`{"type":"changes.preview","requestId":"review","sessionId":"owner","queryId":"preview",
		"changes":{"schema":"main","table":"key_only","sourceServerIdentity":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"columns":[{"name":"k","nativeType":"BLOB","engine":"duckdb"}],
		"changes":[{"kind":"delete","original":[{"kind":"binary","value":""}]}]}}`)
	command, err := ParseCommand(raw)
	if err != nil || command.Changes == nil || len(command.Changes.Columns) != 1 {
		t.Fatal("the wire rejected an exact key-only typed delete", err)
	}
	command.Changes.Changes[0].Kind = "update"
	empty := ""
	command.Changes.Changes[0].Values = []ColumnAssignment{{Column: "k", Value: CellValue{Kind: "binary", Value: &empty}}}
	if command.Changes.Valid() {
		t.Fatal("a one-column table accepted a request with no possible nonkey change")
	}
}
