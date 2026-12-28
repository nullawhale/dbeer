//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/protocol"
)

const readRelationSeed = `CREATE TABLE parents(born DATE, region UTINYINT, UNIQUE(region,born));
		CREATE TABLE children(id INTEGER PRIMARY KEY, ref_day DATE, ref_region UTINYINT, payload VARCHAR,
			FOREIGN KEY(ref_region,ref_day) REFERENCES parents(region,born));
		INSERT INTO parents VALUES ('2024-02-29',1),('2024-02-29',2),(NULL,1);
		INSERT INTO children VALUES (10,'2024-02-29',1,'left'),(11,'2024-02-29',2,'right'),(12,NULL,1,'missing');
		CREATE VIEW child_view AS SELECT id, ref_day, ref_region, payload FROM children;
		CREATE VIEW many_children AS SELECT ref_day,id,i FROM children CROSS JOIN range(105) r(i);`

func readRelationFixture(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	contents, err := os.ReadFile("../../../protocol/fixtures/" + name + "-v1.json")
	var parts map[string]json.RawMessage
	if err != nil || json.Unmarshal(contents, &parts) != nil {
		t.Fatal("missing relation fixture", name)
	}
	return parts
}

func readRelationCommand(t *testing.T, raw json.RawMessage) protocol.Command {
	t.Helper()
	command, err := protocol.ParseCommand(raw)
	if err != nil {
		t.Fatal("invalid fixture command")
	}
	return command
}

func TestDuckDBExactIncomingRequiresOneCompleteDeclaredKey(t *testing.T) {
	path := fixedFixture(t, readRelationSeed)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	owner, peer := open(t, path), open(t, path)
	fixture := readRelationFixture(t, "duckdb-exact-incoming")
	incoming := readRelationCommand(t, fixture["command"])
	request := *incoming.Catalog
	browse := protocol.Command{Type: "catalog", SessionID: incoming.SessionID, QueryID: request.DuckDBIncomingSourceQueryID,
		ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "parents", ObjectKind: "table"}}
	if got := owner.Catalog(t.Context(), browse); got.RowCount != 3 || got.Source != nil || got.NextCursor != "" || len(got.NativeValues) != 3 {
		t.Fatal("missing read-only keyless parent", got.Category)
	}
	if got := peer.Catalog(t.Context(), incoming); got.Type != "error" || got.Category != "conflict" {
		t.Fatal("other owner inherited discovery")
	}
	legacy := incoming
	request.Kind = protocol.DuckDBIncomingRelationsCatalogKind
	legacy.Catalog = &request
	if got := owner.Catalog(t.Context(), legacy); got.Type != "error" {
		t.Fatal("legacy discovery broadened to unique keys")
	}
	got := owner.Catalog(t.Context(), incoming)
	if got.Type != "query.result" || got.Truncated || got.RowCount != 2 || len(got.Rows) != 2 {
		t.Fatal("unique key unavailable", got.Category)
	}
	var parent, child, types []string
	if json.Unmarshal(fixture["targetKey"], &parent) != nil || json.Unmarshal(fixture["sourceKey"], &child) != nil ||
		json.Unmarshal(fixture["orderedTypes"], &types) != nil || len(parent) != 2 || len(child) != 2 || len(types) != 2 {
		t.Fatal("incomplete ordered fixture")
	}
	for i, row := range got.Rows {
		if *row[1] != "children" || *row[5] != child[i] || *row[6] != parent[i] || *row[7] != []string{"1", "2"}[i] {
			t.Fatal("native mapping changed")
		}
	}
	if !matchesIncomingKey([][]any{{nil, nil, nil, nil, "born"}, {nil, nil, nil, nil, "region"}}, [][]string{parent}) {
		t.Fatal("complete key in FK order rejected")
	}
	for _, bad := range [][][]any{
		{{nil, nil, nil, nil, "born"}},
		{{nil, nil, nil, nil, "region"}, {nil, nil, nil, nil, "region"}},
		{{nil, nil, nil, nil, "region"}, {nil, nil, nil, nil, "foreign"}},
	} {
		if matchesIncomingKey(bad, [][]string{parent, {"foreign", "another"}}) {
			t.Fatal("partial, duplicated or mixed key")
		}
	}
	day, region := "2024-02-29", "1"
	browse.QueryID = "selected-child"
	browse.Catalog.Object = "children"
	browse.Catalog.Filters = []protocol.CatalogFilter{{Column: child[0], Operator: "eq", Value: &region}, {Column: child[1], Operator: "eq", Value: &day}}
	selected := owner.Catalog(t.Context(), browse)
	if selected.Type != "query.result" || len(selected.Rows) != 1 || *selected.Rows[0][0] != "10" ||
		selected.Columns[2].NativeType != types[0] || selected.Columns[1].NativeType != types[1] {
		t.Fatal("ordered native filters changed")
	}
	if stale := owner.Catalog(t.Context(), incoming); stale.Type != "error" || stale.Category != "conflict" {
		t.Fatal("expired parent accepted")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("native relationship changed the source")
	}
}

func TestDuckDBSearchPreviewBoundToOwnerPredicateValuesAndFile(t *testing.T) {
	path := fixedFixture(t, readRelationSeed)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := readRelationFixture(t, "duckdb-search-preview")
	settings := *readRelationCommand(t, f["connect"]).Connection
	settings.DuckDB.Path = path
	search, preview := readRelationCommand(t, f["search"]), readRelationCommand(t, f["preview"])
	openSearch := func(enabled bool) *Session {
		t.Helper()
		settings.DuckDBSearchPreview = enabled
		session, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(session.Close)
		return session.(*Session)
	}
	owner, peer, legacy, ordinary := openSearch(true), openSearch(true), openSearch(false), open(t, path)
	if !owner.SupportsDuckDBSearchPreview() || legacy.SupportsDuckDBSearchPreview() ||
		ordinary.SupportsDuckDBSearchPreview() {
		t.Fatal("scope negotiation changed")
	}
	observe := func(count int64) {
		t.Helper()
		r := owner.Catalog(t.Context(), search)
		if r.Type != "query.result" || r.RowCount != count || len(r.Columns) != 1 || r.DuckDBSearchMatch != "" || r.SQL != "" {
			t.Fatal("observation widened", r.Type, r.Category, r.RowCount)
		}
	}
	deny := func(s *Session, command protocol.Command) {
		t.Helper()
		r := s.Catalog(t.Context(), command)
		if r.Type != "error" || r.SQL != "" || len(r.Rows) != 0 || r.DuckDBSearchMatch != "" {
			t.Fatal("stale or unbound preview returned data")
		}
	}
	allow := func(count int64, width int) protocol.Response {
		t.Helper()
		r := owner.Catalog(t.Context(), preview)
		if r.Type != "query.result" || r.RowCount != count || len(r.Columns) != width || r.Truncated ||
			r.DuckDBSearchMatch != "" || r.Source != nil || r.NextCursor != "" || r.SQL != "" || len(r.NativeValues) != int(count) {
			t.Fatal("preview not an isolated bounded read", r.Type, r.Category, r.RowCount)
		}
		return r
	}
	observe(2)
	deny(legacy, preview)
	deny(peer, preview)
	deny(ordinary, preview)
	viewRows := allow(2, 4)
	var fixtureRows protocol.Response
	if json.Unmarshal(f["reply"], &fixtureRows) != nil || fixtureRows.SessionID != viewRows.SessionID || fixtureRows.QueryID != viewRows.QueryID {
		t.Fatal("invalid preview response contract")
	}
	want, valid := searchPreviewValues(&fixtureRows, "ref_day")
	got, equal := searchPreviewValues(&viewRows, "ref_day")
	if !valid || !equal || want != got {
		t.Fatal("view evidence differs from shared terminal")
	}
	deny(owner, preview)
	ordinaryResult := ordinary.Catalog(t.Context(), search)
	if ordinaryResult.RowCount != 2 || len(ordinaryResult.Columns) != 4 || ordinaryResult.Source != nil || ordinaryResult.NextCursor != "" {
		t.Fatal("view filter did not remain a first-page native read", ordinaryResult.Category)
	}
	search.Catalog.Page = 1
	deny(ordinary, search)
	search.Catalog.Page = 0
	search.Catalog.Sort = []protocol.CatalogSort{{Column: "id", Direction: "asc"}}
	deny(ordinary, search)
	search.Catalog.Sort = nil
	for _, mutate := range []func(*protocol.Command){
		func(c *protocol.Command) { c.SessionID = "another" },
		func(c *protocol.Command) { c.Catalog.Object = "many_children" },
		func(c *protocol.Command) { c.Catalog.DuckDBSearchSourceQueryID = "unknown" },
		func(c *protocol.Command) { *c.Catalog.FilterExpression.Condition.Value = "2024-03-01" },
	} {
		observe(2)
		bad := readRelationCommand(t, f["preview"])
		mutate(&bad)
		deny(owner, bad)
	}
	observe(2)
	lease := owner.searchPreviews[search.QueryID]
	lease.values[0] ^= 1
	owner.searchPreviews[search.QueryID] = lease
	deny(owner, preview)
	search.Catalog.Object, preview.Catalog.Object = "many_children", "many_children"
	observe(200)
	allow(200, 3)
	for _, c := range []protocol.Command{search, preview} {
		c.Catalog.Object, c.Catalog.ObjectKind = "children", "table"
	}
	observe(2)
	allow(2, 4)
	for _, c := range []protocol.Command{search, preview} {
		c.Catalog.FilterExpression.Condition = &protocol.CatalogFilter{Column: "ref_day", Operator: "isNull"}
	}
	observe(1)
	allow(1, 4)
	for _, c := range []protocol.Command{search, preview} {
		id := "10"
		c.Catalog.FilterExpression.Condition = &protocol.CatalogFilter{Column: "id", Operator: "eq", Value: &id}
	}
	if exact := owner.Catalog(t.Context(), search); !protocol.ValidDuckDBSearchMatchReceipt(exact.DuckDBSearchMatch) {
		t.Fatal("exact receipt lost")
	}
	deny(owner, preview)
	search, preview = readRelationCommand(t, f["search"]), readRelationCommand(t, f["preview"])
	observe(2)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if got := owner.Catalog(cancelled, preview); got.Type != "error" || got.Category != "cancelled" || len(got.Rows) > 0 {
		t.Fatal("cancelled preview bypassed checks")
	}
	deny(owner, preview)
	observe(2)
	if got := owner.Catalog(cancelled, search); got.Type != "error" {
		t.Fatal("cancelled search accepted")
	}
	deny(owner, preview)
	observe(2)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	deny(owner, preview)
	if after, err := os.ReadFile(path + ".old"); err != nil || !bytes.Equal(before, after) {
		t.Fatal("search changed original")
	}
	if _, err := os.Stat(path + ".wal"); !os.IsNotExist(err) {
		t.Fatal("unexpected WAL")
	}
}
