package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBSequenceCreateContract(t *testing.T) {
	var fixture struct {
		Version             int
		Purpose, Capability string
		Draft               json.RawMessage
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-sequence-create-v1.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Purpose != DuckDBSequenceCreatePurpose ||
		fixture.Capability != DuckDBSequenceCreateCapability {
		t.Fatal("invalid fixture", err)
	}
	raw := `{"type":"structure.preview","requestId":"preview","sessionId":"owner","queryId":"q","structure":{"baselineId":"base","draft":` + string(fixture.Draft) + "}}"
	cmd, err := ParseCommand([]byte(raw))
	if err != nil || cmd.Structure == nil || !cmd.Structure.ValidDuckDBSequenceCreate(cmd.Type) || cmd.Structure.ValidDuckDBCreate(cmd.Type) ||
		cmd.Structure.Draft.ValidateForEngine("postgresql") == nil || cmd.Structure.Draft.ValidateForEngine("duckdb") != nil {
		t.Fatal("sequence owner or engine is not bound", err)
	}
	for _, invalid := range []string{
		strings.Replace(raw, `"ticket_id"`, `"foo'); DROP TABLE facts; --"`, 1),
		strings.Replace(raw, `"ticket_id"`, `"main.ticket_id"`, 1),
		strings.Replace(raw, `"ticket_id"`, `"ticket_id","sql":"DROP TABLE facts"`, 1),
		strings.Replace(raw, `"column": "id"`, `"column": "qty"`, 1),
		strings.Replace(raw, `"column": "id"`, `"column": "Id"`, 1),
		strings.Replace(raw, `"authoringVersion": 2`, `"authoringVersion": 4`, 1),
		strings.Replace(raw, `"kind": "none"`, `"kind": "expression","value":"nextval('other')"`, 1),
	} {
		if invalid == raw {
			t.Fatal("missing mutation")
		}
		if command, err := ParseCommand([]byte(invalid)); err == nil && command.Structure.ValidDuckDBSequenceCreate(command.Type) {
			t.Fatal("unsupported sequence changed the request contract")
		}
	}
	sequence := &tableedit.DuckDBSequence{Name: "ticket_id", Column: "id"}
	req := tableedit.DuckDBInspection{PlanID: "preview", ExecutionID: "execution", Device: "1", Inode: "2", Tables: []string{"tickets"}, Sequence: sequence}
	if !req.Valid() {
		t.Fatal("invalid sequence inspection")
	}
	req.Tables = append(req.Tables, "other")
	if req.Valid() {
		t.Fatal("unrelated tables were admitted")
	}
}
