//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBExactBrowseSampleAndTypedConditions(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-predicates-v1.json")
	var fixture struct {
		Samples []struct{ Type, Input, Canonical, Rejected string }
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || len(fixture.Samples) < 10 {
		t.Fatal("missing paired type boundaries")
	}
	var sql strings.Builder
	for i, sample := range fixture.Samples {
		fmt.Fprintf(&sql, "CREATE TABLE rows_%d(id INTEGER PRIMARY KEY, v %s); INSERT INTO rows_%d VALUES (1,'%s'),(2,NULL);", i, sample.Type, i, sample.Canonical)
	}
	sql.WriteString(`CREATE TABLE outside_calendar(id INTEGER PRIMARY KEY, v DATE); INSERT INTO outside_calendar VALUES (1,'infinity');`)
	owner := open(t, fixedFixture(t, sql.String()))
	sampleCommand := func(table string) protocol.Command {
		return protocol.Command{Type: "catalog", SessionID: "owner", QueryID: "fresh", ResultValues: protocol.NativeResultValuesFormat,
			Catalog: &protocol.CatalogRequest{Kind: protocol.DuckDBFreshSampleCatalogKind, Schema: "main", Object: table, ObjectKind: "table",
				DuckDBProfileSample: &protocol.DuckDBProfileSampleRequest{SourceQueryID: "query", Column: "v", RowLimit: 200}}}
	}
	for i, sample := range fixture.Samples {
		table := fmt.Sprintf("rows_%d", i)
		request := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: table, ObjectKind: "table",
			Sort: []protocol.CatalogSort{{Column: "v", Direction: "desc"}}}
		exclude := duckBrowseOperand("v", "ne", sample.Input)
		request.FilterExpression = &protocol.CatalogFilterExpression{Kind: "or", Children: []protocol.CatalogFilterExpression{
			{Kind: "condition", Condition: &exclude}, {Kind: "condition", Condition: &protocol.CatalogFilter{Column: "v", Operator: "isNull"}},
		}}
		requireBrowseIDs(t, requestCatalog(t, owner, request), "2")
		sampled := owner.Catalog(t.Context(), sampleCommand(table))
		if sampled.Type != "query.result" || sampled.RowCount != 2 || sampled.Truncated || len(sampled.NativeValues) != 2 ||
			*sampled.NativeValues[0][0].Value != sample.Canonical || sampled.NativeValues[1][0].Kind != "null" {
			t.Fatalf("bad unfiltered native sample %s: %s", sample.Type, sampled.Category)
		}
		request.FilterExpression = nil
		request.Filters = []protocol.CatalogFilter{duckBrowseOperand("v", "eq", sample.Input)}
		requireBrowseIDs(t, requestCatalog(t, owner, request), "1")
		request.Filters[0].Value = &sample.Rejected
		if result := requestCatalog(t, owner, request); result.Type != "error" || !result.SQLNotExecuted {
			t.Fatal("inexact operand reached SQL", sample.Type)
		}
		request.Filters[0] = duckBrowseOperand("v", "gte", sample.Input)
		if sample.Type != "BOOLEAN" {
			requireBrowseIDs(t, requestCatalog(t, owner, request), "1")
		} else if requestCatalog(t, owner, request).Type != "error" {
			t.Fatal("ordered boolean comparison accepted")
		}
	}
	requestCatalog(t, owner, protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "outside_calendar", ObjectKind: "table"})
	if owner.Catalog(t.Context(), sampleCommand("outside_calendar")).Type != "error" {
		t.Fatal("unsupported calendar escaped into an exact sample")
	}
}

func TestDuckDBExactBrowseCursorOwnerAndTies(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-exact-browse-v1.json")
	var fixture struct {
		Version                      int
		Capability, CursorCapability string
		Command                      json.RawMessage
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || fixture.Version != 1 || fixture.Capability != protocol.DuckDBExactBrowseCapability ||
		fixture.CursorCapability != protocol.DuckDBBrowseCursorCapability {
		t.Fatal("invalid protocol pair")
	}
	c, err := protocol.ParseCommand(fixture.Command)
	if err != nil || c.Catalog == nil || !c.Catalog.Valid() || len(c.Catalog.Cursor) != 64 {
		t.Fatal("invalid continuation request")
	}
	path := fixedFixture(t, `CREATE TABLE exact_rows(id UBIGINT PRIMARY KEY, large_value UHUGEINT, stamp TIMESTAMP_NS, enabled BOOLEAN);
		INSERT INTO exact_rows SELECT i, CASE WHEN i%2=0 THEN '340282366920938463463374607431768211455'::UHUGEINT END,
		CASE WHEN i%3=0 THEN '2024-02-29 12:00:00.000000001'::TIMESTAMP_NS ELSE '2024-02-29 12:00:00.000000002'::TIMESTAMP_NS END,
		CASE WHEN i%3=0 THEN true WHEN i%3=1 THEN false END FROM system.main.range(405) t(i)`)
	owner, otherOwner := open(t, path), open(t, path)
	base := *c.Catalog
	base.Cursor = ""
	first := func() protocol.Response {
		command := c
		command.Catalog, command.QueryID = &base, "first"
		result := owner.Catalog(t.Context(), command)
		if result.RowCount != 200 || len(result.NextCursor) != 64 || result.SQL != "" {
			t.Fatal("missing opaque continuation", result.Type, result.Category)
		}
		return result
	}
	reject := func(session *Session, command protocol.Command) {
		r := session.Catalog(t.Context(), command)
		if r.Type != "error" || !r.SQLNotExecuted || r.NextCursor != "" {
			t.Fatal("unsafe or stale cursor accepted")
		}
	}
	reject(owner, c)
	c.Catalog.Cursor = first().NextCursor
	reject(otherOwner, c)
	changed := c
	changed.SessionID = "another"
	reject(owner, changed)
	changed = c
	other := *c.Catalog
	other.Sort = []protocol.CatalogSort{{Column: "stamp", Direction: "asc"}}
	changed.Catalog = &other
	other.Cursor = first().NextCursor
	reject(owner, changed)
	other.Sort, other.FilterExpression, other.Cursor = base.Sort, nil, first().NextCursor
	reject(owner, changed)
	cancelled, stop := context.WithCancel(t.Context())
	c.Catalog.Cursor = first().NextCursor
	stop()
	if r := owner.Catalog(cancelled, c); r.Type != "error" || r.Category != "cancelled" {
		t.Fatal("cancelled continuation executed")
	}
	reject(owner, c)
	page := first()
	c.Catalog.Cursor = page.NextCursor
	second := owner.Catalog(t.Context(), c)
	if second.RowCount != 200 || second.SQL != "" || second.NextCursor == "" || second.NextCursor == page.NextCursor {
		t.Fatal("bad second page", second.Type, second.Category, second.RowCount)
	}
	last := c
	next := *c.Catalog
	next.Cursor = second.NextCursor
	last.QueryID, last.Catalog = "last", &next
	end := owner.Catalog(t.Context(), last)
	if end.RowCount != 5 || end.NextCursor != "" {
		t.Fatal("bad third page")
	}
	reject(owner, c)
	base.Page = 1
	other = base
	if check := requestCatalog(t, owner, other); !reflect.DeepEqual(check.Rows, second.Rows) {
		t.Fatal("mixed NULL/date/128-bit order differs from PK tie-break")
	}
	base.Page = 0
	// Simulate a missing earlier row without mutating the read-only file.
	// An offset applied to this subset would incorrectly skip a row.
	_ = first()
	boundary := owner.loadedBrowse.next
	sql := "SELECT * FROM exact_rows WHERE id <> 2 AND " + boundary.predicate + " ORDER BY " + strings.Join(boundary.order, ", ") + " LIMIT 200"
	after := owner.collectRead(t.Context(), protocol.Command{ResultValues: protocol.NativeResultValuesFormat}, nil, func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
		return runRawSelect(t.Context(), owner.conn, sql, boundary.args, callbacks)
	})
	if !reflect.DeepEqual(after.Rows, second.Rows) {
		t.Fatal("omitting an earlier row moved the keyset boundary", after.Type, after.Category)
	}
}

func TestDuckDBExactBrowseCompositeCursorCollationsAndNulls(t *testing.T) {
	owner := open(t, fixedFixture(t, `CREATE TABLE mixed(label VARCHAR COLLATE NOCASE, seq DECIMAL(38,9),
        payload BLOB, marker UUID, active BOOLEAN, PRIMARY KEY(label,seq));
        INSERT INTO mixed SELECT CASE WHEN i%2=0 THEN 'A' ELSE 'a' END, (i//2)::DECIMAL(38,9),
        CASE WHEN i%3=0 THEN NULL WHEN i%3=1 THEN from_hex('ff00') ELSE from_hex('00') END,
        CASE WHEN i%5=0 THEN 'ffffffff-ffff-ffff-ffff-ffffffffffff'::UUID
        ELSE '018fb660-65b3-778e-a96b-dcdfcb72db01'::UUID END,
        CASE WHEN i%4=0 THEN true WHEN i%4=1 THEN false END FROM system.main.range(420) t(i);
        CREATE TABLE complex_key(k DOUBLE PRIMARY KEY); INSERT INTO complex_key SELECT i FROM system.main.range(400) t(i);`))
	for _, sorts := range [][]protocol.CatalogSort{
		nil, {{Column: "payload", Direction: "asc"}, {Column: "marker", Direction: "desc"}, {Column: "active", Direction: "asc"}},
		{{Column: "seq", Direction: "desc"}, {Column: "label", Direction: "desc"}},
	} {
		request := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "mixed", ObjectKind: "table", Sort: sorts}
		page := requestCatalog(t, owner, request)
		if page.NextCursor == "" {
			t.Fatal("no cursor for exact composite order", page.Category)
		}
		command := protocol.Command{Type: "catalog", SessionID: "owner", QueryID: "resume", ResultValues: protocol.NativeResultValuesFormat, Catalog: &request}
		request.Cursor = page.NextCursor
		second := owner.Catalog(t.Context(), command)
		request.Cursor, request.Page = "", 1
		check := requestCatalog(t, owner, request)
		if second.RowCount != 200 || second.SQL != "" || !reflect.DeepEqual(check.Rows, second.Rows) {
			t.Fatal("inconsistent native composite cursor", second.Category)
		}
	}
	request := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "complex_key", ObjectKind: "table"}
	if r := requestCatalog(t, owner, request); r.NextCursor != "" || r.RowCount != 200 {
		t.Fatal("floating key must retain legacy offset pages")
	}
}
