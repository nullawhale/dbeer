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

func TestDuckDBWorkingCopyInsertCTEAccountsForExactlyOneWrite(t *testing.T) {
	const body = "INSERT INTO main.witness VALUES (251, 'WITH SELECT INSERT ?') RETURNING *"
	const exact = "WITH changed AS (" + body + ") SELECT * FROM changed"
	for _, sample := range []string{
		exact,
		"/*bounded*/ WITH changed AS (INSERT INTO \"database\".\"main\".\"table\"(n,label) VALUES (1, 'a'), (2,'b') RETURNING *) SELECT * FROM CHANGED; -- done",
	} {
		statement, marker, ok := DuckDBWorkingCopyDML(sample)
		if !ok || marker != "insertCTE" || statement.Kind != Read || statement.Start < 0 || statement.End > len(sample) {
			t.Fatal("the exact one-write CTE was refused", marker, ok)
		}
		if _, allowed := ClassifyExplainTarget("duckdb", sample); allowed {
			t.Fatal("working-copy CTE acquired ordinary Explain authority")
		}
		if parts := Classify("duckdb", sample); len(parts) == 1 && parts[0].Kind == Read {
			t.Fatal("working-copy CTE acquired ordinary read execution authority")
		}
	}
	for _, rejected := range []string{
		"WITH changed AS (SELECT 1) SELECT * FROM changed",
		"WITH changed AS (" + body + ") SELECT * FROM another",
		"WITH changed AS (" + body + ") SELECT 1",
		"WITH changed AS (" + body + ") SELECT * FROM changed WHERE 1=0",
		"WITH changed AS (" + body + "), second AS (" + body + ") SELECT * FROM changed",
		"WITH input AS (SELECT 251), changed AS (" + body + ") SELECT * FROM changed",
		"WITH RECURSIVE changed AS (" + body + ") SELECT * FROM changed",
		"WITH changed AS MATERIALIZED (" + body + ") SELECT * FROM changed",
		"WITH changed AS (WITH nested AS (SELECT 1) " + body + ") SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item SELECT * FROM another RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item VALUES ((SELECT 1), 'x') RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item VALUES (query('SELECT 1'), 'x') RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item VALUES (system.main.\"query_table\"('item'), 'x') RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item VALUES (?, 'x') RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item VALUES ($1, 'x') RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO item VALUES (:n, 'x') RETURNING *) SELECT * FROM changed",
		"WITH changed AS (UPDATE item SET value='x' RETURNING *) SELECT * FROM changed",
		"WITH changed AS (DELETE FROM item RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO main.witness VALUES (251,'x') RETURNING label) SELECT * FROM changed",
		"WITH changed AS (" + body + ") SELECT * FROM changed JOIN extra ON TRUE",
		"WITH changed AS (INSERT INTO item VALUES (1), RETURNING *) SELECT * FROM changed",
		"WITH changed AS (INSERT INTO a.b.c RETURNING *) SELECT * FROM changed",
		exact + "; UPDATE item SET value=1",
	} {
		if _, marker, ok := DuckDBWorkingCopyDML(rejected); ok || marker != "" {
			t.Errorf("an outside-scope CTE acquired write admission: %q", rejected)
		}
	}
}

func TestDuckDBWorkingCopyMutationCTERequiresOneTargetAndPredicate(t *testing.T) {
	for _, test := range []struct{ body, marker string }{
		{"UPDATE main.witness SET v=42, w=abs(1) WHERE id=2", "updateCTE"},
		{"DELETE FROM \"source\".main.\"witness\" WHERE id IN (1, 2)", "deleteCTE"},
		{"UPDATE t SET v=1", ""},
		{"DELETE FROM t", ""},
		{"DELETE FROM t USING u WHERE t.id=u.id", ""},
		{"UPDATE t SET v=u.v FROM u WHERE t.id=u.id", ""},
		{"UPDATE t SET v=(SELECT a FROM u) WHERE id=2", ""},
		{"UPDATE t SET v=1 WHERE id IN (SELECT id FROM u)", ""},
		{"UPDATE t SET v=1 WHERE id=2; DELETE FROM t", ""},
		{"UPDATE t SET v=1 WHERE id=?", ""},
		{"UPDATE t SET v=1 WHERE id=:n", ""},
		{"UPDATE t SET v=1 WHERE id=$1", ""},
		{"UPDATE t SET v=1 WHERE id=query('SELECT 1')", ""},
		{"DELETE FROM t WHERE id=system.main.\"query_table\"('t')", ""},
		{"DELETE FROM t WHERE", ""},
		{"UPDATE t SET v=1, WHERE id=2", ""},
	} {
		sql := "WITH changed AS (" + test.body + " RETURNING *) SELECT * FROM changed"
		statement, kind, ok := DuckDBWorkingCopyDML(sql)
		if kind != test.marker || ok != (test.marker != "") || ok && (statement.Kind != Read || statement.End != len(sql)) {
			t.Fatalf("unexpected working-copy mutation admission for %q", test.body)
		}
		if _, ok := ClassifyExplainTarget("duckdb", sql); ok {
			t.Fatal("ordinary Explain acquired a writable CTE")
		}
		if parts := Classify("duckdb", sql); len(parts) == 1 && parts[0].Kind == Read {
			t.Fatal("ordinary read SQL acquired a writable CTE")
		}
	}
}
