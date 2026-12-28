//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBReviewedScalarRowsPreserveExactValuesAndFenceStaleRows(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-scalar-rows-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Columns    []struct{ Kind, NativeType, Canonical, Replacement, Rejected string }
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Capability != protocol.DuckDBReviewedScalarRowsCapability || len(fixture.Columns) != 16 {
		t.Fatal("missing scalar row contract")
	}
	writer, peer := openManagedChangesFixture(t)
	request := &protocol.ChangesRequest{Schema: "main", Table: "exact_rows"}
	var definitions []string
	var inserted, replaced []protocol.CellValue
	var assignments []protocol.ColumnAssignment
	for i, c := range fixture.Columns {
		if duckscalar.NativeType(c.Kind) != c.NativeType || !duckscalar.Extended(c.NativeType) {
			t.Fatal("unexpected mapping for", c.Kind)
		}
		definition := quoteCatalogIdentifier(c.Kind) + " " + c.NativeType
		if i == 0 {
			definition += " PRIMARY KEY"
		}
		definitions = append(definitions, definition)
		request.Columns = append(request.Columns, protocol.SnapshotColumn{Name: c.Kind, Engine: "duckdb", NativeType: c.NativeType})
		assignments = append(assignments, protocol.ColumnAssignment{Column: c.Kind, Value: duckDBText(c.Canonical)})
		inserted = append(inserted, duckDBText(c.Canonical))
		replaced = append(replaced, duckDBText(c.Replacement))
	}
	managedFixtureSQL(t, writer.conn, "CREATE TABLE exact_rows ("+strings.Join(definitions, ", ")+")")
	initial := managedFixtureBrowse(t, peer, request.Table)
	if initial.Source == nil || len(initial.Source.Columns) != 16 {
		t.Fatal("missing extended scalar source")
	}
	request.Changes = []protocol.RowChange{{Kind: "insert", Values: assignments}}
	if request.Valid() {
		t.Fatal("unbound source admitted")
	}
	request.SourceServerIdentity = initial.Source.SourceServerIdentity
	if !request.Valid() {
		t.Fatal("canonical row refused")
	}
	for i, c := range fixture.Columns {
		assignments[i].Value = duckDBText(c.Rejected)
		if request.Valid() {
			t.Fatal("out-of-domain input accepted for", c.NativeType)
		}
		assignments[i].Value = inserted[i]
	}
	commit := func() {
		t.Helper()
		if !request.Valid() {
			t.Fatal("reviewed row invalid")
		}
		if result := callReviewedChanges(t, writer, "preview", request); result.Type != "query.result" || len(result.Rows) != 1 {
			t.Fatal("preview failed", result.Category)
		}
		if result := callReviewedChanges(t, writer, "apply", request); result.Type != "query.result" || result.AppliedChangeCount == nil || *result.AppliedChangeCount != 1 {
			t.Fatal("commit failed", result.Category)
		}
	}
	verify := func(expected []protocol.CellValue) {
		t.Helper()
		rows := managedFixtureBrowse(t, peer, request.Table).NativeValues
		if len(rows) != 1 || len(rows[0]) != len(expected) {
			t.Fatal("wrong committed row count or width")
		}
		for i, v := range rows[0] {
			typ := fixture.Columns[i].NativeType
			if v.NativeType != typ || v.Engine != "duckdb" || v.Kind != duckscalar.ValueKind(typ) || v.Value == nil || *v.Value != *expected[i].Value {
				t.Fatal("lossy native readback for", typ)
			}
		}
	}
	commit()
	verify(inserted)
	replaced[0] = inserted[0]
	for i := range assignments {
		assignments[i].Value = replaced[i]
	}
	request.Changes = []protocol.RowChange{{Kind: "update", Original: inserted, Values: assignments[1:]}}
	commit()
	verify(replaced)
	request.Changes = []protocol.RowChange{{Kind: "delete", Original: inserted}}
	if preview := callReviewedChanges(t, writer, "preview", request); preview.Type != "query.result" {
		t.Fatal("stale row preview unavailable", preview.Category)
	}
	if stale := callReviewedChanges(t, writer, "apply", request); stale.Category != "conflict" || stale.OutcomeUnknown {
		t.Fatal("stale delete not refused", stale.Category)
	}
	verify(replaced)
	request.Changes[0].Original = replaced
	commit()
	if rows := managedFixtureBrowse(t, peer, request.Table).NativeValues; len(rows) != 0 {
		t.Fatal("delete did not clear the row")
	}
}
