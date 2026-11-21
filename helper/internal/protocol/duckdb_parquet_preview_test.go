package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDuckDBParquetPreviewWorkerWire(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-selected-parquet-preview-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int
		Command json.RawMessage
		Success json.RawMessage
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 {
		t.Fatal("invalid selected Parquet worker fixture")
	}
	request, err := ParseDuckDBParquetPreviewWorkerRequest(fixture.Command)
	if err != nil || request.Type != DuckDBParquetPreviewCommand || request.RequestID != "parquet-preview-1" || request.Preview.FileIdentity.Inode != "42" {
		t.Fatalf("invalid typed selected Parquet request: %v", err)
	}
	if _, err := ParseCommand(fixture.Command); err == nil {
		t.Fatal("ordinary session protocol accepted a worker operation")
	}
	for _, mutated := range []string{
		strings.Replace(string(fixture.Command), `"path":`, `"Path":`, 1),
		strings.Replace(string(fixture.Command), `"path":`, `"sql":"SELECT 1","path":`, 1),
		strings.Replace(string(fixture.Command), `"device":`, `"device|inode":"unused","device":`, 1),
		strings.Replace(string(fixture.Command), `"inode": "42"`, `"inode": "0042"`, 1),
		strings.Replace(string(fixture.Command), `"inode": "42"`, `"inode": "42","inode":"42"`, 1),
		strings.Replace(string(fixture.Command), `"protocolVersion": 6`, `"protocolVersion": 5`, 1),
		strings.Replace(string(fixture.Command), `"/synthetic/selected notes.parquet"`, `"/synthetic/\uD800.parquet"`, 1),
	} {
		if _, err := ParseDuckDBParquetPreviewWorkerRequest([]byte(mutated)); err == nil {
			t.Fatal("unsupported typed worker frame admitted")
		}
	}
	var result DuckDBParquetPreviewResult
	if err := json.Unmarshal(fixture.Success, &result); err != nil || !result.Valid() {
		t.Fatalf("invalid exact Parquet preview shape: %v", err)
	}
	response := Response{Type: DuckDBParquetPreviewTerminal, RequestID: request.RequestID, DuckDBParquetPreview: &result}
	encoded, err := json.Marshal(response)
	var expected, actual map[string]any
	if err != nil || json.Unmarshal(encoded, &actual) != nil || json.Unmarshal(fixture.Success, &expected) != nil || !reflect.DeepEqual(expected, actual) {
		t.Fatal("preview terminal diverged from its exact wire contract")
	}
	response.SessionID = "ordinary-session"
	if _, err := json.Marshal(response); err == nil {
		t.Fatal("worker terminal could masquerade as an ordinary session")
	}
	response.SessionID = ""
	result.HasMore = true
	if _, err := json.Marshal(response); err == nil {
		t.Fatal("worker asserted a truncated preview without a full prefix")
	}
	result.HasMore = false
	result.NativeValues[0][1].NativeType = "BIGINT"
	if _, err := json.Marshal(response); err == nil {
		t.Fatal("wrong native value type passed the preview result boundary")
	}
}
