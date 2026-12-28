//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/sqlcomplete"
)

func TestDuckDBJoinCompletionExecutesExactLocalTemporalAndBinaryKeys(t *testing.T) {
	path := fixedFixture(t, `
		CREATE TABLE src(stamp TIMESTAMP_NS, tag VARCHAR COLLATE NOCASE, scope UHUGEINT);
		CREATE TABLE dst(stamp TIMESTAMP_NS, label VARCHAR, scope UHUGEINT);
		INSERT INTO src VALUES ('1969-12-31 23:59:59.999999999','A','340282366920938463463374607431768211455');
		INSERT INTO dst SELECT * FROM src;
		INSERT INTO dst SELECT stamp, 'a', scope FROM src;
		INSERT INTO dst SELECT stamp, tag, scope - 1 FROM src;
		INSERT INTO dst SELECT '1970-01-01 00:00:00', tag, scope FROM src;`)
	owner := open(t, path)
	defer owner.Close()
	reply := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", RequestID: "metadata", SessionID: "owner", QueryID: "complete", Catalog: &protocol.CatalogRequest{Kind: "completion"}, Stream: true})
	ctx := sqlcomplete.Context{Engine: "duckdb"}
	for _, row := range reply.Rows {
		r := sqlcomplete.Relation{Schema: *row[0], Name: *row[1], Kind: *row[2]}
		if json.Unmarshal([]byte(*row[3]), &r.Columns) != nil || json.Unmarshal([]byte(*row[4]), &r.ColumnTypeEntries) != nil {
			t.Fatal("invalid native completion columns")
		}
		if r.Name == "src" {
			r.ForeignKeys = []sqlcomplete.ForeignKey{{Name: "confirmed", Origin: "logical", TargetSchema: "main", TargetTable: "dst",
				Columns: []sqlcomplete.ForeignKeyColumn{{Source: "scope", Target: "scope"}, {Source: "tag", Target: "label"}, {Source: "stamp", Target: "stamp"}}}}
		}
		ctx.Catalog = append(ctx.Catalog, r)
	}
	const prefix = "SELECT * FROM src s JOIN dst d ON "
	for _, item := range sqlcomplete.Complete(prefix, len(prefix), ctx) {
		if item.Kind == 15 {
			if result := mustRead(t, owner, prefix+item.InsertText); result.RowCount != 1 || *result.Rows[0][4] != "A" {
				t.Fatal("typed JOIN rounded or folded a distinct key")
			}
			return
		}
	}
	t.Fatal("no confirmed JOIN found")
}

func TestDuckDBJoinCompletionOrderedNativeAndRestrictedOwners(t *testing.T) {
	path := createCatalogFixture(t)
	owner := open(t, path)
	defer owner.Close()
	command := protocol.Command{Type: "catalog", RequestID: "metadata", SessionID: "owner", QueryID: "complete", Catalog: &protocol.CatalogRequest{Kind: "completion"}, Stream: true}
	reply := owner.Catalog(t.Context(), command)
	if reply.Type != "query.result" || reply.SessionID != "owner" || len(reply.Rows) != 3 || len(reply.Columns) != 6 || reply.Truncated {
		t.Fatal("missing bounded catalog", reply.Category)
	}
	ctx := sqlcomplete.Context{Engine: "duckdb"}
	for _, row := range reply.Rows {
		relation := sqlcomplete.Relation{Schema: *row[0], Name: *row[1], Kind: *row[2]}
		if json.Unmarshal([]byte(*row[3]), &relation.Columns) != nil || json.Unmarshal([]byte(*row[4]), &relation.ColumnTypeEntries) != nil ||
			json.Unmarshal([]byte(*row[5]), &relation.ForeignKeys) != nil || relation.Kind != "table" || relation.Name == "collision" || relation.Name == "hidden_nested" ||
			relation.Name == "child; --" && len(relation.Columns) != 4 {
			t.Fatal("catalog metadata changed, included generated columns or leaked unqualified names")
		}
		ctx.Catalog = append(ctx.Catalog, relation)
	}
	const sqlPrefix = `SELECT * FROM "odd ""schema"""."child; --" AS C JOIN `
	var completed string
	for _, item := range sqlcomplete.Complete(sqlPrefix, len(sqlPrefix), ctx) {
		if item.Kind == 15 && strings.Contains(item.Detail, "Foreign key") {
			completed = sqlPrefix + item.InsertText
			break
		}
	}
	if !strings.Contains(completed, `"C"."b" COLLATE "binary" = "p"."k" COLLATE "binary" AND "C"."a" = "p"."p"`) {
		t.Fatal("composite key order or quoting changed")
	}
	if result := mustRead(t, owner, completed); result.RowCount != 0 {
		t.Fatal("generated composite JOIN result was unexpected")
	}
	for _, mutate := range []func(*Session){
		func(s *Session) { s.managedWrites = true }, func(s *Session) { s.agentIdentityVerified = true },
		func(s *Session) { s.valueSearch = true }, func(s *Session) { s.transferSourceVerified = true },
	} {
		s := &Session{}
		mutate(s)
		if s.SupportsDuckDBCompletion() {
			t.Fatal("nonordinary owner offered completion")
		}
	}
	for _, mutate := range []func(*protocol.Command){
		func(c *protocol.Command) { c.Catalog.Page = 1 }, func(c *protocol.Command) { c.Catalog.Schema = "main" },
		func(c *protocol.Command) { c.SQL = "SELECT 1" }, func(c *protocol.Command) { c.ResultValues = protocol.NativeResultValuesFormat },
	} {
		bad := command
		req := *command.Catalog
		bad.Catalog = &req
		mutate(&bad)
		if bad.ValidDuckDBCompletion() || owner.Catalog(t.Context(), bad).Type != "error" {
			t.Fatal("non-canonical completion request admitted")
		}
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if reply := owner.Catalog(t.Context(), command); reply.Type != "error" || reply.Connected || len(reply.Rows) != 0 {
		t.Fatal("stale owner published metadata")
	}
}

func TestDuckDBJoinCompletionSharedOfflineSnapshot(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-er-completion-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		CompletionCapability, DiscoveryCapability, Source, Predicate string
		Completion, Discovery                                        json.RawMessage
		Tables                                                       []map[string]string
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.CompletionCapability != protocol.DuckDBJoinCompletionCapability ||
		fixture.DiscoveryCapability != protocol.DuckDBERDiscoveryCapability {
		t.Fatal("bad shared fixture")
	}
	request, err := protocol.ParseCommand(fixture.Completion)
	if err != nil || !request.ValidDuckDBCompletion() {
		t.Fatal("missing completion request")
	}
	discovery, err := protocol.ParseCommand(fixture.Discovery)
	if err != nil || !discovery.ValidDuckDBCatalogMetadataCommand() {
		t.Fatal("missing discovery request")
	}
	ctx := sqlcomplete.Context{Engine: "duckdb"}
	for _, record := range fixture.Tables {
		relation := sqlcomplete.Relation{Schema: record["schema"], Name: record["name"], Kind: record["kind"]}
		if json.Unmarshal([]byte(record["columns"]), &relation.Columns) != nil || json.Unmarshal([]byte(record["foreignKeys"]), &relation.ForeignKeys) != nil ||
			json.Unmarshal([]byte(record["columnTypeEntries"]), &relation.ColumnTypeEntries) != nil {
			t.Fatal("invalid editor snapshot")
		}
		ctx.Catalog = append(ctx.Catalog, relation)
	}
	for _, item := range sqlcomplete.Complete(fixture.Source, len(fixture.Source), ctx) {
		if item.Kind == 15 && item.InsertText == fixture.Predicate && strings.Contains(item.Detail, "Foreign key") {
			return
		}
	}
	t.Fatal("declared key order did not reach the offline language server")
}
