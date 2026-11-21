package duckdb

import (
	"strings"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBExplainPreparedExactSQLAndReadOnlyTarget(t *testing.T) {
	const selectSQL = "-- read this exact query\nWITH q AS NOT MATERIALIZED (SELECT 1::BIGINT AS id)\nSELECT id FROM q;"
	support := adapter.ExplainSupport("duckdb", "v2.0.0")
	for _, mode := range []string{"plan", "analyze"} {
		request := protocol.ExplainRequest{SQL: selectSQL, Mode: mode}
		prepared, err := adapter.PrepareExplain(support, request)
		wrapper := "EXPLAIN (FORMAT JSON)\n"
		if mode == "analyze" {
			wrapper = "EXPLAIN (ANALYZE, FORMAT JSON)\n"
		}
		if err != nil || prepared.Prefix != wrapper || prepared.Preview.SQL != wrapper+selectSQL ||
			prepared.Preview.Support.Engine != "duckdb" || prepared.Preview.Format != "json" || prepared.Preview.DML != nil {
			t.Fatalf("exact approved %s wrapper not proved: %v", mode, err)
		}
		for _, invalid := range []string{
			"EXPLAIN SELECT 1", "SELECT 1; SELECT 2", "VALUES (1)", "WITH q AS (SELECT 1) VALUES (2)",
			"WITH q AS (SELECT 1) INSERT INTO t SELECT * FROM q", "INSERT INTO t VALUES (1)",
			"SELECT 1 INTO t", "SELECT * FROM read_csv_auto('/synthetic/private.csv')",
			"SELECT * FROM '/synthetic/private.csv'", "COPY (SELECT 1) TO '/synthetic/destination.csv'",
			"SELECT nextval('s')", "SELECT ? AS x",
		} {
			if _, err := adapter.PrepareExplain(support, protocol.ExplainRequest{SQL: invalid, Mode: mode}); err == nil {
				t.Fatalf("unsupported %s target admitted: %s", mode, invalid)
			}
		}
	}
	if adapter.ExplainSupport("duckdb", "v2.0.1").Valid() {
		t.Fatal("unverified native library inherited this result shape")
	}
}

func TestDuckDBExplainExactNumbersDoNotClaimInclusiveNodeTime(t *testing.T) {
	const raw = `{"query":{"total_time":0.125,"cpu_time":1.234e-8,"total_rows_scanned":18446744073709551615},"io":{"total_bytes_read":65536},"operator":[{"type":"PROJECTION","timing":4.1e-8,"intermediate_rows":2,"extra_info":{"Estimated Cardinality":"3","Projections":["a,b","c"]},"children":[{"type":"TABLE_SCAN","timing":0E-7,"intermediate_rows":0}]}]}`
	nodes, roots, metrics, err := normalizeExplainJSON(t.Context(), raw, "analyze")
	if err != nil || len(nodes) != 2 || len(roots) != 1 {
		t.Fatalf("native JSON failed normalization: %v", err)
	}
	values := map[string]string{
		"queryElapsedTime": "0.125e3", "queryOperatorTime": "1.234e-5",
		"rowsScanned": "18446744073709551615", "bytesRead": "65536",
	}
	for key, want := range values {
		if metric := metrics[key]; metric.Value == nil || *metric.Value != want || metric.Basis != "total" {
			t.Fatalf("exact numeric scope lost for %s", key)
		}
	}
	first := nodes[0]
	activation := first.Metrics["operatorTime"]
	if activation.Value == nil || *activation.Value != "4.1e-5" || activation.Unit != "ms" ||
		activation.Basis != "total" || first.Metrics["totalTime"].Value != nil || first.AdvancedMetrics != nil ||
		first.Details["Projections"] != `["a,b","c"]` || first.Execution != "executed" || nodes[1].Execution != "unknown" {
		t.Fatal("DuckDB operator timing, details or evidence were misrepresented")
	}
	estimated, _, _, err := normalizeExplainJSON(t.Context(), `[{"name":"SEQ_SCAN","extra_info":{"Estimated Cardinality":"20"},"children":[]}]`, "plan")
	if err != nil || len(estimated) != 1 || estimated[0].Execution != "estimated" || estimated[0].Metrics["operatorTime"].Value != nil {
		t.Fatal("the estimate acquired runtime measurements")
	}
}

func TestDuckDBExplainShapeRefusesFalseMetrics(t *testing.T) {
	for _, raw := range []string{
		`{"operator":[{"type":"TABLE_SCAN","type":"INSERT","timing":1}]}`,
		`{"operator":[{"type":"TABLE_SCAN","timing":"0.001"}]}`,
		`{"operator":[{"type":"TABLE_SCAN","intermediate_rows":1.5}]}`,
		`{"operator":[{"type":"TABLE_SCAN","timing":-1}]}`,
		`{"operator":[{"name":"TABLE_SCAN","timing":1}]}`,
		`{"operator":[]}`, `[{"name":"SEQ_SCAN","children":[],"extra_info":{}}]`,
		strings.Repeat(`{"operator":`, protocol.MaxExplainDepth) + `[]` + strings.Repeat("}", protocol.MaxExplainDepth),
	} {
		if _, _, _, err := normalizeExplainJSON(t.Context(), raw, "analyze"); err == nil {
			t.Fatal("misleading native shape admitted")
		}
	}
}
