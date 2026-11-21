package mariadb

import (
	"context"
	"errors"
	"testing"

	"dbeer/helper/internal/protocol"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBExplainRejectsLeadingCTEWritesBeforeDispatchLive(t *testing.T) {
	s := dataIntegrationSession(t)
	dataRun(t, s, "CREATE TEMPORARY TABLE leading_cte_probe (id INT PRIMARY KEY,n INT NOT NULL) ENGINE=InnoDB")
	dataRun(t, s, "INSERT INTO leading_cte_probe VALUES(1,10)")
	statements := []string{
		"WITH seed AS (SELECT 1 AS id) UPDATE leading_cte_probe SET n=n+1 WHERE id IN (SELECT id FROM seed)",
		"WITH seed AS (SELECT 1 AS id) DELETE FROM leading_cte_probe WHERE id IN (SELECT id FROM seed)",
	}
	for _, sql := range statements {
		for _, mode := range []string{"plan", "analyze"} {
			request := nativeExplainRequest(s, sql, mode, true)
			var prefix = "EXPLAIN FORMAT=JSON "
			if mode == "analyze" {
				prefix = "ANALYZE FORMAT=JSON "
			}
			nativeResult, err := s.work.client.Execute(prefix + sql)
			if nativeResult != nil {
				nativeResult.Close()
			}
			var rejected *wire.MyError
			if !errors.As(err, &rejected) || rejected.Code != 1064 || rejected.State != "42000" {
				t.Fatal("native leading-WITH write syntax changed on a supported MariaDB release")
			}
			if _, err := s.PrepareExplain(request); err == nil {
				t.Fatal("a native-unsupported leading-WITH write reached normal review")
			}
			out := s.ExecuteExplain(context.Background(), protocol.Command{
				Type: "explain.run", Explain: &request, PreparedExplainSQL: prefix + sql,
			})
			if out.Type != "error" || !out.SQLNotExecuted || out.OutcomeUnknown || !out.Connected {
				t.Fatal("a native-unsupported leading-WITH write reached DML dispatch")
			}
		}
	}
	sql := "UPDATE leading_cte_probe SET n=n+1 WHERE id IN (WITH seed AS (SELECT 1 AS id) SELECT id FROM seed)"
	plan := runMariaDBExplainWithNativeEvidence(t, s, nativeExplainRequest(s, sql, "plan", true))
	if plan.Explain.DML == nil || plan.Explain.DML.Execution != "estimated" ||
		*dataRun(t, s, "SELECT n FROM leading_cte_probe").Rows[0][0] != "10" {
		t.Fatal("estimated UPDATE with a nested read CTE changed its target")
	}
	dataRun(t, s, "BEGIN")
	measured := runMariaDBExplainWithNativeEvidence(t, s, nativeExplainRequest(s, sql, "analyze", true))
	if measured.Explain.DML == nil || measured.Explain.DML.Persistence != "transactionPending" ||
		*dataRun(t, s, "SELECT n FROM leading_cte_probe").Rows[0][0] != "11" {
		t.Fatal("the supported nested read CTE lost native UPDATE execution")
	}
	dataRun(t, s, "ROLLBACK")
	if *dataRun(t, s, "SELECT n FROM leading_cte_probe").Rows[0][0] != "10" {
		t.Fatal("native Analyze did not retain the transaction boundary")
	}
	read := "WITH seed AS (SELECT 1 AS id) SELECT id FROM seed"
	_ = runMariaDBExplainWithNativeEvidence(t, s, nativeExplainRequest(s, read, "plan", false))
	_ = runMariaDBExplainWithNativeEvidence(t, s, nativeExplainRequest(s, read, "analyze", false))
}

// Some native subquery and INSERT plans retain raw JSON when the existing
// tree normalizer cannot represent the complete server plan.
func runMariaDBExplainWithNativeEvidence(t *testing.T, s *Session, request protocol.ExplainRequest) protocol.Response {
	t.Helper()
	prepared, err := s.PrepareExplain(request)
	if err != nil {
		t.Fatal("native Explain preparation failed")
	}
	out := s.ExecuteExplain(context.Background(), protocol.Command{Type: "explain.run", RequestID: "run", SessionID: "owner", QueryID: "query",
		Explain: &request, PreparedExplainSQL: prepared.Preview.SQL})
	if out.Type != "explain.result" || !out.SQLCompleted || out.Explain == nil || !out.Explain.Valid() || out.Explain.Raw == "" {
		t.Fatalf("native Explain did not retain valid evidence: %s/%s", out.Category, out.SQLState)
	}
	return out
}
