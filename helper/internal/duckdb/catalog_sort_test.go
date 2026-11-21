//go:build cgo && darwin && arm64

package duckdb

import (
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBBrowseExactCustomOrderAndStablePages(t *testing.T) {
	path := fixedFixture(t, `CREATE TABLE ordered(id BIGINT PRIMARY KEY, "sort""amount" DECIMAL(38,0),
		label VARCHAR COLLATE NOCASE, derived AS (id + 1));
		INSERT INTO ordered(id, "sort""amount", label)
		SELECT i, CASE WHEN i=0 THEN NULL WHEN i=1 THEN '99999999999999999999999999999999999999'
			WHEN i=2 THEN '-99999999999999999999999999999999999999' ELSE '7' END::DECIMAL(38,0),
			CASE WHEN i%2=0 THEN 'a' ELSE 'A' END FROM range(405) r(i);
		CREATE TABLE keyless AS SELECT id FROM ordered;
		CREATE VIEW key_view AS SELECT id FROM ordered`)
	owner := open(t, path)
	if !owner.SupportsDuckDBBrowseSort() {
		t.Fatal("original read-only owner did not advertise sorting")
	}
	request := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "ordered", ObjectKind: "table",
		Sort: []protocol.CatalogSort{{Column: `sort"amount`, Direction: "desc"}, {Column: "label", Direction: "asc"}}}
	first := requestCatalog(t, owner, request)
	if first.Type != "query.result" || first.RowCount != 200 || len(first.NativeValues) != 200 ||
		!strings.Contains(first.SQL, `ORDER BY "sort""amount" DESC NULLS LAST, "label" COLLATE "binary" ASC NULLS LAST, "id"`) {
		t.Fatalf("first page type=%s rows=%d category=%s", first.Type, first.RowCount, first.Category)
	}
	if *first.NativeValues[0][0].Value != "1" || *first.NativeValues[0][1].Value != "99999999999999999999999999999999999999" ||
		*first.NativeValues[1][0].Value != "3" || *first.NativeValues[199][0].Value != "399" {
		t.Fatal("sort lost exact DECIMAL, binary collation or the primary-key tie-break")
	}
	request.Page = 1
	second := requestCatalog(t, owner, request)
	if second.Type != "query.result" || second.RowCount != 200 || len(second.NativeValues) != 200 ||
		*second.NativeValues[0][0].Value != "401" || *second.NativeValues[199][0].Value != "398" {
		t.Fatal("the second page did not follow the first without a repeated tie")
	}
	request.Page = 2
	last := requestCatalog(t, owner, request)
	if last.Type != "query.result" || last.RowCount != 5 || len(last.NativeValues) != 5 ||
		*last.NativeValues[3][0].Value != "2" || last.NativeValues[4][1].Kind != "null" {
		t.Fatal("last page lost signed minimum ordering or NULLS LAST")
	}
	request.Page = 0
	request.Filters = []protocol.CatalogFilter{{Column: "id", Operator: "eq", Value: new("2")}}
	filtered := requestCatalog(t, owner, request)
	if filtered.Type != "query.result" || filtered.RowCount != 1 || *filtered.NativeValues[0][0].Value != "2" {
		t.Fatal("exact filters and sorting did not compose")
	}
	request.Filters = nil
	for _, invalid := range []protocol.CatalogSort{{Column: "derived", Direction: "asc"},
		{Column: "Label", Direction: "asc"}, {Column: "label", Direction: "DESC"}} {
		request.Sort = []protocol.CatalogSort{invalid}
		if reply := requestCatalog(t, owner, request); reply.Type != "error" || !reply.SQLNotExecuted {
			t.Fatalf("unavailable sort reached execution: %v", invalid)
		}
	}
	request.Sort = []protocol.CatalogSort{{Column: "id", Direction: "desc"}}
	for _, object := range []struct{ kind, name string }{{"table", "keyless"}, {"view", "key_view"}} {
		request.ObjectKind, request.Object = object.kind, object.name
		if reply := requestCatalog(t, owner, request); reply.Type != "error" || !reply.SQLNotExecuted {
			t.Fatalf("keyless object reached sorted execution: %s", object.name)
		}
	}
}
