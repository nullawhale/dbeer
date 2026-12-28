//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

const tuningFixtureDDL = `CREATE TABLE sample(id BIGINT,shard INTEGER,label VARCHAR,amount DECIMAL(38,9),
	payload BLOB,active BOOLEAN,lookup_key INTEGER,PRIMARY KEY(shard,id))`
const tuningFixtureData = `INSERT INTO sample SELECT i,i%10,'entry-'||i,i+0.125,encode('entry-'||i),i%2=1,i*5
	FROM system.main.range(20000) t(i)`

func tuningEstimateFixture(t *testing.T, s *Session, id, predicate string) protocol.TuningInspectRequest {
	t.Helper()
	sql := "SELECT id FROM main.sample WHERE " + predicate
	request := protocol.ExplainRequest{Mode: "plan", SQL: sql, Context: &protocol.ExplainContext{
		DocumentID: "source", TargetDocumentID: "source", SessionID: "owner", ProfileID: "profile", RangeLength: len(sql), TransactionStatus: "idle"}}
	prepared, err := s.PrepareExplain(request)
	if err != nil {
		t.Fatal("estimate rejected", err)
	}
	result := s.ExecuteExplain(t.Context(), protocol.Command{Type: "explain.run", SessionID: "owner", QueryID: id, RequestID: id, Explain: &request, PreparedExplainSQL: prepared.Preview.SQL})
	if result.Type != "explain.result" || result.Explain == nil || !result.Explain.Complete || result.Explain.Status != "tree" {
		t.Fatal("estimate missing", result.Type, result.Message)
	}
	return protocol.TuningInspectRequest{Version: 1, Source: request, Capture: *result.Explain, EstimateQueryID: id,
		Target: tableedit.Target{Schema: "main", Table: "sample"}}
}

func inspectTuningFixture(t *testing.T, s *Session, request protocol.TuningInspectRequest) protocol.Response {
	t.Helper()
	return s.InspectDuckDBTuning(t.Context(), protocol.Command{Type: "tuning.inspect", SessionID: "owner", RequestID: "inspect", QueryID: "inspect", TuningInspect: &request})
}

func TestDuckDBTuningTypedEqualityRequiresExactFilterAndSelectiveEstimate(t *testing.T) {
	path := schemaFixture(t, tuningFixtureDDL, tuningFixtureData, `CREATE INDEX by_shard ON sample(shard,active)`)
	s := open(t, path)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, example := range []struct{ predicate, column, evidence, reason string }{
		{"lookup_key=515", "lookup_key", "lookup_key INTEGER", "selective lookup"},
		{"label='entry-103'", "label", "label VARCHAR", "selective lookup"},
		{"amount=103.125000000", "amount", "amount DECIMAL(38,9)", "selective lookup"},
		{"payload='entry-103'::BLOB", "payload", "payload BLOB", "selective lookup"},
		{"label='entry-103' AND lookup_key=515", "", "label VARCHAR, lookup_key INTEGER", "multiple filters"},
		{"lookup_key=515 AND label='entry-103' AND amount=103.125000000", "", "lookup_key INTEGER, label VARCHAR, amount DECIMAL(38,9)", "multiple filters"},
		{"id=103 AND shard=3", "", "id BIGINT, shard INTEGER", "primary key"},
		{"active=true AND shard=3", "", "active BOOLEAN, shard INTEGER", "existing ART index"},
		{"id=103", "", "id BIGINT", "composite key"},
	} {
		request := tuningEstimateFixture(t, s, "typed-"+strconv.Itoa(i), example.predicate)
		out := inspectTuningFixture(t, s, request)
		if out.TuningInspection == nil || !out.TuningInspection.Valid() || len(out.TuningInspection.Indexes)+len(out.TuningInspection.Variants) != 0 {
			t.Fatal("missing bounded inspection for predicate", i, out.Type, out.Message)
		}
		summary := strings.Join(out.TuningInspection.Limitations, " ")
		if !strings.Contains(summary, example.evidence) || !strings.Contains(summary, example.reason) ||
			!strings.Contains(summary, "20000") || !strings.Contains(summary, "Checked one secondary index") ||
			strings.Contains(summary, "entry-103") || strings.Contains(summary, "515") {
			t.Fatal("missing explainable evidence or leaked predicate literal", i)
		}
		advice := out.TuningInspection.DuckDBART
		if example.column != "" && (advice == nil || advice.Column != example.column || advice.EstimatedRows != "1") || example.column == "" && advice != nil {
			t.Fatal("suggestion did not reflect the exact scan and index evidence", i)
		}
	}
	for i, filter := range []string{"lookup_key=515.0", "lookup_key='515'", "amount=103.125", "label IN ('entry-103')", "lookup_key=515 AND lookup_key=515"} {
		request := tuningEstimateFixture(t, s, "lossy-"+strconv.Itoa(i), filter)
		if refusal := inspectTuningFixture(t, s, request); refusal.Type != "error" || refusal.Category != "conflict" {
			t.Fatal("cast, altered literal or unproved predicate gained advice", i)
		}
	}
	request := tuningEstimateFixture(t, s, "typed-latest", "label='entry-103' AND lookup_key=515")
	changed := request
	changed.Source.SQL = "SELECT id FROM main.sample WHERE lookup_key=515 AND label='entry-103'"
	if refusal := inspectTuningFixture(t, s, changed); refusal.Type != "error" || refusal.Category != "conflict" {
		t.Fatal("reordered source gained the earlier Estimate")
	}
	s.tuningEstimate.metadata.fingerprint = tableedit.Fingerprint("outdated metadata")
	if refusal := inspectTuningFixture(t, s, request); refusal.Type != "error" || refusal.Category != "conflict" {
		t.Fatal("metadata mismatch did not retire the estimate")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("inspection modified original data", err)
	}
}

func TestDuckDBTuningSuppressesBroadOrUnprovedAccessPaths(t *testing.T) {
	for i, example := range []struct{ ddl, predicate, reason string }{
		{"CREATE INDEX existing ON sample(lookup_key)", "lookup_key=515", "existing ART index"},
		{"CREATE INDEX unrelated ON sample(amount)", "active=true", "BOOLEAN filter"},
		{"", "lookup_key=3", "1%"},
		{"CREATE INDEX expression_idx ON sample((lookup_key+1))", "lookup_key=515", ""},
	} {
		statements := []string{tuningFixtureDDL, tuningFixtureData}
		if example.ddl == "" {
			// Seed the actual distribution. An UPDATE of distinct values can
			// retain the old cardinality estimate until statistics refresh.
			statements[1] = strings.Replace(tuningFixtureData, "i*5", "i%10", 1)
		} else {
			statements = append(statements, example.ddl)
		}
		s := open(t, schemaFixture(t, statements...))
		request := tuningEstimateFixture(t, s, "broad-"+strconv.Itoa(i), example.predicate)
		out := inspectTuningFixture(t, s, request)
		if example.reason == "" {
			if out.Type != "error" || out.Category != "conflict" {
				t.Fatal("unproved native index inventory admitted")
			}
		} else if out.TuningInspection == nil || out.TuningInspection.DuckDBART != nil ||
			!strings.Contains(strings.Join(out.TuningInspection.Limitations, " "), example.reason) {
			t.Fatal("broad or previously covered scan gained a recommendation", i)
		}
		s.Close()
	}
}

func TestDuckDBTuningPredicateGrammarAndNativeLiterals(t *testing.T) {
	source := protocol.ExplainRequest{Mode: "plan", Context: &protocol.ExplainContext{TransactionStatus: "idle"}}
	for _, suffix := range []string{"a=1 AND", "a=1 OR b=2", "a=1 and a=2", "a=1; SELECT 1", "a='test' -- comment",
		"a=1 AND b=2;", "a='one AND two' AND b=false"} {
		source.SQL = "SELECT id FROM main.sample WHERE " + suffix
		q, ok := parseDuckDBTuningQuery(source)
		want := suffix == "a=1 AND b=2;" || suffix == "a='one AND two' AND b=false"
		if ok != want || ok && len(q.filters) != 2 {
			t.Fatal("unknown predicate admitted or literal split incorrectly")
		}
	}
	for _, tc := range []struct{ literal, nativeType string }{
		{"2147483648", "INTEGER"}, {"-0", "BIGINT"}, {"9223372036854775808", "BIGINT"},
		{"0.001", "DECIMAL(3,2)"}, {"12.00", "DECIMAL(3,2)"}, {"'abc'", "BLOB"}, {"true", "VARCHAR"},
	} {
		if (tuningPredicate{literal: tc.literal}).matchesType(tc.nativeType) {
			t.Fatal("lossy literal admitted", tc.nativeType)
		}
	}
}
