package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBFreshSampleFramedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-fresh-sample-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBFreshSampleCapability {
		t.Fatal("invalid DuckDB fresh-sample fixture")
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || !command.ValidDuckDBProfileSample() ||
		command.Catalog.DuckDBProfileSample.Column != `exact"dec` || command.Catalog.DuckDBProfileSample.RowLimit != 2 {
		t.Fatal("closed DuckDB sample was refused")
	}
	for _, invalid := range [][2]string{
		{`"rowLimit": 2`, `"rowLimit": 1001`},
		{`"rowLimit": 2`, `"rowLimit": 2, "extra": false`},
		{`"rowLimit": 2`, `"rowLimit": 2, "rowLimit": 2`},
		{`"rowLimit": 2`, `"rowLimit": null`},
		{`"objectKind": "table"`, `"objectKind": "view"`},
		{`"objectKind": "table"`, `"objectKind": "table", "page": 0`},
		{`"objectKind": "table"`, `"objectKind": "table", "filters": []`},
		{`"nativeV1"`, `"nativeV1", "stream": true`},
		{`"resultValues": "nativeV1",`, ``},
		{`original-browse`, `fresh-query`},
		{`original-browse`, `\ud800`},
		{`"kind": "duckdbProfileSample"`, `"kind": "browse"`},
		{`"sourceQueryId": "original-browse"`, `"sourceQueryID": "original-browse"`},
	} {
		frame := bytes.Replace(fixture.Command, []byte(invalid[0]), []byte(invalid[1]), 1)
		if _, err := ParseCommand(frame); err == nil {
			t.Fatalf("unexpected sample command admitted: %s", invalid[1])
		}
	}
}
