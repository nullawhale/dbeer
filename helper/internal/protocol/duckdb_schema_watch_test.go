package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBSchemaWatchSharedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-schema-watch-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version     int
		Capability  string
		Connect     json.RawMessage
		Poll        json.RawMessage
		Observation SchemaObservation
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version ||
		fixture.Capability != DuckDBSchemaWatchCapability || !fixture.Observation.Valid() {
		t.Fatal("invalid DuckDB watch fixture")
	}
	command, err := ParseCommand(fixture.Connect)
	if err != nil || command.Connection == nil || command.Connection.Policy == nil || !command.Connection.Policy.ReadOnly ||
		command.Connection.DuckDBSchemaWatchSource == "" || command.Connection.DuckDBSchemaWatchIdentity != "" {
		t.Fatal("original source binding not retained on dedicated connection")
	}
	ordinary := *command.Connection
	ordinary.SessionPurpose = ""
	if ordinary.Valid() {
		t.Fatal("watch source leaked into an ordinary connection")
	}
	request, err := ParseCommand(fixture.Poll)
	if err != nil || !request.ValidDuckDBSchemaWatchPoll() {
		t.Fatal("selected DuckDB poll was refused")
	}
	if _, err := ParseCommand(bytes.Replace(fixture.Poll, []byte("café"), []byte(`\ud800`), 1)); err == nil {
		t.Fatal("invalid Unicode observation selector was accepted")
	}
}
