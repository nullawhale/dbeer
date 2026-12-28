//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBTypedUUIDParametersRoundTrip(t *testing.T) {
	var fixture struct {
		Execute json.RawMessage
		Values  []*string
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-uuid-parameters-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	command, err := protocol.ParseCommand(fixture.Execute)
	if err != nil {
		t.Fatal(err)
	}
	checkDuckDBTypedParameters(t, command, "UUID", "native", fixture.Values)
}

func TestDuckDBTypedBinaryParametersRoundTrip(t *testing.T) {
	command, err := protocol.ParseCommand([]byte(`{"type":"execute","requestId":"request","sessionId":"local","queryId":"query",
		"sql":"SELECT :payload, :empty, :missing, :payload", "parameters":[
		{"name":"payload","type":"binary","value":"AID/"},
		{"name":"empty","type":"binary","value":""},
		{"name":"missing","type":"binary","value":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	payload, empty := "AID/", ""
	checkDuckDBTypedParameters(t, command, "BLOB", "binary", []*string{&payload, &empty, nil, &payload})
}

func checkDuckDBTypedParameters(t *testing.T, command protocol.Command, nativeType, kind string, values []*string) {
	t.Helper()
	owner := openFixedFixture(t, fixedFixture(t, ""))
	var columns []protocol.Column
	var rows [][]protocol.NativeValue
	receipt, err := runRawTypedRead(t.Context(), owner, command.SQL, command.Parameters, rawReadCallbacks{
		Begin: func(result []protocol.Column) error { columns = result; return nil },
		ReceiveChunk: func(chunk rawChunk) error {
			for i := range chunk.RowCount() {
				row, err := chunk.Row(i)
				if err != nil {
					return err
				}
				rows = append(rows, row)
			}
			return nil
		},
	})
	if err != nil || receipt.Terminal != rawTerminalEOF || len(rows) != 1 ||
		len(rows[0]) != len(values) || len(columns) != len(values) {
		t.Fatalf("bound %s read did not complete: %+v %v", nativeType, receipt, err)
	}
	for i, want := range values {
		value := rows[0][i]
		if columns[i].NativeType != nativeType || (want == nil && value.Kind != "null") ||
			(want != nil && (value.Kind != kind || value.Value == nil || *value.Value != *want)) {
			t.Fatalf("bound %s value or type changed at column %d", nativeType, i)
		}
	}
}

func TestDuckDBExactParametersRoundTripAndExplain(t *testing.T) {
	var fixture struct{ Execute json.RawMessage }
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-exact-parameters-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	command, err := protocol.ParseCommand(fixture.Execute)
	if err != nil {
		t.Fatal(err)
	}
	owner := openFixedFixture(t, fixedFixture(t, ""))
	for _, parameter := range command.Parameters {
		typ := protocol.DuckDBExtendedParameterType(parameter.Type)
		var columns []protocol.Column
		var row []protocol.NativeValue
		bindings := []protocol.QueryParameter{parameter, {Name: "absent", Type: parameter.Type}}
		receipt, err := runRawTypedRead(t.Context(), owner, "SELECT :"+parameter.Name+", :absent", bindings, rawReadCallbacks{
			Begin: func(result []protocol.Column) error { columns = result; return nil },
			ReceiveChunk: func(chunk rawChunk) error {
				var err error
				row, err = chunk.Row(0)
				return err
			},
		})
		if err != nil || receipt.Terminal != rawTerminalEOF || len(columns) != 2 || len(row) != 2 ||
			columns[0].NativeType != typ || columns[1].NativeType != typ || row[1].Kind != "null" ||
			row[1].Value != nil || row[1].NativeType != typ {
			t.Fatalf("%s read failed to preserve native type or NULL: %v", parameter.Name, err)
		}
		if parameter.Value != nil && (row[0].Kind != protocol.DuckDBSearchKind(typ) || row[0].Value == nil || *row[0].Value != *parameter.Value) {
			t.Fatalf("%s precision changed", parameter.Name)
		}
	}
	session := open(t, createFixture(t, "exact parameter fixture"))
	for _, mode := range []string{"plan", "analyze"} {
		request := protocol.ExplainRequest{SQL: command.SQL, Mode: mode, Parameters: command.Parameters,
			Context: &protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile",
				SessionID: "original", RangeLength: len(command.SQL), TransactionStatus: "idle"}}
		prepared, err := session.PrepareExplain(request)
		if err != nil {
			t.Fatalf("could not prepare exact %s", mode)
		}
		reply := session.ExecuteExplain(t.Context(), protocol.Command{Type: "explain.run", QueryID: "query",
			RequestID: "request", SessionID: "original", Explain: &request, Authorization: "synthetic-adapter-test",
			PreparedExplainSQL: prepared.Preview.SQL})
		if reply.Type != "explain.result" || reply.Explain == nil || reply.Explain.Status != "tree" || !reply.SQLCompleted {
			t.Fatalf("bound %s did not complete: %s %s", mode, reply.Type, reply.Category)
		}
	}
}
