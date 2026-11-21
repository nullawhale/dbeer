package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBLogicalRestoreModeNeverFallsBackToGeneralHelper(t *testing.T) {
	for _, args := range [][]string{{"--duckdb-logical-restore-worker-extra"},
		{"--duckdb-logical-restore-worker", "/synthetic/package"}, {"--mcp", "--duckdb-logical-restore-worker"},
		{parquetWorkerFlag, logicalRestoreWorkerFlag}, {logicalRestoreWorkerFlag, parquetWorkerFlag}} {
		var output bytes.Buffer
		if runCommand(args, strings.NewReader(""), &output, "", "", "") == nil || output.Len() != 0 {
			t.Fatal("malformed restore mode fell through")
		}
	}

	var request bytes.Buffer
	encoder := json.NewEncoder(&request)
	for _, command := range []any{
		protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version},
		protocol.Command{Type: protocol.DuckDBLogicalRestoreReviewType, RequestID: "review",
			DuckDBLogicalRestore: &protocol.DuckDBLogicalRestoreRequest{PackagePath: "/synthetic/logical package"}},
		protocol.DuckDBParquetPreviewWorkerRequest{Type: protocol.DuckDBParquetPreviewCommand, RequestID: "parquet", ProtocolVersion: protocol.Version,
			Preview: protocol.DuckDBParquetPreviewRequest{Path: "/synthetic/selected.parquet",
				FileIdentity: protocol.DuckDBAgentFileIdentity{Device: "1", Inode: "2"}}},
		protocol.Command{Type: "shutdown", RequestID: "shutdown"},
	} {
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	if err := runCommand(nil, &request, &output, "", "", ""); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var hello, refusal, parquetRefusal, shutdown protocol.Response
	if decoder.Decode(&hello) != nil || decoder.Decode(&refusal) != nil || decoder.Decode(&parquetRefusal) != nil ||
		decoder.Decode(&shutdown) != nil ||
		hello.Type != "hello.ack" || strings.Contains(strings.Join(hello.Capabilities, ","), protocol.DuckDBLogicalRestoreCapability) ||
		refusal.Type != "error" || refusal.Category != "capability" || refusal.RequestID != "review" ||
		refusal.OutcomeUnknown || parquetRefusal.Type != "error" || parquetRefusal.RequestID != "parquet" ||
		parquetRefusal.Category != "protocol" || parquetRefusal.OutcomeUnknown || shutdown.Type != "shutdown.ack" {
		t.Fatal("ordinary helper acquires standalone restore authority")
	}
}
