//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"os"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func TestDuckDBFreshSampleRetainsOriginalBrowseAndExactValues(t *testing.T) {
	actor, owner := reviewedCreateOwners(t)
	ctx := t.Context()
	write := func(sql string) {
		t.Helper()
		var result db.Result
		defer db.DestroyResult(&result)
		if db.Query(actor.conn, sql, &result) != db.StateSuccess {
			t.Fatal("could not update the disposable fixture")
		}
	}
	write(`CREATE TABLE sampled(id BIGINT PRIMARY KEY, "exact""dec" DECIMAL(38,9), bytes BLOB, unsupported INTEGER[])`)
	write(`INSERT INTO sampled VALUES (3,9,'',NULL),(2,-12345678901234567890123456789.123456789,from_hex('00ff'),NULL),(1,NULL,NULL,NULL)`)
	write(`CREATE VIEW projected AS SELECT * FROM sampled`)
	browse := func(query, object, kind string) protocol.Command {
		return protocol.Command{Type: "catalog", RequestID: query, SessionID: "owner", QueryID: query, ResultValues: protocol.NativeResultValuesFormat,
			Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: object, ObjectKind: kind}}
	}
	sample := func(source, column string, limit int) protocol.Command {
		return protocol.Command{Type: "catalog", RequestID: "fresh", SessionID: "owner", QueryID: "fresh", ResultValues: protocol.NativeResultValuesFormat,
			Catalog: &protocol.CatalogRequest{Kind: protocol.DuckDBFreshSampleCatalogKind, Schema: "main", Object: "sampled", ObjectKind: "table",
				DuckDBProfileSample: &protocol.DuckDBProfileSampleRequest{SourceQueryID: source, Column: column, RowLimit: limit}}}
	}
	requireError := func(s *Session, command protocol.Command, category string) {
		t.Helper()
		if result := s.Catalog(ctx, command); result.Type != "error" || result.Category != category || !result.SQLNotExecuted {
			t.Fatalf("unexpected scope result: type %s, category %s, executed %v", result.Type, result.Category, !result.SQLNotExecuted)
		}
	}
	requireBrowse := func(query, object, kind string) {
		t.Helper()
		if result := owner.Catalog(ctx, browse(query, object, kind)); result.Type != "query.result" || result.NativeValues == nil {
			t.Fatalf("native %s browse was unavailable: %s", kind, result.Message)
		}
	}
	requireError(owner, sample("browse", "bytes", 2), "conflict")
	requireBrowse("browse", "sampled", "table")
	settings := connection(owner.selected)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	other, err := Open(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	requireError(other.(*Session), sample("browse", "bytes", 2), "conflict")
	requireError(actor, sample("browse", "bytes", 2), "capability")
	requireError(owner, sample("browse", "unsupported", 2), "capability")
	write(`INSERT INTO sampled VALUES (0,1.000000001,from_hex('ff00'),NULL)`)

	decimal := owner.Catalog(ctx, sample("browse", `exact"dec`, 3))
	if decimal.Type != "query.result" || len(decimal.Columns) != 1 || decimal.Columns[0].NativeType != "DECIMAL(38,9)" ||
		decimal.DisplayedRowCount != 3 || !decimal.Truncated || decimal.RowCount != 4 || decimal.NativeValues[1][0].Kind != "null" ||
		*decimal.NativeValues[0][0].Value != "1.000000001" || *decimal.NativeValues[2][0].Value != "-12345678901234567890123456789.123456789" {
		t.Fatalf("native decimal exactness/limit was lost: %s", decimal.Message)
	}
	binary := owner.Catalog(ctx, sample("browse", "bytes", 5))
	if binary.Type != "query.result" || len(binary.Columns) != 1 || binary.DisplayedRowCount != 4 || binary.Truncated ||
		binary.NativeValues[1][0].Kind != "null" || *binary.NativeValues[0][0].Value != "/wA=" ||
		*binary.NativeValues[2][0].Value != "AP8=" || *binary.NativeValues[3][0].Value != "" {
		t.Fatalf("native binary, null or empty value was lost: %s", binary.Message)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if r := owner.Catalog(cancelled, sample("browse", "bytes", 1)); r.Type != "error" || r.Category != "cancelled" || !r.Connected {
		t.Fatalf("cancelled read changed the original owner: %s", r.Message)
	}
	requireBrowse("view", "projected", "view")
	requireError(owner, sample("browse", "bytes", 2), "conflict")
	requireBrowse("new-browse", "sampled", "table")
	requireError(owner, sample("browse", "bytes", 2), "conflict")

	write(`DROP VIEW projected`)
	write(`DROP TABLE sampled`)
	write(`CREATE TABLE sampled(id BIGINT PRIMARY KEY, "exact""dec" DECIMAL(38,9), bytes BLOB, unsupported INTEGER[])`)
	requireError(owner, sample("new-browse", "bytes", 2), "conflict")
	requireBrowse("replacement", "sampled", "table")
	selected := owner.selected
	alternate, moved := selected+".alternate", selected+".moved"
	if err := Create(ctx, alternate); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(selected, moved); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Rename(moved, selected); err != nil {
			t.Error(err)
		}
	}()
	if err := os.Rename(alternate, selected); err != nil {
		t.Fatal(err)
	}
	if r := owner.Catalog(ctx, sample("replacement", "bytes", 1)); r.Type != "error" || r.Category != "conflict" || r.Connected {
		t.Fatalf("a different file at the selected path did not retire the sample owner: %s", r.Message)
	}
}
