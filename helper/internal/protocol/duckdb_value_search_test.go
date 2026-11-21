package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBValueSearchSharedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-value-search-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Connect    json.RawMessage
		Browse     json.RawMessage
		Result     json.RawMessage
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBValueSearchCapability {
		t.Fatal("invalid DuckDB value search fixture")
	}
	command, err := ParseCommand(fixture.Connect)
	if err != nil || command.Connection == nil || command.Connection.SessionPurpose != DuckDBValueSearchPurpose ||
		command.Connection.Policy == nil || !command.Connection.Policy.ReadOnly {
		t.Fatal("search Connect did not retain its explicit read-only purpose")
	}
	connection := *command.Connection
	endpoint := TransferEndpoint{Connection: connection, Schema: "main", Table: "rows"}
	side := &SchemaSide{Connection: connection}
	if endpoint.ValidSource() || (SchemaComparisonRequest{Source: side, Target: side}).DuckDBScopeValid("schema.start") ||
		(SchemaComparisonRequest{Source: side}).DuckDBScopeValid("schema.bundle.start") {
		t.Fatal("search Connect escaped into another owner role")
	}
	for _, invalidate := range []func(*Connection){
		func(c *Connection) { c.Policy = nil },
		func(c *Connection) { c.Policy = &ExecutionPolicy{Environment: "unspecified", ReadOnly: false} },
		func(c *Connection) { c.DuckDBFileIdentity = &DuckDBAgentFileIdentity{Device: "1", Inode: "2"} },
		func(c *Connection) { c.DuckDB = &DuckDBSettings{Path: c.DuckDB.Path, ReviewedWrites: true} },
	} {
		invalid := connection
		invalidate(&invalid)
		if invalid.Valid() {
			t.Fatal("search Connect accepted an incompatible owner")
		}
	}
	create, _ := json.Marshal(Command{Type: "duckdb.create", RequestID: "create", Connection: &connection})
	if _, err := ParseCommand(create); err == nil {
		t.Fatal("search Connect escaped into database creation")
	}
	browse, err := ParseCommand(fixture.Browse)
	if err != nil || !browse.ValidDuckDBValueSearchCommand() {
		t.Fatal("typed DuckDB value search shape was refused")
	}
	var result Response
	if json.Unmarshal(fixture.Result, &result) != nil || result.Type != "query.result" || result.RowCount != 1 ||
		len(result.NativeValues) != 1 || len(result.NativeValues[0]) != 1 || result.NativeValues[0][0].Kind != "binary" {
		t.Fatal("typed DuckDB value search result drifted")
	}
}
