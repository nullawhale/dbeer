package protocol

import (
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedARTIndexWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-art-index-v1.json")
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
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBARTIndexCreateCapability {
		t.Fatal("invalid reviewed ART fixture", err)
	}
	connect, err := ParseCommand(fixture.Connection)
	if err != nil || connect.Connection == nil || connect.Connection.SessionPurpose != DuckDBARTIndexPurpose ||
		connect.Connection.DuckDB == nil || !connect.Connection.DuckDB.ReviewedWrites || connect.Connection.Policy == nil || connect.Connection.Policy.ReadOnly {
		t.Fatal("managed ART scope did not survive framing", err)
	}
	settings := *connect.Connection
	settings.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if settings.Valid() {
		t.Fatal("readonly connection accepted an ART writer purpose")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBARTIndex(load.Type) || load.Structure.ValidDuckDBCreate(load.Type) ||
		*load.Structure.Target != fixture.Baseline.Target {
		t.Fatal("ART Load did not keep a separate existing target", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBARTIndex(preview.Type) ||
		preview.Structure.BaselineID != fixture.Baseline.ID || len(preview.Structure.Draft.Indexes) != 1 {
		t.Fatal("ART Preview did not preserve exact typed index intent", err)
	}
	observed := fixture.Outcome.Observed
	if observed == nil || observed.Target != fixture.Baseline.Target ||
		!tableedit.IsDigest(fixture.Baseline.DuckDBARTIndexTableIdentity) ||
		observed.DuckDBARTIndexTableIdentity != fixture.Baseline.DuckDBARTIndexTableIdentity ||
		len(observed.Indexes) != 1 || len(fixture.Baseline.Indexes) != 0 ||
		fixture.Unknown.ExecutionID != fixture.Outcome.ExecutionID || fixture.Unknown.PlanID != fixture.Plan.ID ||
		fixture.Unknown.Observed != nil || fixture.Unknown.RefreshError == "" {
		t.Fatal("retained ART table identity or acknowledgement differs across frames")
	}
}
