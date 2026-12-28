package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDuckDBScalarParametersAreTransientAndOwnerOnly(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-scalar-parameters-v1.json")
	var fixture struct {
		Version    int
		Capability string
		Connect    json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBScalarParametersCapability {
		t.Fatal("missing scalar parameter fixture")
	}
	c, err := ParseCommand(fixture.Connect)
	if err != nil || c.Connection == nil || !c.Connection.DuckDBScalarParameters {
		t.Fatal("normal read-only opt-in not recognized")
	}
	for _, invalid := range [][]byte{
		bytes.ReplaceAll(fixture.Connect, []byte(`"duckdbScalarParameters": true`), []byte(`"duckdbScalarParameters": false`)),
		bytes.ReplaceAll(fixture.Connect, []byte(`"duckdbScalarParameters": true`), []byte(`"duckdbScalarParameters": null`)),
		bytes.ReplaceAll(fixture.Connect, []byte(`"type": "connect"`), []byte(`"type": "duckdb.create"`)),
	} {
		if _, err := ParseCommand(invalid); err == nil {
			t.Fatal("invalid scalar negotiation admitted")
		}
	}
	for _, mutate := range []func(*Connection){
		func(s *Connection) { s.SessionPurpose = DuckDBValueSearchPurpose },
		func(s *Connection) { s.DuckDBLinkOwner = "another" },
		func(s *Connection) { s.DuckDBSearchMatchOpen = strings.Repeat("a", 64) },
		func(s *Connection) { s.Engine = "postgresql"; s.DuckDB = nil },
		func(s *Connection) {
			s.DuckDB = &DuckDBSettings{Path: s.DuckDB.Path, ReviewedWrites: true}
			s.Policy = &ExecutionPolicy{Environment: "development"}
		},
	} {
		settings := *c.Connection
		mutate(&settings)
		if settings.Valid() {
			t.Fatal("scalar negotiation escaped the original read-only owner")
		}
	}
}
