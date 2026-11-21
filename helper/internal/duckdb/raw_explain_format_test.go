//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBNativeReadOnlyExplainRawFormats(t *testing.T) {
	path := backupFixture(t, true)
	main, wal := snapshotBytes(t, path), snapshotBytes(t, path+backupWAL)
	owner := open(t, path)
	defer owner.Close()
	const sql = "SELECT id,sum(amount) OVER () FROM main.items WHERE id >= :minimum ORDER BY id"
	minimum := "1"
	for _, format := range []string{"text", "graphviz"} {
		for _, mode := range []string{"plan", "analyze"} {
			t.Run(format+"/"+mode, func(t *testing.T) {
				request := protocol.ExplainRequest{SQL: sql, Mode: mode, DuckDBFormat: format,
					Parameters: []protocol.QueryParameter{{Name: "minimum", Type: "integer", Value: &minimum}},
					Context: &protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile",
						SessionID: "owner", TransactionStatus: "idle", RangeLength: len(sql)}}
				prepared, err := owner.PrepareExplain(request)
				option := "FORMAT " + strings.ToUpper(format)
				if mode == "analyze" {
					option = "ANALYZE, " + option
				}
				if err != nil || prepared.Preview.Format != format ||
					!strings.HasPrefix(prepared.Preview.SQL, "EXPLAIN ("+option+")\n") ||
					!strings.Contains(prepared.Preview.SQL, "CAST($1 AS BIGINT)") || !proveRawReadOnly(owner.conn) {
					t.Fatal("exact native formatting or bound original read-only statement changed", err)
				}
				command := protocol.Command{Type: "explain.run", SessionID: "owner", QueryID: "raw",
					Explain: &request, Authorization: "assessed", PreparedExplainSQL: prepared.Preview.SQL}
				terminal := owner.ExecuteExplain(t.Context(), command)
				plan := terminal.Explain
				if terminal.Type != "explain.result" || plan == nil || !terminal.SQLCompleted || !terminal.Connected ||
					terminal.OutcomeUnknown || terminal.TransactionStatus != "idle" || plan.Format != format || plan.Mode != mode ||
					plan.Status != "rawOnly" || !plan.Complete || !plan.Valid() || plan.Raw == "" ||
					len(plan.Nodes)+len(plan.Roots)+len(plan.Metrics) != 0 {
					t.Fatalf("selected native raw format did not retain its typed receipt: %s %s", terminal.Category, terminal.Message)
				}
				first, _, _ := strings.Cut(strings.TrimSpace(plan.Raw), "\n")
				if format == "graphviz" && !strings.HasPrefix(first, "digraph") ||
					format == "text" && !strings.HasPrefix(first, "╭") {
					t.Fatal("native text did not match the explicit format", first)
				}
				t.Logf("bound %s/%s bytes=%d SHA256=%x first=%q", format, mode, len(plan.Raw), sha256.Sum256([]byte(plan.Raw)), first)
			})
		}
	}
	result := owner.Execute(t.Context(), protocol.Command{Type: "execute", SQL: "SELECT count(*) FROM items"})
	if result.Type != "query.result" || len(result.Rows) != 1 || result.Rows[0][0] == nil || *result.Rows[0][0] != "2" {
		t.Fatal("original read-only owner lost its WAL fixture rows")
	}
	owner.Close()
	if !bytes.Equal(main, snapshotBytes(t, path)) || !bytes.Equal(wal, snapshotBytes(t, path+backupWAL)) {
		t.Fatal("native formats changed the original file or WAL")
	}
}
