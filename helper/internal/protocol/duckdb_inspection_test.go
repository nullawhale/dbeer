package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBStructureInspectionWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-structure-inspection-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Capability         string
		MetadataCapability string
		Metadata           tableedit.DuckDBInspectionResult
		ViewsCapability    string
		Views              tableedit.DuckDBInspectionResult
		Command            json.RawMessage
		Reply              Response
	}
	if json.Unmarshal(data, &f) != nil || f.Capability != DuckDBStructureInspectionCapability {
		t.Fatal("invalid inspection fixture")
	}
	c, err := ParseCommand(f.Command)
	if err != nil || !c.Structure.ValidDuckDBAtomicCreateMigration(c.Type) {
		t.Fatal("invalid inspection request", err)
	}
	if f.MetadataCapability != DuckDBReconstructionMetadataCapability || !f.Metadata.Request.IncludeMetadata ||
		len(f.Metadata.Objects) != 2 || f.Metadata.Objects[1].Definition == nil || !f.Metadata.Objects[1].Definition.ValidComments() ||
		f.Metadata.Objects[1].Definition.DuckDBComments == nil {
		t.Fatal("invalid inspection metadata fixture")
	}
	legacy := c.Structure.Migration.DuckDBInspection
	c.Structure.Migration.DuckDBInspection = &f.Metadata.Request
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := ParseCommand(encoded)
	if err != nil || !metadata.Structure.Migration.DuckDBInspection.IncludeMetadata {
		t.Fatal("metadata inspection rejected", err)
	}
	if f.ViewsCapability != DuckDBStructureInspectionViewsCapability || !f.Views.Request.IncludeViews ||
		!f.Views.Request.Valid() || len(f.Views.Objects) != 1 || f.Views.Objects[0].Definition == nil ||
		!f.Views.Objects[0].Definition.ValidViews(f.Views.Request.Tables[0]) {
		t.Fatal("invalid inspection views fixture")
	}
	c.Structure.Migration.DuckDBInspection = &f.Views.Request
	views, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if parsed, err := ParseCommand(views); err != nil || !parsed.Structure.Migration.DuckDBInspection.IncludeViews {
		t.Fatal("view inventory rejected", err)
	}
	for _, change := range [][2]string{
		{`"includeViews":true`, `"includeViews":false`}, {`"includeViews":true`, `"includeViews":null`},
		{`"includeMetadata":true`, `"unrelated":true`}, {`["witness"]`, `["witness","unrelated"]`},
		{`"includeMetadata":true,`, ``}, {`"includeViews":true`, `"includeViews":true,"sequence":{"name":"ids","column":"id"}`},
	} {
		payload := bytes.Replace(views, []byte(change[0]), []byte(change[1]), 1)
		if _, err := ParseCommand(payload); err == nil {
			t.Fatal("accepted invalid view inventory", change)
		}
	}
	result := f.Reply.Structure.Migration.DuckDBInspection
	if result == nil || !reflect.DeepEqual(&result.Request, legacy) || len(result.Objects) != 2 ||
		result.Objects[0].Definition.Keys[0].Kind != "primary" || result.Objects[1].Definition != nil {
		t.Fatal("invalid inspection response")
	}
	for _, change := range [][2]string{
		{"reconcile", "status"}, {"reconcile", "apply"}, {"reconcile", "preview"},
		{`"review"`, `"review","planId":"other"`}, {`"review"`, `"review","sql":"SELECT 1"`},
		{`"review"`, `"review","includeMetadata":false`}, {`"review"`, `"review","includeMetadata":null`},
		{`"review"`, `null`}, {`"42"`, `"042"`}, {`"42"`, `42`}, {`"42"`, `"4294967296"`},
		{`"9223372036854775809"`, `"0"`}, {`"second"`, `"FIRST"`}, {`"first", "second"`, `"a","b","c","d","e","f","g","h","i"`},
		{`"duckDBInspection":`, `"apply":{},"duckDBInspection":`},
	} {
		payload := bytes.Replace(f.Command, []byte(change[0]), []byte(change[1]), 1)
		if _, err := ParseCommand(payload); err == nil {
			t.Fatal("accepted invalid inspection", change)
		}
	}
}
