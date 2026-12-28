//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBReviewedTypedRowsCompositeKeysUseNativeOrderAndExactValues(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	const shape = `CREATE TABLE keyed ("text key" VARCHAR, amount DECIMAL(38,20), bits BLOB, flag BOOLEAN,
		integer_key INTEGER, sibling BIGINT, payload VARCHAR, PRIMARY KEY (bits, integer_key, amount, "text key", flag, sibling));`
	const originalValue = "123456789012345678.12345678901234567890"
	managedFixtureSQL(t, writer.conn, shape+`INSERT INTO keyed VALUES
		('key'||chr(0)||'first',123456789012345678.12345678901234567890,from_base64('AP8='),FALSE,-2147483648,9223372036854775807,'old'),
		('key'||chr(0)||'second',123456789012345678.12345678901234567890,from_base64('AP8='),FALSE,-2147483648,9223372036854775807,'old');`)
	source := managedFixtureBrowse(t, peer, "keyed").Source
	if source == nil || len(source.Columns) != 7 {
		t.Fatal("the native composite key did not provide complete Grid provenance")
	}
	ordinals := []int{4, 3, 1, 5, 2, 6, 0}
	request := protocol.ChangesRequest{Schema: "main", Table: "keyed", SourceServerIdentity: source.SourceServerIdentity}
	for i, column := range source.Columns {
		if column.PrimaryKey != ordinals[i] || column.TableIndex != i || column.Editable != (ordinals[i] == 0) {
			t.Fatalf("column %d lost exact native key order or editability: %+v", i, column)
		}
		request.Columns = append(request.Columns, protocol.SnapshotColumn{Name: column.Name, Engine: "duckdb", NativeType: column.NativeType})
	}
	meta := peer.Catalog(t.Context(), protocol.Command{Type: "catalog", Catalog: &protocol.CatalogRequest{
		Kind: "columns", Schema: "main", Object: "keyed", ObjectKind: "table"}})
	if meta.Type != "query.result" || len(meta.Rows) != 7 || *meta.Rows[0][5] != "4" || *meta.Rows[0][6] != "false" ||
		*meta.Rows[2][5] != "1" || *meta.Rows[6][5] != "0" || *meta.Rows[6][6] != "true" {
		t.Fatal("editable column metadata did not match the ordered composite source")
	}

	base64 := "AP8="
	original := func(text, payload string) []protocol.CellValue {
		return []protocol.CellValue{duckDBText(text), duckDBText(originalValue), {Kind: "binary", Value: &base64},
			duckDBText("false"), duckDBText("-2147483648"), duckDBText("9223372036854775807"), duckDBText(payload)}
	}
	update := protocol.RowChange{Kind: "update", Original: original("key\x00first", "old"),
		Values: []protocol.ColumnAssignment{{Column: "payload", Value: duckDBText("new")}}}
	remove := protocol.RowChange{Kind: "delete", Original: original("key\x00second", "old")}
	keyMutation := update
	keyMutation.Values = []protocol.ColumnAssignment{{Column: "integer_key", Value: duckDBText("0")}}
	request.Changes = []protocol.RowChange{keyMutation}
	if refused := callReviewedChanges(t, writer, "preview", &request); refused.Category != "validation" || !refused.SQLNotExecuted {
		t.Fatal("a native composite key component accepted UPDATE", refused.Category)
	}
	duplicate := protocol.RowChange{Kind: "delete", Original: original("key\x00first", "old")}
	request.Changes = []protocol.RowChange{update, duplicate}
	if refused := callReviewedChanges(t, writer, "preview", &request); refused.Category != "validation" || !refused.SQLNotExecuted {
		t.Fatal("one exact composite key was admitted twice in a batch", refused.Category)
	}
	request.Changes = []protocol.RowChange{update, remove}
	if review := callReviewedChanges(t, writer, "preview", &request); review.Type != "query.result" {
		t.Fatal("distinct composite tuples with a shared prefix were not reviewable", review.Category)
	}
	managedFixtureSQL(t, peer.conn, `UPDATE keyed SET payload='peer' WHERE system.main.encode("text key") = system.main.encode('key'||chr(0)||'second')`)
	if stale := callReviewedChanges(t, writer, "apply", &request); stale.Category != "conflict" || stale.SQLNotExecuted || stale.OutcomeUnknown {
		t.Fatal("a stale composite row did not roll back earlier DML", stale.Category)
	}
	observe := func(want [][]any) {
		t.Helper()
		_, rows, err := peer.catalogQuery(t.Context(), `SELECT "text key", payload FROM keyed ORDER BY "text key"`)
		if err != nil || !reflect.DeepEqual(rows, want) {
			t.Fatalf("native composite changes drifted: %#v (%v)", rows, err)
		}
	}
	observe([][]any{{"key\x00first", "old"}, {"key\x00second", "peer"}})

	remove.Original = original("key\x00second", "peer")
	insert := protocol.RowChange{Kind: "insert"}
	for i, value := range original("", "inserted") {
		insert.Values = append(insert.Values, protocol.ColumnAssignment{Column: request.Columns[i].Name, Value: value})
	}
	request.Changes = []protocol.RowChange{update, remove, insert}
	if review := callReviewedChanges(t, writer, "preview", &request); review.Type != "query.result" {
		t.Fatal("exact mixed changes were not reviewable", review.Category)
	}
	if applied := callReviewedChanges(t, writer, "apply", &request); applied.Type != "query.result" ||
		applied.AppliedChangeCount == nil || *applied.AppliedChangeCount != 3 {
		t.Fatal("mixed changes did not commit on the exact native composite keys", applied.Category)
	}
	observe([][]any{{"", "inserted"}, {"key\x00first", "new"}})

	request.Changes = []protocol.RowChange{{Kind: "delete", Original: original("", "inserted")}}
	if review := callReviewedChanges(t, writer, "preview", &request); review.Type != "query.result" {
		t.Fatal("could not review the original identity", review.Category)
	}
	managedFixtureSQL(t, peer.conn, "DROP TABLE keyed; "+shape)
	if stale := callReviewedChanges(t, writer, "apply", &request); stale.Category != "conflict" || !stale.SQLNotExecuted {
		t.Fatal("same-name recreation inherited a reviewed composite source", stale.Category)
	}
}

func TestDuckDBReviewedTypedRowsSingleScalarKeyOnly(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	managedFixtureSQL(t, writer.conn, "CREATE TABLE bool_key(enabled BOOLEAN PRIMARY KEY)")
	source := managedFixtureBrowse(t, peer, "bool_key").Source
	if source == nil || len(source.Columns) != 1 || source.Columns[0].PrimaryKey != 1 || source.Columns[0].Editable {
		t.Fatal("the key-only table did not provide immutable native scalar provenance")
	}
	request := protocol.ChangesRequest{Schema: "main", Table: "bool_key", SourceServerIdentity: source.SourceServerIdentity,
		Columns: []protocol.SnapshotColumn{{Name: "enabled", Engine: "duckdb", NativeType: "BOOLEAN"}},
		Changes: []protocol.RowChange{{Kind: "insert", Values: []protocol.ColumnAssignment{{Column: "enabled", Value: duckDBText("false")}}}}}
	for _, change := range []protocol.RowChange{request.Changes[0], {Kind: "delete", Original: []protocol.CellValue{duckDBText("false")}}} {
		request.Changes = []protocol.RowChange{change}
		if review := callReviewedChanges(t, writer, "preview", &request); review.Type != "query.result" {
			t.Fatal("a key-only scalar mutation could not be reviewed", review.Category)
		}
		if applied := callReviewedChanges(t, writer, "apply", &request); applied.Type != "query.result" || applied.RowCount != 1 {
			t.Fatal("a key-only scalar mutation did not affect exactly one row", applied.Category)
		}
	}
	if rows := managedFixtureBrowse(t, peer, "bool_key").Rows; len(rows) != 0 {
		t.Fatal("the exact key-only DELETE left its row in the native table")
	}
}
