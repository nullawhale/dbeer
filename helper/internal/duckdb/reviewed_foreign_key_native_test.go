//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"context"
	"reflect"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
)

const reviewedForeignKeyFixtureSQL = `CREATE TABLE main."Parent" ("Native Key" BIGINT PRIMARY KEY);
	CREATE TABLE main."Child" (reference BIGINT REFERENCES "parent"("native key"), row_id BIGINT PRIMARY KEY);
	INSERT INTO main."Parent" VALUES (-9223372036854775808), (9223372036854775807);
	INSERT INTO main."Child" VALUES (NULL, 1), (NULL, 2), (NULL, 3);`

func foreignKeyChangeRequest(t *testing.T, owner *Session, changes ...protocol.RowChange) *protocol.ChangesRequest {
	t.Helper()
	source := managedFixtureBrowse(t, owner, "Child").Source
	if source == nil || len(source.Columns) != 2 || !source.Columns[0].Editable || source.Columns[1].PrimaryKey != 1 {
		t.Fatal("the exact native foreign-key child has no editable grid proof")
	}
	request := &protocol.ChangesRequest{Schema: source.Schema, Table: source.Table, SourceServerIdentity: source.SourceServerIdentity, Changes: changes}
	for _, column := range source.Columns {
		request.Columns = append(request.Columns, protocol.SnapshotColumn{Name: column.Name, Engine: "duckdb", NativeType: column.NativeType})
	}
	return request
}

func foreignKeyUpdate(key, after string) protocol.RowChange {
	return protocol.RowChange{Kind: "update", Original: []protocol.CellValue{{Kind: "null"}, duckDBText(key)},
		Values: []protocol.ColumnAssignment{{Column: "reference", Value: duckDBText(after)}}}
}

func TestDuckDBReviewedForeignKeyChangesAreExactAndSerialized(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	ctx := t.Context()
	if !writer.SupportsDuckDBReviewedForeignKey() || !peer.SupportsDuckDBReviewedForeignKey() {
		t.Fatal("the OFD-enabled managed native owners did not expose reviewed foreign keys")
	}
	managedFixtureSQL(t, writer.conn, reviewedForeignKeyFixtureSQL)
	managedFixtureSQL(t, writer.conn, `CREATE SEQUENCE witness_count START 10;
		CREATE MACRO main.count() AS nextval('witness_count')`)
	const minimum, maximum = "-9223372036854775808", "9223372036854775807"
	parent := peer.Catalog(ctx, protocol.Command{Type: "catalog", ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
		Kind: "browse", Schema: "main", Object: "Parent", ObjectKind: "table",
		FilterExpression: &protocol.CatalogFilterExpression{Kind: "condition", Condition: &protocol.CatalogFilter{
			Column: "Native Key", Operator: "eq", Value: duckDBText(maximum).Value}},
	}})
	if parent.Type != "query.result" || parent.Source == nil || len(parent.Source.Columns) != 1 || parent.Source.Columns[0].Editable || len(parent.Rows) != 1 || len(parent.Rows[0]) != 1 ||
		parent.Rows[0][0] == nil || *parent.Rows[0][0] != maximum {
		t.Fatal("the original owner did not return the exact filtered immutable parent key", parent.Category)
	}

	expect := func(want [][]any) {
		t.Helper()
		_, rows, err := peer.catalogQuery(ctx, `SELECT row_id, reference FROM main."Child" ORDER BY row_id`)
		if err != nil || !reflect.DeepEqual(rows, want) {
			t.Fatal("unexpected native child rows", rows, err)
		}
	}
	preview := func(owner *Session, request *protocol.ChangesRequest) {
		t.Helper()
		if result := callReviewedChanges(t, owner, "preview", request); result.Type != "query.result" {
			t.Fatal("native FK child review failed", result.Category)
		}
	}
	missing := foreignKeyChangeRequest(t, writer, foreignKeyUpdate("1", minimum), foreignKeyUpdate("2", "7"))
	preview(writer, missing)
	if result := callReviewedChanges(t, writer, "apply", missing); result.Type != "error" || result.Category != "conflict" ||
		result.SQLNotExecuted || result.OutcomeUnknown {
		t.Fatal("a missing parent did not fail the native FK batch", result.Category)
	}
	expect([][]any{{int64(1), nil}, {int64(2), nil}, {int64(3), nil}})

	insert := protocol.RowChange{Kind: "insert", Values: []protocol.ColumnAssignment{
		{Column: "row_id", Value: duckDBText("4")}, {Column: "reference", Value: duckDBText(maximum)}}}
	remove := protocol.RowChange{Kind: "delete", Original: []protocol.CellValue{{Kind: "null"}, duckDBText("3")}}
	apply := foreignKeyChangeRequest(t, writer, foreignKeyUpdate("1", minimum), insert, remove)
	competing := foreignKeyChangeRequest(t, peer, foreignKeyUpdate("2", maximum))
	preview(writer, apply)
	preview(peer, competing)
	checked := false
	result := writer.reviewedChanges(ctx, protocol.Command{Type: "changes.apply", Changes: apply}, func(command reviewedTxCommand) bool {
		if checked || command != reviewedApplyCommand {
			return false
		}
		checked = true
		if reply := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: `DELETE FROM main."Parent" WHERE "Native Key" < 0`}); !reply.SQLNotExecuted {
			t.Fatal("an ordinary peer was able to dispatch parent deletion before child COMMIT")
		}
		wait, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
		reply := peer.ReviewedChanges(wait, protocol.Command{Type: "changes.apply", Changes: competing})
		if reply.Category != "timeout" || !reply.SQLNotExecuted {
			t.Fatal("a second reviewed child mutation bypassed the original writer lease", reply.Category)
		}
		return false
	})
	if result.Type != "query.result" || result.AppliedChangeCount == nil || *result.AppliedChangeCount != 3 || !checked {
		t.Fatal("the reviewed native FK INSERT, UPDATE and DELETE did not commit as a batch", result.Category)
	}
	expect([][]any{{int64(1), int64(-9223372036854775808)}, {int64(2), nil}, {int64(4), int64(9223372036854775807)}})
	preview(peer, competing)
	if result := callReviewedChanges(t, peer, "apply", competing); result.Type != "query.result" {
		t.Fatal("the waiting reviewed mutation could not proceed after COMMIT", result.Category)
	}
	expect([][]any{{int64(1), int64(-9223372036854775808)}, {int64(2), int64(9223372036854775807)}, {int64(4), int64(9223372036854775807)}})
	_, counters, err := peer.catalogQuery(ctx, `SELECT last_value FROM system.main.duckdb_sequences() WHERE sequence_name = 'witness_count'`)
	if err != nil || !reflect.DeepEqual(counters, [][]any{{nil}}) {
		t.Fatal("reviewed FK metadata called a stored user macro", err)
	}
}

func TestDuckDBReviewedForeignKeyProvenanceRefusesDriftAndUnmodeledConstraints(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	managedFixtureSQL(t, writer.conn, reviewedForeignKeyFixtureSQL)
	old := foreignKeyChangeRequest(t, writer, foreignKeyUpdate("1", "-9223372036854775808"))
	if result := callReviewedChanges(t, writer, "preview", old); result.Type != "query.result" {
		t.Fatal("could not preview the original FK child", result.Category)
	}
	managedFixtureSQL(t, peer.conn, `DROP TABLE main."Child"; DROP TABLE main."Parent";`+reviewedForeignKeyFixtureSQL)
	newSource := foreignKeyChangeRequest(t, peer, old.Changes...)
	if newSource.SourceServerIdentity == old.SourceServerIdentity {
		t.Fatal("same-name native FK endpoints inherited the old provenance")
	}
	if result := callReviewedChanges(t, writer, "apply", old); result.Category != "conflict" || !result.SQLNotExecuted {
		t.Fatal("stale FK endpoints admitted a reviewed write", result.Category)
	}

	managedFixtureSQL(t, writer.conn, `CREATE TABLE main.wide_parent (id BIGINT PRIMARY KEY, value BIGINT);
		CREATE TABLE main.wide_parent_child (id BIGINT PRIMARY KEY, ref BIGINT REFERENCES main.wide_parent(id));
		CREATE TABLE main.indexed_child (id BIGINT PRIMARY KEY, ref BIGINT REFERENCES main."Parent"("Native Key"));
		CREATE INDEX child_index ON main.indexed_child(ref);
		CREATE TABLE main.unique_child (id BIGINT PRIMARY KEY, ref BIGINT UNIQUE REFERENCES main."Parent"("Native Key"));
		CREATE TABLE main.indexed_parent (id BIGINT PRIMARY KEY);
		CREATE INDEX parent_index ON main.indexed_parent(id);
		CREATE TABLE main.indexed_parent_child (id BIGINT PRIMARY KEY, ref BIGINT REFERENCES main.indexed_parent(id));
		CREATE TABLE main.composite_parent (a BIGINT, b BIGINT, PRIMARY KEY(a,b));
		CREATE TABLE main.composite_child (id BIGINT PRIMARY KEY, ref BIGINT, FOREIGN KEY(id,ref) REFERENCES main.composite_parent(a,b));
		CREATE TABLE main.triggered_child (id BIGINT PRIMARY KEY, ref BIGINT REFERENCES main."Parent"("Native Key"));
		CREATE TABLE main.audit(id BIGINT PRIMARY KEY, marker BIGINT);
		CREATE TRIGGER record_fk_update AFTER UPDATE ON main.triggered_child FOR EACH STATEMENT INSERT INTO audit VALUES (1, 99);
		CREATE TABLE main.grandchild (id BIGINT PRIMARY KEY, ref BIGINT REFERENCES main."Child"(row_id));`)
	for _, relation := range []string{"Child", "Parent", "wide_parent_child", "indexed_child", "unique_child",
		"indexed_parent_child", "composite_child", "triggered_child", "grandchild"} {
		want := relation != "triggered_child"
		if result := managedFixtureBrowse(t, peer, relation); (result.Source != nil) != want {
			t.Fatalf("unexpected key or index provenance on %s", relation)
		}
	}
}
