//go:build cgo && darwin && arm64

package duckdb

import (
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBBoundEstimateDoesNotRunTheSelectedRows(t *testing.T) {
	session := open(t, createFixture(t, "parameter fixture"))
	const query = "SELECT CAST(:prefix || CAST(i AS VARCHAR) AS BIGINT) FROM range(3) AS source(i)"
	invalid := "invalid integer "
	for _, mode := range []string{"plan", "analyze"} {
		request := protocol.ExplainRequest{
			SQL: query, Mode: mode,
			Parameters: []protocol.QueryParameter{{Name: "prefix", Type: "text", Value: &invalid}},
			Context: &protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile",
				SessionID: "original", RangeLength: len(query), TransactionStatus: "idle"},
		}
		prepared, err := session.PrepareExplain(request)
		if err != nil {
			t.Fatal("the exact bound query did not prepare for review", err)
		}
		reply := session.ExecuteExplain(t.Context(), protocol.Command{Type: "explain.run", QueryID: "query",
			RequestID: "request", SessionID: "original", Explain: &request, Authorization: "synthetic-adapter-test",
			PreparedExplainSQL: prepared.Preview.SQL})
		if mode == "plan" {
			if reply.Type != "explain.result" || reply.Explain == nil || reply.Explain.Status != "tree" || !reply.SQLCompleted {
				t.Fatal("Estimate attempted the invalid per-row conversion", reply.Type, reply.Category)
			}
		} else if reply.Type != "error" || reply.SQLNotExecuted || reply.SQLCompleted || !reply.Connected {
			t.Fatal("Analyze did not reach the exact bound invalid conversion", reply.Type, reply.Category)
		}
	}
}
