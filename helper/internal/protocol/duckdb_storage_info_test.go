package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBStorageInfoFramedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-storage-info-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
		Reply      Response
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBStorageInfoCapability {
		t.Fatal("invalid Storage Info fixture")
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || !command.ValidDuckDBStorageInfo() || fixture.Reply.SessionID != command.SessionID ||
		fixture.Reply.TransactionStatus != "idle" || len(fixture.Reply.Columns) != 11 ||
		fixture.Reply.RowCount != 2 || *fixture.Reply.Rows[0][10] != "true" || *fixture.Reply.Rows[1][10] != "false" {
		t.Fatal("storage evidence lost the selected session or native persistence", err)
	}
	for _, invalid := range [][2]string{
		{`"items"`, `"\ud800"`},
		{`"items"`, `"items", "object": "elsewhere"`},
		{`"objectKind": "table"`, `"objectKind": "view"`},
		{`"objectKind": "table"`, `"objectKind": "table", "page": 0`},
		{`"objectKind": "table"`, `"objectKind": "table", "filters": []`},
		{`"objectKind": "table"`, `"objectKind": "table", "identity": ""`},
		{`"catalog": {`, `"stream": false, "catalog": {`},
		{`"catalog": {`, `"authorization": "token", "catalog": {`},
		{`"catalog": {`, `"sessionId": "owner", "catalog": {`},
	} {
		frame := bytes.Replace(fixture.Command, []byte(invalid[0]), []byte(invalid[1]), 1)
		if _, err := ParseCommand(frame); err == nil {
			t.Fatalf("unexpected storage command admitted: %s", invalid[1])
		}
	}
}
