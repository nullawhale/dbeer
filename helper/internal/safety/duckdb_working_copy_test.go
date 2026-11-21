package safety

import "testing"

func TestDuckDBWorkingCopyDMLLexicalScope(t *testing.T) {
	for _, test := range []struct{ sql, want string }{
		{"/* ordinary */ INSERT INTO t VALUES ('WITH?;') ; -- tail", "insert"},
		{`UPDATE "with" SET value = 'COPY';`, "update"},
		{"DELETE FROM t WHERE id=2", "delete"},
		{"SELECT 1", ""},
		{"INSERT OR REPLACE INTO t VALUES (1)", ""},
		{"DELETE t WHERE id=2", ""},
		{"WITH x AS (SELECT 1) DELETE FROM t", ""},
		{"UPDATE t SET v=(WITH x AS (SELECT 1) SELECT * FROM x)", ""},
		{"EXPLAIN DELETE FROM t", ""},
		{"UPDATE t SET v=? WHERE id=1", ""},
		{"UPDATE t SET v=$1", ""},
		{"DELETE FROM t WHERE id=:selected", ""},
		{"UPDATE t SET v=1; DELETE FROM t", ""},
		{"INSERT INTO t SELECT * FROM query('SELECT 1')", ""},
		{`INSERT INTO t SELECT * FROM system.main."QuErY"('SELECT 1')`, ""},
		{"", ""},
	} {
		statement, kind, ok := DuckDBWorkingCopyDML(test.sql)
		if kind != test.want || ok != (test.want != "") ||
			ok && (statement.Kind != Read || statement.Start < 0 || statement.End > len(test.sql) || statement.Start >= statement.End) {
			t.Errorf("unexpected working-copy shape for %q: %s %t", test.sql, kind, ok)
		}
		if _, ok := ClassifyExplainTarget("duckdb", test.sql); test.want != "" && ok {
			t.Fatal("scoped DML leaked into the ordinary read-only Explain classifier")
		}
	}
}
