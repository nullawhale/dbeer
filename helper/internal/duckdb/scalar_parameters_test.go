//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBScalarParametersKeepOffsetsDecimalScaleAndNestedNulls(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-scalar-parameters-v1.json")
	var fixture struct {
		Connect, Execute                   json.RawMessage
		Capability, NestedSQL, PreparedSQL string
		NativeTypes                        []string
		Values                             []*string
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Capability != protocol.DuckDBScalarParametersCapability {
		t.Fatal("missing scalar inputs")
	}
	connect, err := protocol.ParseCommand(fixture.Connect)
	if err != nil || connect.Connection == nil || !connect.Connection.DuckDBScalarParameters {
		t.Fatal("scalar connection flag was not parsed")
	}
	c, err := protocol.ParseCommand(fixture.Execute)
	if err != nil || !protocol.NeedsDuckDBScalarParameters(c.Parameters) {
		t.Fatal("scalar bindings were not recognized")
	}
	path := fixedFixture(t, "")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c.Authorization = "synthetic-adapter-test"
	legacy := open(t, path)
	defer legacy.Close()
	if got := legacy.Execute(t.Context(), c); got.Type != "error" || !got.SQLNotExecuted {
		t.Fatal("older connection accepted new scalar bindings")
	}
	connect.Connection.DuckDB.Path = path
	opened, err := Open(t.Context(), *connect.Connection)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	owner := opened.(*Session)
	if !owner.SupportsDuckDBScalarParameters() || legacy.SupportsDuckDBScalarParameters() {
		t.Fatal("scalar opt-in crossed connection boundary")
	}
	literal := protocol.Command{Type: "execute", ResultValues: protocol.NativeResultValuesFormat,
		SQL: "SELECT [NULL::DECIMAL(38,38)] AS fractions, [NULL::TIMESTAMPTZ] AS instants"}
	for _, connection := range []*Session{legacy, owner} {
		result := connection.Execute(t.Context(), literal)
		if len(result.NativeValues) != 1 || len(result.NativeValues[0]) != 2 {
			t.Fatal("literal nested read missing", result.Category)
		}
		for i, typ := range []string{"DECIMAL(38,38)", "TIMESTAMP WITH TIME ZONE"} {
			if connection == legacy {
				typ = ""
			}
			items := result.NativeValues[0][i].Items
			if len(items) != 1 || items[0].Kind != "null" || items[0].NativeType != typ {
				t.Fatal("typed scalar leaf lost its owner or declaration")
			}
		}
	}
	got := owner.Execute(t.Context(), c)
	if got.Type != "query.result" || len(got.NativeValues) != 1 || len(got.NativeValues[0]) != len(fixture.Values) ||
		len(got.Columns) != len(fixture.NativeTypes) || len(got.Rows) != 1 || got.Truncated {
		t.Fatal("incomplete bound scalar result", got.Type, got.Category)
	}
	check := func(cell protocol.NativeValue, position int) {
		t.Helper()
		want := fixture.Values[position]
		if !cell.Valid() || cell.NativeType != fixture.NativeTypes[position] ||
			want == nil && (cell.Kind != "null" || cell.Value != nil) ||
			want != nil && (cell.Value == nil || *cell.Value != *want) {
			t.Fatal("lossy scalar or untyped NULL", position, cell.Kind, cell.NativeType)
		}
	}
	for i, cell := range got.NativeValues[0] {
		check(cell, i)
		if got.Columns[i].NativeType != fixture.NativeTypes[i] || (cell.Value == nil) != (got.Rows[0][i] == nil) ||
			cell.Value != nil && *got.Rows[0][i] != *cell.Value {
			t.Fatal("inconsistent scalar display", i)
		}
	}
	for _, mode := range []string{"plan", "analyze"} {
		request := protocol.ExplainRequest{SQL: c.SQL, Mode: mode, Parameters: c.Parameters,
			Context: &protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile", RangeLength: len(c.SQL), SessionID: c.SessionID, TransactionStatus: "idle"}}
		if _, err := legacy.PrepareExplain(request); err == nil {
			t.Fatal("older owner prepared new scalar Explain")
		}
		prepared, err := owner.PrepareExplain(request)
		if err != nil || !strings.HasSuffix(prepared.Preview.SQL, fixture.PreparedSQL) {
			t.Fatal("new scalar Explain did not retain the exact statement")
		}
		explained := owner.ExecuteExplain(t.Context(), protocol.Command{Type: "explain.run", RequestID: "request", SessionID: c.SessionID,
			QueryID: "plan", Explain: &request, Authorization: c.Authorization, PreparedExplainSQL: prepared.Preview.SQL})
		if explained.Type != "explain.result" || explained.Explain == nil || !explained.Explain.Valid() || !explained.SQLCompleted {
			t.Fatal("bound Explain did not finish", mode, explained.Category)
		}
	}
	c.SQL = fixture.NestedSQL
	nested := owner.Execute(t.Context(), c)
	if nested.Type != "query.result" || len(nested.NativeValues) != 1 || len(nested.NativeValues[0]) != 5 {
		t.Fatal("nested values not delivered", nested.Type, nested.Category)
	}
	row := nested.NativeValues[0]
	if len(row[0].Entries) != 3 || len(row[1].Entries) != 1 || len(row[2].Entries) != 1 ||
		len(row[3].Items) != 2 || len(row[4].Items) != 2 {
		t.Fatal("nested containers were flattened")
	}
	check(row[0].Entries[0].Value, 4)
	check(row[0].Entries[1].Value, 7)
	check(row[0].Entries[2].Value, 12)
	check(row[1].Entries[0].Key, 0)
	check(row[1].Entries[0].Value, 5)
	check(row[2].Entries[0].Value, 9)
	check(row[3].Items[0], 7)
	check(row[3].Items[1], 10)
	check(row[4].Items[0], 6)
	check(row[4].Items[1], 11)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if result := owner.Execute(ctx, c); result.Type != "error" || len(result.NativeValues) != 0 {
		t.Fatal("cancelled nested request delivered a result")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("bound read changed the selected file")
	}
}
