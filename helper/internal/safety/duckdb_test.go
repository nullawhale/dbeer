package safety

import "testing"

func TestDuckDBSingleReadAssessment(t *testing.T) {
	for _, sql := range []string{
		"--comment\nSELECT * FROM main.events; /* trailing */",
		`WITH r AS MATERIALIZED (SELECT * FROM range(3)) SELECT sum(range) FROM r`,
		`VALUES (1, NULL), (2, '');`,
		`SELECT 1234567890123.0001::DECIMAL(24,4), [1, NULL], {'item': true}, struct_pack(item := 2)`,
		`SELECT $value$literal; ATTACH$value$ AS text`,
		`SELECT '/synthetic/file.csv' AS file_name`,
		`SHOW ALL TABLES`,
		`SHOW TABLES`,
		`DESCRIBE "db"."main"."events"`,
	} {
		found := Classify("duckdb", sql)
		if len(found) != 1 || found[0].Kind != Read || found[0].End <= found[0].Start || found[0].End > len(sql) {
			t.Fatalf("read rejected: %q: %#v", sql, found)
		}
	}
	for _, sql := range []string{
		`SELECT 1; SELECT 2`, `SELECT 1;;`, `SELECT 1; ATTACH '/synthetic/other.duckdb'`,
		`WITH r AS (DELETE FROM demo RETURNING *) SELECT * FROM r`, `WITH r AS (SELECT 1) DELETE FROM demo`,
		`SELECT 1 INTO demo`, `SELECT nextval('counter')`, `SELECT custom_function()`,
		`BEGIN`, `COMMIT`, `ROLLBACK`, `CREATE TABLE x(i INTEGER)`, `ATTACH '/synthetic/other.duckdb'`,
		`COPY events TO '/synthetic/export.csv'`, `SELECT * FROM read_csv('/synthetic/file.csv')`,
		`SELECT * FROM '/synthetic/file.parquet'`, `SELECT * FROM events JOIN 'https://example.invalid/records.csv' ON true`,
		`SET enable_external_access = true`, `INSTALL httpfs`, `LOAD httpfs`, `PRAGMA enable_profiling`, `EXPLAIN SELECT 1`,
		`SELECT ?`, `SELECT $1`, `SELECT $named`, `SHOW SELECT 1`, `DESCRIBE 'file.parquet'`,
	} {
		found := Classify("duckdb", sql)
		if len(found) != 1 || found[0].Kind == Read {
			t.Fatalf("unsupported input admitted: %q: %#v", sql, found)
		}
	}
}
