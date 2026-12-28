package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBEnumCreateContract(t *testing.T) {
	var fixture struct {
		Version             int
		Purpose, Capability string
		Draft               json.RawMessage
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-enum-create-v1.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Purpose != DuckDBEnumCreatePurpose || fixture.Capability != DuckDBEnumCreateCapability {
		t.Fatal("invalid named enum fixture", err)
	}
	raw := `{"type":"structure.preview","requestId":"preview","sessionId":"owner","queryId":"q","structure":{"baselineId":"base","draft":` + string(fixture.Draft) + "}}"
	cmd, err := ParseCommand([]byte(raw))
	if err != nil || cmd.Structure == nil || !cmd.Structure.ValidDuckDBEnumCreate(cmd.Type) || cmd.Structure.ValidDuckDBCreate(cmd.Type) ||
		cmd.Structure.ValidDuckDBSequenceCreate(cmd.Type) || cmd.Structure.Draft.ValidateForEngine("postgresql") == nil || cmd.Structure.Draft.ValidateForEngine("duckdb") != nil {
		t.Fatal("enum create owner mismatch", err)
	}
	for _, pair := range [][2]string{
		{`"ticket_state"`, `"main.ticket_state"`}, {`"ticket_state"`, `"a'); SELECT 1; --"`},
		{`"ticket_state"`, `"ticket_state","sql":"SELECT 1"`},
		{`"state"`, `"ID"`}, {`"ready"`, `null`}, {`"ready"`, `"O'Brien"`},
		{`"ready"`, `"\u0000"`}, {`"ready"`, `"` + strings.Repeat("a", 513) + `"`},
		{`"ready"`, `"é"`}, {`"authoringVersion": 2`, `"authoringVersion": 4`},
		{`"duckDBEnum":`, `"duckDBSequence":{"name":"first","column":"id"},"duckDBEnum":`},
	} {
		invalid := strings.Replace(raw, pair[0], pair[1], 1)
		if invalid == raw {
			t.Fatal("missing mutation")
		}
		if c, err := ParseCommand([]byte(invalid)); err == nil && c.Structure.ValidDuckDBEnumCreate(c.Type) {
			t.Fatal("invalid enum intent reached preview")
		}
	}
	request := tableedit.DuckDBInspection{PlanID: "plan", ExecutionID: "execution", Device: "1", Inode: "2", Tables: []string{"tickets"}, DuckDBEnum: cmd.Structure.Draft.DuckDBEnum}
	if !request.Valid() {
		t.Fatal("missing dedicated inspection")
	}
	request.IncludeMetadata = true
	if request.Valid() {
		t.Fatal("unexpected metadata scope")
	}
	request.IncludeMetadata = false
	request.Sequence = &tableedit.DuckDBSequence{Name: "ticket_id", Column: "id"}
	if request.Valid() {
		t.Fatal("mixed pair inspection")
	}
}
