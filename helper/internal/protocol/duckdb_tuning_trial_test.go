package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDuckDBTuningTrialContract(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-tuning-trial-v1.json")
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
		Reply      Response
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBTuningTrialCapability {
		t.Fatal("missing trial fixture", err)
	}
	command, err := ParseCommand(fixture.Command)
	r := command.TuningValidation
	result := fixture.Reply.TuningValidation
	if err != nil || r == nil || !r.Valid() || result == nil || !result.Valid() || result.DuckDBTrial == nil ||
		result.DuckDBTrial.Trial != *r.DuckDBTrial || result.DuckDBTrial.DraftDigest == "" || fixture.Reply.SessionID != command.SessionID {
		t.Fatal("private trial lost its typed proof", err)
	}
	if _, err := json.Marshal(fixture.Reply); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"column":"lower(lookup_key)"`, `"column":"lookup_key","expression":"lookup_key"`,
		`"column":null`, `"column":"id","column":"lookup_key"`, `"column":"lookup_key","unique":true`} {
		raw := strings.Replace(string(fixture.Command), `"column": "lookup_key"`, field, 1)
		if _, err := ParseCommand([]byte(raw)); err == nil {
			t.Fatal("unreviewed term admitted")
		}
	}
	changed := *r
	changed.Variant.SQL += " "
	if changed.Valid() {
		t.Fatal("replacement SQL admitted")
	}
	result.DuckDBTrial.After = "Sequential Scan"
	if result.Valid() {
		t.Fatal("draft issued without an observed index scan")
	}
	result.DuckDBTrial.After = "Index Scan"
	result.State = "observedDifferent"
	if result.Valid() {
		t.Fatal("draft issued for different results")
	}
}

func TestDuckDBTuningProposalARTLoadIsExplicit(t *testing.T) {
	request := `{"type":"structure.load","requestId":"check","sessionId":"managed","queryId":"fresh","structure":{"target":{"schema":"main","table":"sample","create":false},"observeDuckDBARTContent":true}}`
	command, err := ParseCommand([]byte(request))
	if err != nil || command.Structure == nil || !command.Structure.ObserveDuckDBARTContent ||
		!command.Structure.ValidDuckDBARTIndex(command.Type) || command.Structure.ValidDuckDBReconstruction(command.Type) ||
		command.Structure.ValidDuckDBTableActions(command.Type) {
		t.Fatal("missing explicit ART observation", err)
	}
	for _, bad := range []string{"null", "false", `true,"observeMariaDBVirtualExpression":true`} {
		if _, err := ParseCommand([]byte(strings.Replace(request, `":true}`, `":`+bad+`}`, 1))); err == nil {
			t.Fatal("ambiguous content request")
		}
	}
}
