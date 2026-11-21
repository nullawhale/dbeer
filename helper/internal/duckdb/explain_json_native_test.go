//go:build cgo && darwin && arm64

package duckdb

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBExplainNativePreparedJSONNormalizes(t *testing.T) {
	path := createFixture(t, "explain")
	session := open(t, path)
	const measured = "SELECT label, COUNT(*) FROM sample CROSS JOIN range(100) AS source(i) WHERE i < 55 GROUP BY label ORDER BY label"
	for _, example := range []struct {
		name string
		mode string
		sql  string
		want string
	}{
		{"estimate", "plan", measured, "tree"},
		{"measured", "analyze", measured, "tree"},
		{"native profile unavailable", "analyze", "SELECT count(*) FROM sample WHERE label = 'explain'", "rawOnly"},
	} {
		t.Run(example.name, func(t *testing.T) {
			request := protocol.ExplainRequest{SQL: example.sql, Mode: example.mode,
				Context: &protocol.ExplainContext{DocumentID: "document", TargetDocumentID: "document", ProfileID: "profile",
					SessionID: "owner", RangeLength: len(example.sql), TransactionStatus: "idle"}}
			prepared, err := session.PrepareExplain(request)
			if err != nil {
				t.Fatal(err)
			}
			command := protocol.Command{Type: "explain.run", RequestID: "fixture", SessionID: "owner", QueryID: "query",
				Explain: &request, PreparedExplainSQL: prepared.Preview.SQL}
			response := session.ExecuteExplain(t.Context(), command)
			if response.Type != "explain.result" || response.Explain == nil || response.Explain.Status != example.want ||
				!response.Explain.Valid() || !response.SQLCompleted || !response.Connected || response.TransactionStatus != "idle" {
				t.Fatalf("native Explain lost its original owner, completed response or shape: %s %s", response.Type, response.Message)
			}
			if example.want == "rawOnly" && (len(response.Explain.Nodes) != 0 || len(response.Explain.Metrics) != 0 ||
				!strings.Contains(response.Explain.Raw, `"error"`) ||
				!strings.Contains(response.Explain.Diagnostic, "without a native operator profile")) {
				t.Fatal("native profile absence lost its completed raw-only evidence")
			}
		})
	}
}

func TestDuckDBExplainUnmatchedPreparedWrapperAndDisplacedFileAreRefused(t *testing.T) {
	path := createFixture(t, "selected")
	session := open(t, path)
	const sql = "SELECT * FROM sample"
	request := protocol.ExplainRequest{SQL: sql, Mode: "plan", Context: &protocol.ExplainContext{
		DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile", SessionID: "owner",
		RangeLength: len(sql), TransactionStatus: "idle",
	}}
	prepared, err := session.PrepareExplain(request)
	if err != nil {
		t.Fatal(err)
	}
	command := protocol.Command{Type: "explain.run", RequestID: "fixture", SessionID: "owner", QueryID: "query",
		Explain: &request, PreparedExplainSQL: prepared.Preview.SQL + " "}
	if response := session.ExecuteExplain(t.Context(), command); response.Category != "policy" || !response.SQLNotExecuted {
		t.Fatal("different prepared SQL ran")
	}

	target := filepath.Join(filepath.Dir(path), "moved fixture.duckdb")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	command.PreparedExplainSQL = prepared.Preview.SQL
	response := session.ExecuteExplain(t.Context(), command)
	if response.Category != "conflict" || !response.SQLNotExecuted || response.Connected || session.conn.Ptr != nil {
		t.Fatal("the retired original path remained available through Explain")
	}
}

func TestDuckDBExplainDirectAdapterWithholdsManagedAndAgentOwners(t *testing.T) {
	for _, scope := range []string{"reviewed writes", "agent file witness"} {
		t.Run(scope, func(t *testing.T) {
			path := createFixture(t, "scoped")
			settings := connection(path)
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: scope != "reviewed writes"}
			if scope == "reviewed writes" {
				settings.DuckDB.ReviewedWrites = true
			} else {
				_, identity, err := inspectFile(path)
				if err != nil {
					t.Fatal(err)
				}
				settings.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{
					Device: strconv.FormatUint(uint64(uint32(identity.device)), 10), Inode: strconv.FormatUint(identity.inode, 10),
				}
			}
			physical, err := Open(t.Context(), settings)
			if err != nil {
				t.Fatal(err)
			}
			defer physical.Close()
			owner := physical.(*Session)
			const sql = "SELECT * FROM sample"
			request := protocol.ExplainRequest{SQL: sql, Mode: "analyze", Context: &protocol.ExplainContext{
				DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile", SessionID: "owner",
				RangeLength: len(sql), TransactionStatus: "idle",
			}}
			if owner.ExplainSupport().Valid() {
				t.Fatal("a scoped owner advertised Explain")
			}
			if _, err := owner.PrepareExplain(request); err == nil {
				t.Fatal("a scoped owner prepared Explain")
			}
			command := protocol.Command{Type: "explain.run", RequestID: "must-refuse", SessionID: "owner", QueryID: "scoped",
				Explain: &request, PreparedExplainSQL: "EXPLAIN (ANALYZE, FORMAT JSON)\n" + sql}
			if reply := owner.ExecuteExplain(t.Context(), command); reply.Type != "error" ||
				reply.Category != "capability" || !reply.SQLNotExecuted || !reply.Connected {
				t.Fatal("a scoped direct adapter accepted or lost its owner on Explain")
			}
			if reply := mustRead(t, owner, "SELECT label FROM sample"); *reply.Rows[0][0] != "scoped" {
				t.Fatal("the scoped read stopped working after the refusal")
			}
		})
	}
}
