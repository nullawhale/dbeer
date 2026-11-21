package protocol

import (
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedColumnAppendWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-column-append-v1.json")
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
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBColumnAppendCapability {
		t.Fatal("invalid reviewed append fixture", err)
	}
	connect, err := ParseCommand(fixture.Connection)
	if err != nil || connect.Connection == nil || connect.Connection.SessionPurpose != DuckDBColumnAppendPurpose ||
		connect.Connection.DuckDB == nil || !connect.Connection.DuckDB.ReviewedWrites || connect.Connection.Policy == nil || connect.Connection.Policy.ReadOnly {
		t.Fatal("managed append scope did not survive framing", err)
	}
	settings := *connect.Connection
	settings.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if settings.Valid() {
		t.Fatal("readonly connection accepted a append writer purpose")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBColumnAppend(load.Type) || load.Structure.ValidDuckDBCreate(load.Type) ||
		*load.Structure.Target != fixture.Baseline.Target {
		t.Fatal("append Load did not keep a separate existing target", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBColumnAppend(preview.Type) ||
		preview.Structure.BaselineID != fixture.Baseline.ID || len(preview.Structure.Draft.Columns) != 1 {
		t.Fatal("append Preview did not preserve exact nullable BIGINT intent", err)
	}
	observed := fixture.Outcome.Observed
	if observed == nil || observed.Target != fixture.Baseline.Target ||
		!tableedit.IsDigest(fixture.Baseline.DuckDBColumnAppendTableIdentity) ||
		observed.DuckDBColumnAppendTableIdentity != fixture.Baseline.DuckDBColumnAppendTableIdentity ||
		len(observed.Indexes) != 0 || len(fixture.Baseline.Indexes) != 0 ||
		fixture.Unknown.ExecutionID != fixture.Outcome.ExecutionID || fixture.Unknown.PlanID != fixture.Plan.ID ||
		len(observed.Columns) != 3 || observed.Columns[0] != fixture.Baseline.Columns[0] ||
		observed.Columns[1] != fixture.Baseline.Columns[1] || observed.Columns[2].Name != `future"value` ||
		observed.Columns[2].NativeType != "BIGINT" || !observed.Columns[2].Nullable ||
		fixture.Unknown.Observed != nil || fixture.Unknown.RefreshError == "" {
		t.Fatal("retained append table identity or acknowledgement differs across frames")
	}
	for _, kind := range []string{"structure.apply.result", "structure.status.result"} {
		payload, err := json.Marshal(Response{Type: kind, RequestID: "request", SessionID: "reviewed-append-owner",
			QueryID: "query", Connected: false, TransactionStatus: "unknown", Structure: &tableedit.Reply{Outcome: &fixture.Unknown}})
		var response map[string]json.RawMessage
		if err != nil || json.Unmarshal(payload, &response) != nil || string(response["connected"]) != "false" ||
			response["transactionStatus"] != nil || response["structure"] == nil {
			t.Fatal("retired owner did not retain a decodable unknown receipt", err)
		}
	}
}
