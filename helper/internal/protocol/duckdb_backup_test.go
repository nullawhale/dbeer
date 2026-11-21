package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDuckDBPhysicalBackupWire(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-file-backup-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	c, err := ParseCommand(fixture["request"])
	if err != nil || c.DuckDBBackup == nil || c.DuckDBBackup.Path != "/synthetic/selected backup.duckdb" ||
		c.Type != "duckdb.backup" || c.SessionID != "owner" || c.QueryID != "work" {
		t.Fatal("closed physical backup request changed", err)
	}
	reply := Response{Type: "duckdb.backup.result", RequestID: c.RequestID, SessionID: c.SessionID,
		QueryID: c.QueryID, Connected: true, TransactionStatus: "idle"}
	encoded, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	var expected, actual map[string]any
	if json.Unmarshal(fixture["success"], &expected) != nil || json.Unmarshal(encoded, &actual) != nil ||
		!reflect.DeepEqual(expected, actual) {
		t.Fatalf("file backup success shape changed: %s", encoded)
	}
	for _, incomplete := range []Response{
		{Type: reply.Type, RequestID: c.RequestID, Connected: true, TransactionStatus: "idle"},
		{Type: reply.Type, RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID, Connected: true, TransactionStatus: "failed"},
		{Type: reply.Type, RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID, Connected: true, TransactionStatus: "idle", OutcomeUnknown: true},
	} {
		if _, err := json.Marshal(incomplete); err == nil {
			t.Fatal("an invalid successful publication receipt was encoded")
		}
	}

	canonical := string(fixture["request"])
	for _, bad := range []string{
		strings.Replace(canonical, `"work"`, `""`, 1),
		strings.Replace(canonical, `"/synthetic/selected backup.duckdb"`, `"relative.duckdb"`, 1),
		strings.Replace(canonical, `"/synthetic/selected backup.duckdb"`, `"/synthetic/../backup.duckdb"`, 1),
		strings.Replace(canonical, `"/synthetic/selected backup.duckdb"`, `"/synthetic/ba\u0000ckup.duckdb"`, 1),
		strings.Replace(canonical, `"/synthetic/selected backup.duckdb"`, `"/synthetic/ba\uD800ckup.duckdb"`, 1),
		strings.Replace(canonical, `"path":`, `"overwrite":false,"path":`, 1),
		strings.Replace(canonical, `"path":`, `"source":"/synthetic/unowned.duckdb","path":`, 1),
		strings.Replace(canonical, `"queryId":`, `"sql":"SELECT 1","queryId":`, 1),
		strings.Replace(canonical, `"queryId":`, `"stream":false,"queryId":`, 1),
		strings.Replace(canonical, `"path":`, `"path":"/synthetic/duplicate.duckdb","path":`, 1),
	} {
		if _, err := ParseCommand([]byte(bad)); err == nil {
			t.Fatal("DuckDB physical backup accepted an incompatible request shape")
		}
	}
	if (OperationRequest{Type: "duckdb.backup"}).Valid() {
		t.Fatal("a file backup became a generic assessable operation")
	}
}
