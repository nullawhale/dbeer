//go:build cgo && darwin && arm64

package duckdb

import (
	"os"
	"reflect"
	"strconv"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBTuningBindsExactLatestEstimateAndNativeARTCatalog(t *testing.T) {
	const query = `SELECT id FROM main.sample WHERE lookup_key = 515`
	seed := func(index bool) string {
		t.Helper()
		statements := []string{`CREATE TABLE main.sample (id BIGINT PRIMARY KEY, lookup_key BIGINT NOT NULL)`,
			`INSERT INTO main.sample SELECT i, i * 5 FROM system.main.range(20000) t(i)`}
		if index {
			statements = append(statements, `CREATE INDEX reviewed_art ON main.sample USING ART (lookup_key)`)
		}
		return schemaFixture(t, statements...)
	}
	estimate := func(s *Session, sql, queryID string) (protocol.TuningInspectRequest, protocol.Response) {
		t.Helper()
		r := protocol.ExplainRequest{Mode: "plan", SQL: sql, Context: &protocol.ExplainContext{
			DocumentID: "query-tab", TargetDocumentID: "query-tab", SessionID: "owner", ProfileID: "profile",
			RangeLength: len(sql), TransactionStatus: "idle"}}
		prepared, err := s.PrepareExplain(r)
		if err != nil {
			t.Fatal(err)
		}
		out := s.ExecuteExplain(t.Context(), protocol.Command{Type: "explain.run", SessionID: "owner", RequestID: queryID,
			QueryID: queryID, Explain: &r, PreparedExplainSQL: prepared.Preview.SQL})
		if out.Type != "explain.result" || out.Explain == nil || !out.Explain.Complete || out.Explain.Status != "tree" {
			t.Fatal("normal native Estimate did not capture an owned tree", out.Type, out.Message)
		}
		return protocol.TuningInspectRequest{Version: 1, Source: r, Capture: *out.Explain, EstimateQueryID: queryID,
			Target: tableedit.Target{Schema: "main", Table: "sample"}}, out
	}
	inspect := func(s *Session, r protocol.TuningInspectRequest) protocol.Response {
		t.Helper()
		return s.InspectDuckDBTuning(t.Context(), protocol.Command{Type: "tuning.inspect", SessionID: "owner",
			RequestID: "inspect", QueryID: "inspect", TuningInspect: &r})
	}
	path := seed(false)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	control := open(t, path)
	indexed := open(t, seed(true))
	var observedRaw string
	for i, s := range []*Session{control, indexed} {
		request, plain := estimate(s, query, "estimate-"+strconv.Itoa(i))
		_, indexes, err := s.catalogQuery(t.Context(), `SELECT index_name, expressions, sql
			FROM system.main.duckdb_indexes() WHERE database_name = system.main.current_database() AND schema_name = 'main' AND table_name = 'sample'`)
		if err != nil || len(indexes) != i {
			t.Fatal("native explicit ART absence/presence not observed", err)
		}
		_, keys, err := s.catalogQuery(t.Context(), `SELECT constraint_type, constraint_text
			FROM system.main.duckdb_constraints() WHERE database_name = system.main.current_database() AND schema_name = 'main' AND table_name = 'sample'
			ORDER BY constraint_index`)
		if err != nil || len(keys) != 3 {
			t.Fatal("native PK/NOT NULL evidence not retained", err)
		}
		t.Logf("explicit ART count %d, indexes=%#v, keys=%#v", i, indexes, keys)
		out := inspect(s, request)
		advice := out.TuningInspection
		if out.Type != "tuning.inspect.result" || advice == nil || !advice.Valid() ||
			advice.EvidenceOrigin != "ownedEstimate" || len(advice.Indexes)+len(advice.Variants) != 0 {
			t.Fatal("native inspection did not retain exact current evidence", out.Type, out.Message)
		}
		if i == 0 {
			observedRaw = plain.Explain.Raw
			if advice.DuckDBART == nil || advice.DuckDBART.Column != "lookup_key" || advice.DuckDBART.EstimatedRows != "1" {
				t.Fatal("missing narrow native ART reason", advice)
			}
			forged := request
			forged.Capture.Raw += "\n"
			if refusal := inspect(s, forged); refusal.Type != "error" || refusal.Category != "conflict" {
				t.Fatal("rewritten client capture retained authority", refusal.Type, refusal.Category)
			}
			peer := open(t, path)
			if refusal := inspect(peer, request); refusal.Type != "error" || refusal.Category != "conflict" {
				t.Fatal("a separate native owner could reuse an exact Estimate", refusal.Type, refusal.Category)
			}
		} else if advice.DuckDBART != nil {
			t.Fatal("existing native ART did not suppress advice from the same plan shape", advice)
		} else if observedRaw == "" || plain.Explain.Nodes[0].Details["Type"] != "Sequential Scan" {
			t.Fatal("native ART counterexample no longer exercises sequential estimate")
		}
	}
	for i, sql := range []string{
		`SELECT lookup_key FROM main.sample WHERE lookup_key = 515`,
		`SELECT id FROM main.sample WHERE id = 515`,
		`SELECT id FROM main.sample WHERE lookup_key = -1`,
		`SELECT id, lookup_key FROM main.sample WHERE lookup_key = 515`,
		`SELECT id FROM main.sample WHERE lookup_key IN (515)`,
	} {
		request, estimate := estimate(control, sql, "variant-"+strconv.Itoa(i))
		if estimate.Explain == nil {
			t.Fatal("missing baseline evidence for variation", i)
		}
		out := inspect(control, request)
		switch i {
		case 0:
			if out.TuningInspection == nil || out.TuningInspection.DuckDBART == nil {
				t.Fatal("same projected/filter column lost exact advice", i)
			}
		case 1:
			if out.TuningInspection == nil || out.TuningInspection.DuckDBART != nil {
				t.Fatal("native PRIMARY lookup offered secondary advice", i)
			}
		default:
			if out.Type != "error" || out.Category != "conflict" {
				t.Fatal("unproved plan produced advice", i, out.Type, out.Category)
			}
		}
	}
	first, a := estimate(control, query, "repeat-a")
	second, b := estimate(control, query, "repeat-b")
	if a.Explain.Raw != b.Explain.Raw || !reflect.DeepEqual(a.Explain.Nodes, b.Explain.Nodes) {
		t.Fatal("exact repeat of known read-only SQL returned different native plan evidence")
	}
	if out := inspect(control, first); out.Type != "error" || out.Category != "conflict" {
		t.Fatal("stale byte-identical Estimate could be revived", out.Type, out.Category)
	}
	if out := inspect(control, second); out.TuningInspection == nil || out.TuningInspection.DuckDBART == nil {
		t.Fatal("latest Estimate lost authority", out.Type, out.Message)
	}
	mustRead(t, control, query)
	if after, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("read-only Estimate and inspection changed the database bytes", err)
	}
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if out := inspect(control, second); out.Type != "error" || out.Category != "conflict" || out.Connected {
		t.Fatal("moved database retained inspection authority", out.Type, out.Category, out.Connected)
	}
}
