package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDuckDBLogicalRestoreSharedContract(t *testing.T) {
	const fixturePath = "../../../protocol/fixtures/duckdb-logical-restore-v1.json"
	body, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Capability     string
		WorkerArgument string
		Commands       []json.RawMessage
		Replies        []json.RawMessage
	}
	if err := json.Unmarshal(body, &fixture); err != nil || fixture.Capability != DuckDBLogicalRestoreCapability ||
		fixture.WorkerArgument != "--duckdb-logical-restore-worker" || len(fixture.Commands) != 4 || len(fixture.Replies) != 5 {
		t.Fatal("invalid shared restore fixture")
	}
	for index, raw := range fixture.Commands {
		command, err := ParseCommand(raw)
		if err != nil {
			t.Fatalf("frame %d: %v", index, err)
		}
		if (index == 1 || index == 2) && (command.DuckDBLogicalRestore == nil || command.SessionID != "" ||
			command.QueryID != "" || command.Connection != nil || command.SQL != "") {
			t.Fatal("restore command acquired a SQL/session field")
		}
	}
	for _, raw := range fixture.Replies {
		var response Response
		var expected, observed map[string]any
		if err := json.Unmarshal(raw, &response); err != nil || json.Unmarshal(raw, &expected) != nil {
			t.Fatal("invalid fixture reply")
		}
		encoded, err := json.Marshal(response)
		if err != nil || json.Unmarshal(encoded, &observed) != nil || !reflect.DeepEqual(observed, expected) {
			t.Fatalf("fixture reply shape differs: %v", err)
		}
	}
}

func TestDuckDBLogicalRestoreRejectsGeneralFileAndSQLFrames(t *testing.T) {
	token := strings.Repeat("a", 64)
	review := "{\"type\":\"duckdb.logicalRestore.review\",\"requestId\":\"check\",\"duckdbLogicalRestore\":"
	apply := "{\"type\":\"duckdb.logicalRestore.apply\",\"requestId\":\"apply\",\"duckdbLogicalRestore\":"
	for _, frame := range []string{
		review + "{\"packagePath\":null}}",
		review + "{\"packagePath\":\"relative\"}}",
		review + "{\"packagePath\":\"/\"}}",
		review + "{\"packagePath\":\"/fixture/input\",\"sha256\":null}}",
		review + "{\"packagePath\":\"/fixture/input\",\"packagePath\":\"/fixture/other\"}}",
		review + "{\"packagePath\":\"/fixture/input\"},\"sql\":\"SELECT 1\"}",
		review + "{\"packagePath\":\"/fixture/input\"},\"queryId\":\"some-query\"}",
		apply + "{\"reviewId\":\"bad\",\"destinationPath\":\"/fixture/plain.duckdb\"}}",
		apply + "{\"reviewId\":\"" + token + "\",\"destinationPath\":\"/fixture/plain.duckdb.wal\"}}",
		apply + "{\"reviewId\":\"" + token + "\",\"destinationPath\":\"/fixture/plain.duckdb\",\"packagePath\":\"/fixture/other\"}}",
		apply + "{\"reviewId\":\"" + token + "\",\"destinationPath\":\"/fixture/plain.duckdb\"},\"sessionId\":\"other\"}",
	} {
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("accepted an unscoped file/SQL frame")
		}
	}
}
