//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBReviewedTypedRowsKeepExactBytesAndNativeOutcomes(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	ctx := t.Context()
	if !writer.SupportsDuckDBReviewedTypedRows() {
		t.Fatal("the managed native owner cannot review typed rows")
	}
	managedFixtureSQL(t, writer.conn, `CREATE TABLE "typed rows" (id BIGINT PRIMARY KEY, qty INTEGER NOT NULL,
		flag BOOLEAN, note VARCHAR, blob BLOB, amount DECIMAL(38,20) NOT NULL);
		INSERT INTO "typed rows" VALUES
		 (1,-2147483648,TRUE,'before'||chr(0)||'é',from_base64(''),999999999999999999.12345678901234567890),
		 (2,2147483647,NULL,'same'||chr(0)||'original',NULL,0);`)
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-typed-rows-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Preview json.RawMessage }
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	command, err := protocol.ParseCommand(fixture.Preview)
	if err != nil {
		t.Fatal(err)
	}
	request := command.Changes
	var originalIdentity string
	browse := func() [][]protocol.NativeValue {
		t.Helper()
		result := managedFixtureBrowse(t, peer, request.Table)
		source := result.Source
		if source == nil || len(source.Columns) != 6 || source.Columns[0].PrimaryKey != 1 || source.Columns[0].Editable ||
			source.Columns[1].NativeType != "INTEGER" || !source.Columns[1].Editable ||
			source.Columns[4].NativeType != "BLOB" || result.Columns[4].Encoding != "" {
			t.Fatal("native typed Browse did not return full edit proof")
		}
		if originalIdentity != "" && originalIdentity != source.SourceServerIdentity {
			t.Fatal("the same native typed table changed identity")
		}
		originalIdentity = source.SourceServerIdentity
		request.SourceServerIdentity = source.SourceServerIdentity
		return result.NativeValues
	}
	expectValue := func(value protocol.NativeValue, nativeType, kind, exact string) {
		t.Helper()
		if value.Engine != "duckdb" || value.NativeType != nativeType || value.Kind != kind ||
			(kind == "null" && value.Value != nil) || (kind != "null" && (value.Value == nil || *value.Value != exact)) {
			t.Fatalf("typed value changed: %s want %s/%s", value.Kind, nativeType, kind)
		}
	}
	rows := browse()
	expectValue(rows[0][3], "VARCHAR", "text", "before\x00é")
	expectValue(rows[0][4], "BLOB", "binary", "")
	expectValue(rows[1][4], "BLOB", "null", "")
	preview := func() {
		t.Helper()
		result := callReviewedChanges(t, writer, "preview", request)
		if result.Type != "query.result" || len(result.Rows) == 0 || result.Rows[0][1] == nil ||
			!strings.Contains(*result.Rows[0][1], `system.main.encode("note")`) ||
			strings.Contains(*result.Rows[0][1], "before") {
			t.Fatal("typed preview did not retain its exact bound byte predicate", result.Category)
		}
	}
	update := request.Changes[0]
	zero, minDecimal := "0.00000000000000000000", "-999999999999999999.99999999999999999999"
	deletion := protocol.RowChange{Kind: "delete", Original: []protocol.CellValue{duckDBText("2"), duckDBText("2147483647"),
		{Kind: "null"}, duckDBText("same\x00original"), {Kind: "null"}, duckDBText(zero)}}
	request.Changes = []protocol.RowChange{update, deletion}
	preview()
	managedFixtureSQL(t, peer.conn, `UPDATE "typed rows" SET note='same'||chr(0)||'changed' WHERE id=2`)
	if failure := callReviewedChanges(t, writer, "apply", request); failure.Category != "conflict" ||
		failure.OutcomeUnknown || failure.SQLNotExecuted {
		t.Fatal("stale bytes after a NUL did not roll back the whole batch", failure.Category)
	}
	rows = browse()
	expectValue(rows[0][3], "VARCHAR", "text", "before\x00é")
	expectValue(rows[0][5], "DECIMAL(38,20)", "decimal", "999999999999999999.12345678901234567890")
	expectValue(rows[1][3], "VARCHAR", "text", "same\x00changed")

	deletion.Original[3] = duckDBText("same\x00changed")
	empty := ""
	insertion := protocol.RowChange{Kind: "insert", Values: []protocol.ColumnAssignment{
		{Column: "id", Value: duckDBText("3")}, {Column: "qty", Value: duckDBText("7")}, {Column: "flag", Value: duckDBText("false")},
		{Column: "note", Value: protocol.CellValue{Kind: "null"}}, {Column: "blob", Value: protocol.CellValue{Kind: "binary", Value: &empty}},
		{Column: "amount", Value: duckDBText(zero)}}}
	request.Changes = []protocol.RowChange{update, deletion, insertion}
	preview()
	if result := callReviewedChanges(t, writer, "apply", request); result.Type != "query.result" ||
		result.AppliedChangeCount == nil || *result.AppliedChangeCount != 3 {
		t.Fatal("exact native typed INSERT, UPDATE and DELETE did not commit", result.Category)
	}
	rows = browse()
	expectValue(rows[0][2], "BOOLEAN", "null", "")
	expectValue(rows[0][3], "VARCHAR", "text", "")
	expectValue(rows[0][4], "BLOB", "binary", "AP8=")
	expectValue(rows[0][5], "DECIMAL(38,20)", "decimal", minDecimal)
	expectValue(rows[1][2], "BOOLEAN", "boolean", "false")
	expectValue(rows[1][3], "VARCHAR", "null", "")
	expectValue(rows[1][4], "BLOB", "binary", "")

	request.Changes = []protocol.RowChange{{Kind: "update",
		Original: []protocol.CellValue{duckDBText("3"), duckDBText("7"), duckDBText("false"), {Kind: "null"},
			{Kind: "binary", Value: &empty}, duckDBText(zero)},
		Values: []protocol.ColumnAssignment{{Column: "note", Value: duckDBText("saved\x00tail")}}}}
	preview()
	lost := writer.reviewedChanges(ctx, protocol.Command{Type: "changes.apply", Changes: request}, func(command reviewedTxCommand) bool {
		return command == reviewedCommitCommand
	})
	if !lost.OutcomeUnknown || writer.conn.Ptr != nil {
		t.Fatal("typed writes did not retain unknown COMMIT and retire the original owner")
	}
	expectValue(browse()[1][3], "VARCHAR", "text", "saved\x00tail")
}

func TestDuckDBReviewedTypedRowsRequireSupportedDefinitions(t *testing.T) {
	writer, peer := openManagedChangesFixture(t)
	for _, fixture := range []struct{ name, sql string }{
		{"collated", "CREATE TABLE collated(id BIGINT PRIMARY KEY, v VARCHAR COLLATE nocase)"},
		{"unknown_default", "CREATE TABLE unknown_default(id BIGINT PRIMARY KEY,v DOUBLE DEFAULT random())"},
		{"random_default", "CREATE TABLE random_default(id BIGINT PRIMARY KEY,v INTEGER DEFAULT floor(random()*100))"},
		{"chained_generated", "CREATE TABLE chained_generated(id INTEGER PRIMARY KEY,n INTEGER AS (id+1),v INTEGER AS (n+1))"},
		{"expression_index", "CREATE TABLE expression_index(id INTEGER PRIMARY KEY,v VARCHAR); CREATE INDEX lower_v ON expression_index(lower(v))"},
		{"defaulted", "CREATE TABLE defaulted(id BIGINT PRIMARY KEY, v INTEGER DEFAULT 1)"},
		{"generated_column", "CREATE TABLE generated_column(id BIGINT PRIMARY KEY, v BIGINT GENERATED ALWAYS AS (id + 1))"},
		{"floating", "CREATE TABLE floating(id BIGINT PRIMARY KEY, v FLOAT)"},
		{"indexed_typed", "CREATE TABLE indexed_typed(id BIGINT PRIMARY KEY, v VARCHAR); CREATE INDEX typed_index ON indexed_typed(v)"},
		{"fk_source", "CREATE TABLE fk_target(id BIGINT PRIMARY KEY, v VARCHAR); CREATE TABLE fk_source(id BIGINT PRIMARY KEY, fk BIGINT REFERENCES fk_target(id), v VARCHAR)"},
		{"triggered_typed", "CREATE TABLE triggered_typed(id BIGINT PRIMARY KEY, v INTEGER); CREATE TABLE typed_audit(id BIGINT, v INTEGER); CREATE TRIGGER typed_trigger AFTER UPDATE ON triggered_typed FOR EACH STATEMENT INSERT INTO typed_audit VALUES (1, 2)"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			managedFixtureSQL(t, writer.conn, fixture.sql)
			want := fixture.name == "defaulted" || fixture.name == "generated_column" || fixture.name == "indexed_typed" || fixture.name == "fk_source"
			if proof := managedFixtureBrowse(t, peer, fixture.name).Source; (proof != nil) != want {
				t.Fatal("unexpected typed change provenance")
			}
		})
	}
	if proof := managedFixtureBrowse(t, peer, "fk_target").Source; proof == nil || proof.Columns[0].Editable {
		t.Fatal("the typed FK parent lost its original immutable key")
	}
	columns := []string{"id BIGINT PRIMARY KEY"}
	for i := 1; i < protocol.MaxDuckDBChangeColumns; i++ {
		columns = append(columns, "c"+strconv.Itoa(i)+" INTEGER")
	}
	managedFixtureSQL(t, writer.conn, "CREATE TABLE within_bound("+strings.Join(columns, ",")+")")
	if proof := managedFixtureBrowse(t, peer, "within_bound").Source; proof == nil || len(proof.Columns) != protocol.MaxDuckDBChangeColumns {
		t.Fatal("a native table at the typed column bound was refused")
	}
	managedFixtureSQL(t, writer.conn, "CREATE TABLE exceeds_bound("+strings.Join(columns, ",")+", excess BIGINT)")
	if proof := managedFixtureBrowse(t, peer, "exceeds_bound").Source; proof != nil {
		t.Fatal("a native table beyond the typed column bound was admitted")
	}
}
