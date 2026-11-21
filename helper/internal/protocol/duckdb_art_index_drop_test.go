package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedARTIndexDropWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-art-index-drop-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                   int
		Capability                string
		Connection, Load, Preview json.RawMessage
		Baseline                  tableedit.Baseline
		Plan                      tableedit.Plan
		Outcome, Unknown          tableedit.Outcome
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBARTIndexDropCapability {
		t.Fatal("invalid reviewed ART removal fixture", err)
	}
	connect, err := ParseCommand(fixture.Connection)
	if err != nil || connect.Connection == nil || connect.Connection.SessionPurpose != DuckDBARTIndexDropPurpose ||
		connect.Connection.DuckDB == nil || !connect.Connection.DuckDB.ReviewedWrites || connect.Connection.Policy == nil || connect.Connection.Policy.ReadOnly {
		t.Fatal("managed ART removal did not survive framing", err)
	}
	settings := *connect.Connection
	settings.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if settings.Valid() {
		t.Fatal("readonly connection accepted a dedicated ART removal purpose")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBARTIndex(load.Type) ||
		*load.Structure.Target != fixture.Baseline.Target {
		t.Fatal("ART removal lost its retained existing-table target", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	want := tableedit.Draft{Columns: []tableedit.Column{}, AllowDestructive: true,
		Indexes: []tableedit.IndexEdit{{Action: "drop", Name: "payload_idx"}}}
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBARTIndex(preview.Type) ||
		preview.Structure.BaselineID != fixture.Baseline.ID || !reflect.DeepEqual(preview.Structure.Draft, &want) {
		t.Fatal("ART removal Preview lost its explicit scoped consent", err)
	}
	observed := fixture.Outcome.Observed
	if observed == nil || observed.Target != fixture.Baseline.Target || !fixture.Plan.Destructive ||
		!tableedit.IsDigest(fixture.Baseline.DuckDBARTIndexTableIdentity) || len(fixture.Baseline.Indexes) != 1 ||
		observed.DuckDBARTIndexTableIdentity != fixture.Baseline.DuckDBARTIndexTableIdentity ||
		len(observed.Indexes) != 0 || fixture.Unknown.ExecutionID != fixture.Outcome.ExecutionID ||
		fixture.Unknown.PlanID != fixture.Plan.ID || fixture.Unknown.Observed != nil || fixture.Unknown.RefreshError == "" {
		t.Fatal("removal receipt does not distinguish preserved table from the removed index")
	}
}
