package protocol

import (
	"bytes"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBReconstructionViewsWire(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reconstruction-views-v1.json")
	var f struct {
		Version    int
		Capability string
		Load       json.RawMessage
		Baseline   tableedit.Baseline
		Draft      tableedit.Draft
	}
	if err != nil || json.Unmarshal(raw, &f) != nil || f.Capability != DuckDBReconstructionViewsCapability || f.Version != 1 {
		t.Fatal("missing view preservation fixture")
	}
	c, err := ParseCommand(f.Load)
	if err != nil || c.Structure == nil || !c.Structure.ValidDuckDBReconstruction(c.Type) || !c.Structure.ObserveDuckDBViews ||
		c.Structure.ValidDuckDBARTIndex(c.Type) || c.Structure.ValidDuckDBColumnAppend(c.Type) {
		t.Fatal("view evidence requires an independent reconstruction inventory", err)
	}
	key := []byte(`"observeDuckDBViews": true`)
	for _, value := range []string{"false", "null", `"true"`, `true,"observeDuckDBViews":true`, `true,"observeDuckDBARTContent":true`} {
		wrong := bytes.Replace(f.Load, key, []byte(`"observeDuckDBViews":`+value), 1)
		if _, err := ParseCommand(wrong); err == nil || bytes.Equal(wrong, f.Load) {
			t.Error("malformed inventory request accepted")
		}
	}
	b := f.Baseline
	b.DuckDBReconstruction = true
	b.NativeTargetID = b.DuckDBReconstructionTableIdentity
	b.Scope = tableedit.Fingerprint("view-scope")
	if !tableedit.ValidBaseline(b) || len(b.DuckDBViews) != 1 {
		t.Fatal("view inventory was lost")
	}
	if _, err := tableedit.DuckDBReconstructionColumns(b, f.Draft); err != nil {
		t.Fatal("view-safe reorder denied", err)
	}
	for _, columns := range [][]string{nil, {"id", "id"}, {"unknown"}, {"ID"}, {"count(*)"}} {
		b.DuckDBViews[0].Columns = columns
		if tableedit.ValidBaseline(b) {
			t.Error("invalid view binding admitted")
		}
	}
}
