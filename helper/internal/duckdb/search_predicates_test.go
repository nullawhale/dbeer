//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBSearchPredicatesExactTypesAndIntervals(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-predicates-v1.json")
	var fixture struct {
		Samples          []struct{ Type, Input, Canonical, Rejected string }
		Prefix, Interval json.RawMessage
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || len(fixture.Samples) == 0 {
		t.Fatal("missing samples")
	}
	var ddl strings.Builder
	for i, sample := range fixture.Samples {
		if _, ok := protocol.DuckDBSearchOperand(sample.Type, sample.Canonical); !ok {
			t.Fatal("invalid fixture", i)
		}
		fmt.Fprintf(&ddl, "CREATE TABLE key_%d(id %s PRIMARY KEY, payload INTEGER); INSERT INTO key_%d VALUES ('%s',1);", i, sample.Type, i, sample.Canonical)
	}
	ddl.WriteString(`
	    CREATE TABLE amounts(id DECIMAL(38,9)); INSERT INTO amounts VALUES (-3.500000001),(-3.50),(1.25),(1.250000001),(NULL);
	    CREATE TABLE labels(id VARCHAR COLLATE NOCASE); INSERT INTO labels VALUES ('a_%'),('a_%z'),('A_%'),('a_&'),('a_'),('a__'),(NULL);
	    CREATE TABLE flags(id BOOLEAN); INSERT INTO flags VALUES (true),(false),(NULL);
	    CREATE TABLE numbers(id UHUGEINT); INSERT INTO numbers VALUES (0),(1),(2),(3),(4);
	    CREATE TABLE clocks(id TIME_NS); INSERT INTO clocks VALUES ('00:00:00.000000001'),('00:00:00.000000002'),('00:00:00.000000003');`)
	path := fixedFixture(t, ddl.String())
	target := connection(path)
	target.Policy = &protocol.ExecutionPolicy{ReadOnly: true, Environment: "unspecified"}
	search := target
	search.SessionPurpose = protocol.DuckDBValueSearchPurpose
	search.DuckDBSearchMatches, search.DuckDBSearchScalarMatches = true, true
	connect := func(setting protocol.Connection) *Session {
		s, err := Open(t.Context(), setting)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s.(*Session)
	}
	legacy := connect(search)
	search.DuckDBSearchPredicates = true
	extended := connect(search)
	browse := func(table, op, value string) protocol.Command {
		filter := protocol.CatalogFilter{Column: "id", Operator: op, Value: &value}
		if op == "isNull" {
			filter.Value = nil
		}
		return protocol.Command{Type: "catalog", ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{Kind: "browse", ObjectKind: "table", Schema: "main", Object: table, FilterExpression: &protocol.CatalogFilterExpression{Kind: "condition", Condition: &filter}}}
	}
	for i, sample := range fixture.Samples {
		c := browse(fmt.Sprintf("key_%d", i), "eq", sample.Input)
		if r := legacy.Catalog(t.Context(), c); r.Type != "error" || r.DuckDBSearchMatch != "" {
			t.Fatal("legacy scope widened")
		}
		r := extended.Catalog(t.Context(), c)
		if !r.ValidDuckDBSearchObservation() || *r.Rows[0][0] != sample.Canonical || r.DuckDBSearchMatch == "" {
			t.Fatalf("no exact receipt for %s at %d: %s (%d)", sample.Type, i, r.Category, r.RowCount)
		}
		reopen := target
		reopen.DuckDBSearchMatchOpen = r.DuckDBSearchMatch
		owner := connect(reopen)
		if row := owner.Catalog(t.Context(), c); row.Type != "query.result" || row.RowCount != 1 || len(row.Columns) != 2 || *row.Rows[0][0] != sample.Canonical {
			t.Fatal("failed to reopen", sample.Type)
		}
		owner.Close()
		c.Catalog.FilterExpression.Condition.Value = &sample.Rejected
		if invalid := extended.Catalog(t.Context(), c); invalid.Type != "error" || !invalid.SQLNotExecuted {
			t.Fatal("unsafe cast", sample.Type)
		}
	}
	for _, input := range []json.RawMessage{fixture.Prefix, fixture.Interval} {
		c, err := protocol.ParseCommand(input)
		if err != nil {
			t.Fatal(err)
		}
		if r := extended.Catalog(t.Context(), c); r.Type != "query.result" || r.RowCount != 2 || r.DuckDBSearchMatch != "" || len(r.Columns) != 1 {
			t.Fatal("wrong interval result", r.Category, r.RowCount)
		}
		if r := legacy.Catalog(t.Context(), c); r.Type != "error" {
			t.Fatal("legacy interval accepted")
		}
	}
	for _, test := range []struct{ table, lower, upper string }{{"numbers", "1", "2"}, {"clocks", "00:00:00.000000001", "00:00:00.000000002"}} {
		c := browse(test.table, "gte", test.lower)
		c.Catalog.FilterExpression = &protocol.CatalogFilterExpression{Kind: "and", Children: []protocol.CatalogFilterExpression{*c.Catalog.FilterExpression, *browse(test.table, "lte", test.upper).Catalog.FilterExpression}}
		if r := extended.Catalog(t.Context(), c); r.Type != "query.result" || r.RowCount != 2 || r.DuckDBSearchMatch != "" {
			t.Fatal("bad typed interval", test.table, r.Category, r.RowCount)
		}
	}
	if r := extended.Catalog(t.Context(), browse("flags", "isNull", "")); r.Type != "query.result" || r.RowCount != 1 || r.Rows[0][0] != nil || r.DuckDBSearchMatch != "" {
		t.Fatal("null was not preserved")
	}
}
