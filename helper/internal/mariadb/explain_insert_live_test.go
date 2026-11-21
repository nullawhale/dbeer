package mariadb

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBExplainInsertEstimationsAndTransactionalAnalyzeLive(t *testing.T) {
	s := dataIntegrationSession(t)
	dataRun(t, s, "CREATE TEMPORARY TABLE explain_insert_target (id BIGINT PRIMARY KEY, payload VARBINARY(8)) ENGINE=InnoDB")
	dataRun(t, s, "CREATE TEMPORARY TABLE explain_insert_source (id BIGINT PRIMARY KEY, payload VARBINARY(8)) ENGINE=InnoDB")
	dataRun(t, s, "INSERT INTO explain_insert_target VALUES (1,X'00FF')")
	dataRun(t, s, "INSERT INTO explain_insert_source VALUES (2,X''),(3,NULL)")
	value := func(s string) *string { return &s }
	cases := []struct {
		name, sql  string
		parameters []protocol.QueryParameter
		inserted   [][]*string
	}{
		{"values", "INSERT INTO explain_insert_target VALUES (:id, :payload)",
			[]protocol.QueryParameter{{Name: "id", Type: "integer", Value: value("9223372036854775807")},
				{Name: "payload", Type: "text", Value: value("A")}},
			[][]*string{{value("9223372036854775807"), value("41")}}},
		{"select", "INSERT INTO explain_insert_target SELECT id,payload FROM explain_insert_source WHERE id >= :floor",
			[]protocol.QueryParameter{{Name: "floor", Type: "integer", Value: value("2")}},
			[][]*string{{value("2"), value("")}, {value("3"), nil}}},
		{"select-with-cte", "INSERT INTO explain_insert_target WITH seed AS (SELECT id,payload FROM explain_insert_source) SELECT id,payload FROM seed",
			nil, [][]*string{{value("2"), value("")}, {value("3"), nil}}},
	}
	read := func(t *testing.T) [][]*string {
		t.Helper()
		return dataRun(t, s, "SELECT id,HEX(payload) FROM explain_insert_target ORDER BY id").Rows
	}
	before := [][]*string{{value("1"), value("00FF")}}
	for _, candidate := range cases {
		t.Run(candidate.name, func(t *testing.T) {
			estimate := nativeExplainRequest(s, candidate.sql, "plan", true)
			estimate.Parameters = candidate.parameters
			plan := runMariaDBExplainWithNativeEvidence(t, s, estimate)
			if plan.Explain.DML == nil || plan.Explain.DML.Execution != "estimated" || plan.Explain.DML.Target.Statement != "insert" ||
				plan.Explain.DML.TargetExecution != "notExecuted" || !reflect.DeepEqual(read(t), before) {
				t.Fatal("native estimated INSERT executed or mislabeled its target")
			}
			dataRun(t, s, "BEGIN")
			runtime := nativeExplainRequest(s, candidate.sql, "analyze", true)
			runtime.Parameters = candidate.parameters
			analyzed := runMariaDBExplainWithNativeEvidence(t, s, runtime)
			expected := append(append([][]*string(nil), before...), candidate.inserted...)
			if analyzed.Explain.DML == nil || analyzed.Explain.DML.Target.Statement != "insert" ||
				analyzed.Explain.DML.TargetExecution != "executed" || analyzed.Explain.DML.Persistence != "transactionPending" ||
				analyzed.Explain.DML.AffectedRowsUnavailableReason != "notReported" || s.TransactionStatus() != "transaction" || !reflect.DeepEqual(read(t), expected) {
				t.Fatal("native actual INSERT did not preserve typed values and the original transaction boundary")
			}
			dataRun(t, s, "ROLLBACK")
			if !reflect.DeepEqual(read(t), before) {
				t.Fatal("native INSERT Analyze committed the existing transaction")
			}
		})
	}
}

func TestMariaDBExplainInsertRejectsWritingCTESourceLive(t *testing.T) {
	s := dataIntegrationSession(t)
	dataRun(t, s, "CREATE TEMPORARY TABLE explain_cte_insert (id INT PRIMARY KEY) ENGINE=InnoDB")
	dataRun(t, s, "INSERT INTO explain_cte_insert VALUES(1)")
	statements := []string{
		"WITH source_rows AS (SELECT 2 AS id) INSERT INTO explain_cte_insert SELECT id FROM source_rows",
		"INSERT INTO explain_cte_insert WITH changed AS (DELETE FROM explain_cte_insert WHERE id = 1 RETURNING id) SELECT id FROM changed",
	}
	for _, sql := range statements {
		for _, test := range []struct{ prefix, mode string }{
			{"EXPLAIN FORMAT=JSON ", "plan"}, {"ANALYZE FORMAT=JSON ", "analyze"},
		} {
			native, err := s.work.client.Execute(test.prefix + sql)
			if native != nil {
				native.Close()
			}
			var invalidSyntax *wire.MyError
			if !errors.As(err, &invalidSyntax) || invalidSyntax.Code != 1064 || invalidSyntax.State != "42000" {
				t.Fatal("expected native rejection of a data-changing INSERT source CTE")
			}
			request := nativeExplainRequest(s, sql, test.mode, true)
			if _, err := s.PrepareExplain(request); err == nil {
				t.Fatal("a data-changing INSERT source CTE reached normal review")
			}
			out := s.ExecuteExplain(context.Background(), protocol.Command{
				Type: "explain.run", Explain: &request, PreparedExplainSQL: test.prefix + sql,
			})
			if out.Type != "error" || !out.SQLNotExecuted || out.OutcomeUnknown ||
				*dataRun(t, s, "SELECT COUNT(*) FROM explain_cte_insert WHERE id=1").Rows[0][0] != "1" {
				t.Fatal("an unsupported INSERT source CTE reached dispatch")
			}
		}
	}
}
