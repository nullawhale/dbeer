//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBSearchCompoundKeyUsesTheCompleteBrowseKeyBound(t *testing.T) {
	var ddl strings.Builder
	for _, width := range []int{32, 33} {
		var columns, names, values []string
		for i := 1; i <= width; i++ {
			name := fmt.Sprintf("part%d", i)
			columns = append(columns, name+" INTEGER")
			names = append(names, name)
			values = append(values, fmt.Sprint(i))
		}
		fmt.Fprintf(&ddl, "CREATE TABLE wide%d(%s, PRIMARY KEY(%s)); INSERT INTO wide%d VALUES (%s);",
			width, strings.Join(columns, ","), strings.Join(names, ","), width, strings.Join(values, ","))
	}
	target := connection(fixedFixture(t, ddl.String()))
	target.Policy = &protocol.ExecutionPolicy{ReadOnly: true, Environment: "unspecified"}
	search := target
	search.SessionPurpose = protocol.DuckDBValueSearchPurpose
	search.DuckDBSearchMatches, search.DuckDBSearchScalarMatches = true, true
	search.DuckDBSearchPredicates, search.DuckDBSearchRelations = true, true
	owner, err := Open(t.Context(), search)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	operand := "32"
	for _, width := range []int{32, 33} {
		request := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: fmt.Sprintf("wide%d", width), ObjectKind: "table",
			FilterExpression: &protocol.CatalogFilterExpression{Kind: "condition",
				Condition: &protocol.CatalogFilter{Column: "part32", Operator: "eq", Value: &operand}}}
		command := protocol.Command{Type: "catalog", ResultValues: protocol.NativeResultValuesFormat, Catalog: &request}
		got := owner.(*Session).Catalog(t.Context(), command)
		if !got.ValidDuckDBSearchObservation() || (width == 32) != (got.DuckDBSearchMatch != "") {
			t.Fatal("incomplete or over-wide key proof", width)
		}
		if width == 32 {
			target.DuckDBSearchMatchOpen = got.DuckDBSearchMatch
			reopened, err := Open(t.Context(), target)
			if err != nil {
				t.Fatal(err)
			}
			result := reopened.(*Session).Catalog(t.Context(), command)
			reopened.Close()
			if result.Type != "query.result" || result.RowCount != 1 || len(result.Columns) != width {
				t.Fatal("complete key did not reopen")
			}
		}
	}
}

func TestDuckDBSearchRelationsOnlyReopenExactCompoundKeys(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-predicates-v1.json")
	var fixture struct {
		RelationCapability string
		Relations, View    json.RawMessage
	}
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.RelationCapability != protocol.DuckDBSearchRelationsCapability {
		t.Fatal("missing relation search inputs")
	}
	connect, err := protocol.ParseCommand(fixture.Relations)
	if err != nil || connect.Connection == nil || !connect.Connection.DuckDBSearchRelations {
		t.Fatal("relation search connection was not parsed")
	}
	for _, invalid := range [][]byte{
		bytes.ReplaceAll(fixture.Relations, []byte(`"duckdbSearchRelations": true`), []byte(`"duckdbSearchRelations": false`)),
		bytes.ReplaceAll(fixture.Relations, []byte(`"duckdbSearchPredicates": true,`), nil),
		bytes.ReplaceAll(fixture.Relations, []byte(`"sessionPurpose": "valueSearch",`), nil),
	} {
		if _, err := protocol.ParseCommand(invalid); err == nil {
			t.Fatal("parsed relation search without full opt-in")
		}
	}
	view, err := protocol.ParseCommand(fixture.View)
	if err != nil || view.ValidDuckDBSearchCommand(true) || view.ValidDuckDBRelationSearch(false, true) ||
		!view.ValidDuckDBRelationSearch(true, true) {
		t.Fatal("view filter not scoped to the opted-in session")
	}
	path := fixedFixture(t, `
		CREATE TABLE compound(payload VARCHAR, id DATE, amount DECIMAL(38,9), note VARCHAR, PRIMARY KEY(id,amount,payload));
		INSERT INTO compound VALUES ('hidden','2024-02-29',12345678901234567890123456789.012345600,'public'),
			('left','2024-03-01',1,NULL),('right','2024-03-01',1,NULL);
		CREATE VIEW calendar AS SELECT id FROM compound;
		CREATE TABLE unsupported(tag FLOAT, id DATE, PRIMARY KEY(tag,id));
		INSERT INTO unsupported VALUES (1,'2024-02-29');`)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	search := *connect.Connection
	search.DuckDB.Path = path
	open := func(settings protocol.Connection) *Session {
		t.Helper()
		s, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s.(*Session)
	}
	owner := open(search)
	legacy := search
	legacy.DuckDBSearchRelations = false
	old := open(legacy)
	if !owner.SupportsDuckDBSearchRelations() || old.SupportsDuckDBSearchRelations() ||
		old.Catalog(t.Context(), view).Type != "error" {
		t.Fatal("view access escaped dedicated opt-in")
	}
	for _, r := range []protocol.CatalogRequest{
		{Kind: "objects", Schema: "main", ObjectKind: "view"},
		{Kind: "columns", Schema: "main", ObjectKind: "view", Object: "calendar"},
	} {
		if reply := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", Catalog: &r}); reply.Type != "query.result" || reply.RowCount != 1 {
			t.Fatal("missing view metadata", r.Kind, reply.Category)
		}
	}
	if observed := owner.Catalog(t.Context(), view); !observed.ValidDuckDBSearchObservation() || observed.DuckDBSearchMatch != "" {
		t.Fatal("view produced a receipt or lost its value", observed.Type, observed.Category)
	}
	request := view
	request.Catalog.ObjectKind, request.Catalog.Object = "table", "compound"
	if got := old.Catalog(t.Context(), request); !got.ValidDuckDBSearchObservation() || got.DuckDBSearchMatch != "" {
		t.Fatal("older search was widened")
	}
	reply := owner.Catalog(t.Context(), request)
	body, _ := json.Marshal(reply)
	if !reply.ValidDuckDBSearchObservation() || !protocol.ValidDuckDBSearchMatchReceipt(reply.DuckDBSearchMatch) ||
		bytes.Contains(body, []byte("hidden")) || bytes.Contains(body, []byte("1234567890123456789")) {
		t.Fatal("missing exact receipt or exposed hidden key")
	}
	target := connection(path)
	target.Policy = search.Policy
	target.DuckDBSearchMatchOpen = reply.DuckDBSearchMatch
	reopened := open(target)
	if got := reopened.Catalog(t.Context(), request); got.RowCount != 1 || len(got.Columns) != 4 ||
		*got.Rows[0][0] != "hidden" || *got.Rows[0][2] != "12345678901234567890123456789.012345600" || got.DuckDBSearchMatch != "" {
		t.Fatal("compound key did not resolve exactly")
	}
	reopened.Close()
	if reused, err := Open(t.Context(), target); err == nil {
		reused.Close()
		t.Fatal("compound key receipt was reusable")
	}
	stale := owner.Catalog(t.Context(), request).DuckDBSearchMatch
	instances.Lock()
	lease := instances.byFile[owner.identity].searchMatches[stale]
	instances.Unlock()
	if lease.compound == nil || !owner.provesSearchMatch(t.Context(), lease) {
		t.Fatal("no ordered key proof")
	}
	lease.compound = new([32]byte)
	if owner.provesSearchMatch(t.Context(), lease) {
		t.Fatal("stale compound key accepted")
	}
	for _, test := range []struct {
		table, column, op, value string
		count                    int64
	}{
		{"compound", "id", "eq", "2024-03-01", 2},
		{"compound", "payload", "contains", "hidden", 1},
		{"compound", "note", "eq", "public", 1},
		{"unsupported", "id", "eq", "2024-02-29", 1},
	} {
		request.Catalog.Object = test.table
		request.Catalog.FilterExpression.Condition = &protocol.CatalogFilter{Column: test.column, Operator: test.op, Value: &test.value}
		if got := owner.Catalog(t.Context(), request); got.RowCount != test.count || got.DuckDBSearchMatch != "" {
			t.Fatal("unsafe or incomplete search", test.table, got.Type, got.Category)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := owner.Catalog(ctx, request); got.Type != "error" || got.DuckDBSearchMatch != "" {
		t.Fatal("cancelled search delivered a result")
	}
	owner.Close()
	target.DuckDBSearchMatchOpen = stale
	if expired, err := Open(t.Context(), target); err == nil {
		expired.Close()
		t.Fatal("disconnected source receipt was accepted")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only search changed the file")
	}
}
