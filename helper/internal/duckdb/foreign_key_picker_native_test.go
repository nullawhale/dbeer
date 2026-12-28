//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBForeignKeyPickerRetainsOriginalBrowseLease(t *testing.T) {
	owner, peer := openManagedChangesFixture(t)
	managedFixtureSQL(t, owner.conn, reviewedForeignKeyFixtureSQL)
	const session, sourceQuery = "original-owner", "child-browse"
	child := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", SessionID: session, QueryID: sourceQuery,
		ResultValues: protocol.NativeResultValuesFormat,
		Catalog:      &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "Child", ObjectKind: "table"}})
	lease := owner.loadedBrowse
	if child.Source == nil || lease == nil || lease.sourceIdentity != child.Source.SourceServerIdentity {
		t.Fatal("the original child Browse did not issue picker provenance", child.Category)
	}
	request := protocol.CatalogRequest{Kind: protocol.DuckDBForeignKeyPickerCatalogKind, Schema: "main", Object: "Parent",
		ObjectKind: "table", DuckDBForeignKeyPickerSourceQueryID: sourceQuery}
	command := protocol.Command{Type: "catalog", SessionID: session, QueryID: "picker", ResultValues: protocol.NativeResultValuesFormat, Catalog: &request}
	expect := func(count int) protocol.Response {
		t.Helper()
		result := owner.Catalog(t.Context(), command)
		if result.Type != "query.result" || result.Source != nil || len(result.Rows) != count || owner.loadedBrowse != lease {
			t.Fatal("picker did not return scoped parent keys and preserve the original Browse", result.Category, result.Message)
		}
		return result
	}
	expect(2)
	key := "-9223372036854775808"
	request.FilterExpression = &protocol.CatalogFilterExpression{Kind: "condition",
		Condition: &protocol.CatalogFilter{Column: "Native Key", Operator: "eq", Value: &key}}
	result := expect(1)
	if result.Rows[0][0] == nil || *result.Rows[0][0] != key {
		t.Fatal("native picker did not preserve the exact BIGINT key")
	}
	request.FilterExpression.Condition.Column = "native key"
	if result := owner.Catalog(t.Context(), command); result.Category != "conflict" || owner.loadedBrowse != lease {
		t.Fatal("the picker accepted an alias or disturbed the original lease")
	}
	request.FilterExpression = nil
	if result := peer.Catalog(t.Context(), command); result.Category != "conflict" {
		t.Fatal("a different managed owner borrowed the child Browse")
	}
	sample := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", SessionID: session, QueryID: "child-sample",
		ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
			Kind: protocol.DuckDBFreshSampleCatalogKind, Schema: "main", Object: "Child", ObjectKind: "table",
			DuckDBProfileSample: &protocol.DuckDBProfileSampleRequest{SourceQueryID: sourceQuery, Column: "row_id", RowLimit: 10},
		}})
	if sample.Type != "query.result" || len(sample.Rows) != 3 || owner.loadedBrowse != lease {
		t.Fatal("the original child sample became unavailable after choosing a related record", sample.Category)
	}
}
