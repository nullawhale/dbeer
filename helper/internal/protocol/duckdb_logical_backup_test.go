package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDuckDBLogicalBackupWire(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-logical-backup-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int
		Command json.RawMessage
		Success map[string]any
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 {
		t.Fatal("invalid logical backup wire fixture")
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || command.Type != "duckdb.logicalBackup" || command.DuckDBLogicalBackup == nil ||
		command.DuckDBBackup != nil || command.DuckDBLogicalBackup.Path != "/synthetic/new logical backup" {
		t.Fatalf("unexpected frame admission: %v", err)
	}
	response := Response{Type: "duckdb.logicalBackup.result", RequestID: command.RequestID, SessionID: command.SessionID,
		QueryID: command.QueryID, Connected: true, TransactionStatus: "idle"}
	serialized, err := json.Marshal(response)
	var actual map[string]any
	if err != nil || json.Unmarshal(serialized, &actual) != nil || !reflect.DeepEqual(actual, fixture.Success) {
		t.Fatal("logical result changed its correlated idle connection shape")
	}
	response.OutcomeUnknown = true
	if _, err := json.Marshal(response); err == nil {
		t.Fatal("uncertain publication could masquerade as success")
	}
	for _, replacement := range []string{`"/"`, `"./relative"`, `"/synthetic/../other"`, `"/synthetic/\uD800"`, `"/synthetic/\u0000"`} {
		raw := strings.Replace(string(fixture.Command), `"/synthetic/new logical backup"`, replacement, 1)
		if _, err := ParseCommand([]byte(raw)); err == nil {
			t.Fatal("invalid logical publication path admitted")
		}
	}
	for _, raw := range []string{
		strings.Replace(string(fixture.Command), `"duckdbLogicalBackup"`, `"duckdbBackup"`, 1),
		strings.Replace(string(fixture.Command), `{"path":`, `{"sql":"DROP TABLE users","path":`, 1),
		strings.Replace(string(fixture.Command), `"duckdb.logicalBackup"`, `"duckdb.logicalImport"`, 1),
	} {
		if _, err := ParseCommand([]byte(raw)); err == nil {
			t.Fatal("unsupported logical artifact or operation fields admitted")
		}
	}
}
