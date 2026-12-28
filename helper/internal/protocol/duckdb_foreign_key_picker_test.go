package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBForeignKeyPickerWireKeepsExactOriginalScope(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-foreign-key-picker-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
	}
	if json.Unmarshal(raw, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBReviewedForeignKeyCapability {
		t.Fatal("invalid DuckDB foreign key picker fixture")
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || !command.ValidDuckDBForeignKeyPicker() || command.Catalog.DuckDBForeignKeyPickerSourceQueryID != "child-browse" {
		t.Fatal("the picker lost the original child Browse")
	}
	for _, mutation := range [][2]string{
		{`"page": 0`, `"page": 1`},
		{`"page": 0`, `"page": 0, "sort": []`},
		{`"eq"`, `"ne"`},
		{`"-9223372036854775808"`, `"01"`},
		{`"child-browse"`, `"parent-picker"`},
		{`"resultValues": "nativeV1"`, `"resultValues": "nativeV1", "stream": false`},
		{`"kind": "duckdbForeignKeyPicker"`, `"kind": "browse"`},
	} {
		frame := bytes.Replace(fixture.Command, []byte(mutation[0]), []byte(mutation[1]), 1)
		if _, err := ParseCommand(frame); err == nil {
			t.Fatalf("accepted substituted picker scope: %s", mutation[1])
		}
	}
}
