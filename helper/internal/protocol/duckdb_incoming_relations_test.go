package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBIncomingRelationsFramedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-incoming-relations-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
		Reply      Response
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBIncomingRelationsCapability {
		t.Fatal("invalid DuckDB incoming-relations fixture")
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || !command.ValidDuckDBIncomingRelations() || command.Catalog.DuckDBIncomingSourceQueryID != "parent-browse" ||
		command.Catalog.Object != "Parent Record" || fixture.Reply.SessionID != command.SessionID ||
		len(fixture.Reply.Rows) != 2 || *fixture.Reply.Rows[0][7] != "1" || *fixture.Reply.Rows[1][7] != "2" {
		t.Fatal("incoming relation frame lost the loaded owner or native composite order", err)
	}
	for _, invalid := range [][2]string{
		{`"parent-browse"`, `"incoming-query"`},
		{`"parent-browse"`, `"\ud800"`},
		{`"parent-browse"`, `"parent-browse", "duckdbIncomingSourceQueryId": "parent-browse"`},
		{`"objectKind": "table"`, `"objectKind": "view"`},
		{`"objectKind": "table"`, `"objectKind": "table", "page": 0`},
		{`"objectKind": "table"`, `"objectKind": "table", "filters": []`},
		{`"catalog": {`, `"resultValues": "nativeV1", "catalog": {`},
		{`"duckdbIncomingRelations"`, `"columns"`},
	} {
		frame := bytes.Replace(fixture.Command, []byte(invalid[0]), []byte(invalid[1]), 1)
		if _, err := ParseCommand(frame); err == nil {
			t.Fatalf("unexpected incoming command admitted: %s", invalid[1])
		}
	}
}
