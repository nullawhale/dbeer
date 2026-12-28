package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReconstructionChecksWire(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reconstruction-checks-v1.json")
	var f struct {
		Version    int
		Capability string
		Baseline   tableedit.Baseline
		Preview    json.RawMessage
		Checks     []tableedit.ValidationCheck
	}
	if err != nil || json.Unmarshal(raw, &f) != nil || f.Capability != DuckDBReconstructionChecksCapability || f.Version != 1 {
		t.Fatal("invalid fixture")
	}
	command, err := ParseCommand(f.Preview)
	if err != nil || !command.Structure.ValidDuckDBReconstruction(command.Type) || !command.Structure.DuckDBReconstructionChecks ||
		command.Structure.ValidDuckDBCreate(command.Type) || command.Structure.ValidDuckDBColumnAppend(command.Type) {
		t.Fatal("wrong preview scope", err)
	}
	// These private fields never travel from the client.
	f.Baseline.DuckDBReconstruction = true
	f.Baseline.Scope = tableedit.Fingerprint("test validation owner")
	f.Baseline.NativeTargetID = f.Baseline.DuckDBReconstructionTableIdentity
	if !reflect.DeepEqual(tableedit.DuckDBReconstructionChecks(f.Baseline, *command.Structure.Draft), f.Checks) {
		t.Fatal("review text did not match the typed intent")
	}
	key := []byte("\"duckDBReconstructionChecks\": true")
	for _, value := range []string{"false", "null", "\"true\"", "true,\"duckDBReconstructionChecks\":true", "true,\"observeDuckDBARTContent\":true"} {
		changed := bytes.Replace(f.Preview, key, []byte("\"duckDBReconstructionChecks\":"+value), 1)
		if _, err := ParseCommand(changed); err == nil || bytes.Equal(changed, f.Preview) {
			t.Error("invalid opt-in marker accepted")
		}
	}
}
