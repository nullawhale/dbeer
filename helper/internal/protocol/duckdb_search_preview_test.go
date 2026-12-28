package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBSearchPreviewRequiresItsOwnScope(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-preview-v1.json")
	var fixture struct {
		Capability, ViewFilterCapability string
		Connect, Search, Preview         json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Capability != DuckDBSearchPreviewCapability ||
		fixture.ViewFilterCapability != DuckDBViewFiltersCapability {
		t.Fatal("missing preview contract")
	}
	connect, err := ParseCommand(fixture.Connect)
	if err != nil || !connect.Connection.DuckDBSearchPreview {
		t.Fatal("preview not negotiated")
	}
	command, err := ParseCommand(fixture.Preview)
	if err != nil || !command.ValidDuckDBSearchPreview() || command.ValidDuckDBRelationSearch(true, true) ||
		command.ValidDuckDBScopedSearch(true, false, true) || !command.ValidDuckDBScopedSearch(true, true, true) {
		t.Fatal("preview lacks independent opt-in")
	}
	for _, bad := range []struct {
		frame    []byte
		old, new string
	}{
		{fixture.Connect, `"duckdbSearchPreview": true`, `"duckdbSearchPreview": false`},
		{fixture.Connect, `"duckdbSearchRelations": true,`, ""},
		{fixture.Connect, `"valueSearch"`, `"schemaWatch"`},
		{fixture.Preview, `"filtered"`, `"observation"`},
		{fixture.Preview, `"observation"`, `"observation","duckdbSearchSourceQueryId":"another"`},
		{fixture.Preview, `"observation"`, `"observation","page":0`},
		{fixture.Preview, `"observation"`, `"observation","cursor":"old"`},
		{fixture.Preview, `"observation"`, `"\ud800"`},
		{fixture.Preview, `"eq"`, `"ne"`},
		{fixture.Preview, `"duckdbSearchPreview"`, `"browse"`},
		{fixture.Preview, `"resultValues": "nativeV1",`, ""},
	} {
		if _, err := ParseCommand(bytes.Replace(bad.frame, []byte(bad.old), []byte(bad.new), 1)); err == nil {
			t.Fatal("malformed preview was accepted", bad.old)
		}
	}
}

func TestDuckDBExactIncomingUsesOnlyOriginalTableQuery(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-exact-incoming-v1.json")
	var fixture struct {
		Capability string
		Command    json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Capability != DuckDBExactIncomingCapability {
		t.Fatal("missing incoming fixture")
	}
	c, err := ParseCommand(fixture.Command)
	if err != nil || !c.ValidDuckDBIncomingRelations() || c.Catalog.Kind != DuckDBExactIncomingCatalogKind {
		t.Fatal("exact incoming frame missing")
	}
	for _, bad := range [][2]string{{`"discovery"`, `"original-parent"`}, {`"table"`, `"view"`},
		{`"original-parent"`, `"original-parent","page":0`}, {`"original-parent"`, `"original-parent","filterExpression":null`}} {
		if _, err := ParseCommand(bytes.Replace(fixture.Command, []byte(bad[0]), []byte(bad[1]), 1)); err == nil {
			t.Fatal("out-of-scope incoming frame admitted")
		}
	}
}
