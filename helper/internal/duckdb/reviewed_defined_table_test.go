//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

const relatedRowsFixture = `CREATE TABLE related_parent(ext UBIGINT, tenant VARCHAR, label VARCHAR, PRIMARY KEY(tenant,ext));
		CREATE TABLE related_options(code INTEGER PRIMARY KEY);
		INSERT INTO related_parent VALUES (7,'blue','Alpha'),(18446744073709551615,'blue','Beta'),(7,'green','Gamma');
		INSERT INTO related_options VALUES (5),(8);
		CREATE TABLE related_rows(id INTEGER PRIMARY KEY, tenant VARCHAR, parent_id UBIGINT,
			choice INTEGER REFERENCES related_options(code), note VARCHAR DEFAULT '',
			display_name VARCHAR GENERATED ALWAYS AS (upper(note)) VIRTUAL, qty INTEGER NOT NULL DEFAULT 3,
			total INTEGER GENERATED ALWAYS AS ((qty * 2)) VIRTUAL, FOREIGN KEY(tenant,parent_id) REFERENCES related_parent(tenant,ext),
			UNIQUE(tenant,qty));
		CREATE INDEX by_note ON related_rows(note);`

func TestDuckDBReviewedTableRowsDefaultsGeneratedIndexesAndCompositeKeys(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-table-rows-v1.json")
	var fixture struct {
		Version                int
		Capability             string
		Preview, Picker, Label json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Capability != protocol.DuckDBReviewedTableRowsCapability || fixture.Version != 1 {
		t.Fatal("missing table row fixture")
	}
	command, err := protocol.ParseCommand(fixture.Preview)
	if err != nil {
		t.Fatal("invalid default INSERT frame", err)
	}
	picker, err := protocol.ParseCommand(fixture.Picker)
	if err != nil {
		t.Fatal("invalid typed picker frame", err)
	}
	writer, peer := openManagedChangesFixture(t)
	ctx := t.Context()
	managedFixtureSQL(t, writer.conn, relatedRowsFixture)
	request := command.Changes
	browse := func() protocol.Response {
		t.Helper()
		reply := peer.Catalog(ctx, protocol.Command{Type: "catalog", SessionID: picker.SessionID, QueryID: picker.Catalog.DuckDBForeignKeyPickerSourceQueryID,
			ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: request.Table, ObjectKind: "table"}})
		if reply.Source == nil || len(reply.Source.Columns) != 8 || !reply.Source.Columns[5].Generated || reply.Source.Columns[5].Editable || !reply.Source.Columns[7].Generated || !reply.Source.Columns[6].Editable {
			t.Fatal("missing exact generated-column source")
		}
		request.SourceServerIdentity = reply.Source.SourceServerIdentity
		return reply
	}
	if len(browse().Rows) != 0 {
		t.Fatal("fixture was not empty")
	}
	request.DuckDBDefaults = false
	if request.Valid() {
		t.Fatal("default assignments accepted without explicit wire marker")
	}
	request.DuckDBDefaults = true
	preview := func() {
		t.Helper()
		reply := callReviewedChanges(t, writer, "preview", request)
		if reply.Type != "query.result" || len(reply.Rows) != len(request.Changes) {
			t.Fatal("preview was not authorized", reply.Category)
		}
		if request.Changes[0].Kind == "insert" && (reply.Rows[0][1] == nil || !strings.Contains(*reply.Rows[0][1], "DEFAULT") || strings.Contains(*reply.Rows[0][1], "display_name")) {
			t.Fatal("insert assigned a generated column or flattened a default")
		}
	}
	apply := func() {
		t.Helper()
		preview()
		reply := callReviewedChanges(t, writer, "apply", request)
		if reply.Type != "query.result" || reply.AppliedChangeCount == nil || *reply.AppliedChangeCount != len(request.Changes) {
			t.Fatal("reviewed write did not commit", reply.Category)
		}
	}
	assignments := request.Changes[0].Values
	assignments[5].Value = duckDBText("injected")
	if result := callReviewedChanges(t, writer, "preview", request); result.Category != "validation" {
		t.Fatal("generated target accepted a value")
	}
	assignments[5].Value = protocol.CellValue{Kind: "default"}
	apply()
	if reply := browse(); len(reply.NativeValues) != 1 || *reply.NativeValues[0][7].Value != "6" || *reply.NativeValues[0][5].Value != "" {
		t.Fatal("wrong generated or default after insertion")
	}
	lease := peer.loadedBrowse
	if reply := peer.Catalog(ctx, picker); reply.Type != "query.result" || reply.Source != nil || len(reply.NativeValues) != 1 || *reply.NativeValues[0][0].Value != "18446744073709551615" || peer.loadedBrowse != lease {
		t.Fatal("scoped composite key lookup failed", reply.Category)
	}
	picker.Catalog.DuckDBForeignKeyPickerType = "VARCHAR"
	if result := peer.Catalog(ctx, picker); result.Category != "conflict" {
		t.Fatal("substituted parent key type was accepted")
	}
	picker.Catalog.FilterExpression.Condition.Column = "label"
	if result := peer.Catalog(ctx, picker); result.Category != "conflict" {
		t.Fatal("a non-key column acquired a picker filter")
	}
	labels, err := protocol.ParseCommand(fixture.Label)
	if err != nil {
		t.Fatal("invalid label frame", err)
	}
	condition := labels.Catalog.FilterExpression.Condition
	for _, test := range []struct {
		op, text string
		count    int
	}{
		{"contains", "et", 1}, {"contains", "a", 3}, {"contains", "%", 0}, {"contains", "_", 0},
		{"contains", "' OR true --", 0}, {"eq", "Beta", 1}, {"eq", "beta", 0},
	} {
		condition.Operator, condition.Value = test.op, &test.text
		result := peer.Catalog(ctx, labels)
		if result.Type != "query.result" || result.Source != nil || len(result.Rows) != test.count ||
			len(result.NativeValues) != test.count || peer.loadedBrowse != lease ||
			test.count == 1 && *result.NativeValues[0][0].Value != "18446744073709551615" {
			t.Fatal("label search escaped its reviewed scope", result.Category)
		}
	}
	for _, invalid := range []struct{ field, category string }{
		{"tenant", "conflict"}, {"ext", "conflict"}, {"missing", "validation"}, {"label\" OR true", "validation"},
	} {
		condition.Column = invalid.field
		if result := peer.Catalog(ctx, labels); result.Category != invalid.category || len(result.Rows) != 0 ||
			len(result.NativeValues) != 0 || result.Source != nil || peer.loadedBrowse != lease {
			t.Fatal("invalid label filter changed the source or returned the wrong failure", result.Category)
		}
	}
	condition.Column = "label"
	labels.Catalog.DuckDBForeignKeyPickerSourceQueryID = "unrelated"
	if result := peer.Catalog(ctx, labels); result.Category != "conflict" || peer.loadedBrowse != lease {
		t.Fatal("stale label picker escaped the original browse")
	}
	original := []protocol.CellValue{duckDBText("1"), duckDBText("blue"), duckDBText("7"), duckDBText("5"), duckDBText(""), duckDBText(""), duckDBText("3"), duckDBText("6")}
	request.DuckDBDefaults = false
	request.Changes = []protocol.RowChange{{Kind: "update", Original: original, Values: []protocol.ColumnAssignment{
		{Column: "parent_id", Value: duckDBText("18446744073709551615")}, {Column: "qty", Value: duckDBText("7")}, {Column: "note", Value: duckDBText("abc")}}}}
	apply()
	if reply := browse(); len(reply.NativeValues) != 1 || *reply.NativeValues[0][7].Value != "14" || *reply.NativeValues[0][5].Value != "ABC" {
		t.Fatal("generated values were not refreshed")
	}
	original[2], original[4], original[5], original[6], original[7] = duckDBText("18446744073709551615"), duckDBText("abc"), duckDBText("ABC"), duckDBText("7"), duckDBText("14")
	request.DuckDBDefaults = true
	request.Changes[0].Values = []protocol.ColumnAssignment{{Column: "qty", Value: protocol.CellValue{Kind: "default"}}}
	original[7] = duckDBText("0")
	preview()
	if result := callReviewedChanges(t, writer, "apply", request); result.Category != "conflict" || result.OutcomeUnknown {
		t.Fatal("stale generated original did not block the change")
	}
	original[7] = duckDBText("14")
	apply()
	if reply := browse(); *reply.NativeValues[0][7].Value != "6" {
		t.Fatal("default update was not reflected")
	}
	original[6], original[7] = duckDBText("3"), duckDBText("6")
	request.DuckDBDefaults = false
	request.Changes = []protocol.RowChange{{Kind: "delete", Original: original}}
	preview()
	managedFixtureSQL(t, peer.conn, "DROP INDEX by_note; CREATE INDEX by_note ON related_rows(note)")
	if result := callReviewedChanges(t, writer, "apply", request); result.Category != "conflict" || !result.SQLNotExecuted {
		t.Fatal("changed ART identity did not invalidate the review")
	}
	browse()
	apply()
	if len(browse().Rows) != 0 {
		t.Fatal("row remained after delete")
	}
}

func TestDuckDBReviewedReferencedParent(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	managedFixtureSQL(t, writer.conn, relatedRowsFixture+"INSERT INTO related_rows(id,tenant,parent_id,choice) VALUES (1,'blue',7,5)")
	browse := func() protocol.Response {
		t.Helper()
		reply := managedFixtureBrowse(t, peer, "related_parent")
		if reply.Source == nil || len(reply.Source.Columns) != 3 || len(reply.Rows) != 3 ||
			reply.Source.Columns[0].PrimaryKey != 2 || reply.Source.Columns[1].PrimaryKey != 1 ||
			reply.Source.Columns[0].Editable || reply.Source.Columns[1].Editable || !reply.Source.Columns[2].Editable {
			t.Fatal("referenced table lost its immutable ordered key")
		}
		return reply
	}
	initial := browse()
	request := &protocol.ChangesRequest{Schema: "main", Table: "related_parent", SourceServerIdentity: initial.Source.SourceServerIdentity,
		Columns: []protocol.SnapshotColumn{{Name: "ext", NativeType: "UBIGINT", Engine: "duckdb"}, {Name: "tenant", NativeType: "VARCHAR", Engine: "duckdb"}, {Name: "label", NativeType: "VARCHAR", Engine: "duckdb"}}}
	parent := []protocol.CellValue{duckDBText("7"), duckDBText("blue"), duckDBText("Alpha")}
	other := []protocol.CellValue{duckDBText("7"), duckDBText("green"), duckDBText("Gamma")}
	update := protocol.RowChange{Kind: "update", Original: other, Values: []protocol.ColumnAssignment{{Column: "label", Value: duckDBText("Updated")}}}
	request.Changes = []protocol.RowChange{update, {Kind: "delete", Original: parent}}
	review := func() {
		t.Helper()
		if result := callReviewedChanges(t, writer, "preview", request); result.Type != "query.result" {
			t.Fatal("review of referenced rows failed", result.Category)
		}
	}
	review()
	if result := callReviewedChanges(t, writer, "apply", request); result.Category != "conflict" || result.OutcomeUnknown || result.SQLNotExecuted {
		t.Fatal("referenced DELETE did not report a known rollback", result.Category)
	}
	if got := browse(); *got.Rows[2][2] != "Gamma" || *got.Rows[0][2] != "Alpha" {
		t.Fatal("a constraint failure committed another edit")
	}
	update.Original = parent
	request.Changes = []protocol.RowChange{update}
	review()
	managedFixtureSQL(t, peer.conn, "CREATE TABLE additional_child (id INTEGER PRIMARY KEY, tenant VARCHAR, ext UBIGINT, FOREIGN KEY(tenant,ext) REFERENCES related_parent(tenant,ext))")
	if result := callReviewedChanges(t, writer, "apply", request); result.Category != "conflict" || !result.SQLNotExecuted || result.OutcomeUnknown {
		t.Fatal("a new dependent did not invalidate the row review", result.Category)
	}
	request.SourceServerIdentity = browse().Source.SourceServerIdentity
	review()
	if result := callReviewedChanges(t, writer, "apply", request); result.Type != "query.result" || result.AppliedChangeCount == nil || *result.AppliedChangeCount != 1 {
		t.Fatal("non-key label update was not committed", result.Category)
	}
	if *browse().Rows[0][2] != "Updated" {
		t.Fatal("incorrect label after the reviewed edit")
	}
}
