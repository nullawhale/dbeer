//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBIncomingRelationsOriginalOwnerCompositeAndLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "incoming.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fixture.Close() })
	seed := func(statement string) {
		t.Helper()
		if _, err := fixture.ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("fixture statement failed: %v", err)
		}
	}
	seed(`CREATE TABLE "Parent Record"("Key A" BIGINT, "Key B" DECIMAL(38,9), PRIMARY KEY("Key B","Key A"))`)
	seed(`CREATE TABLE "Child Record"("row" BIGINT PRIMARY KEY, "Ref A" BIGINT, "Ref B" DECIMAL(38,9),
		FOREIGN KEY("ref b","ref a") REFERENCES "parent record"("key b","key a"))`)
	seed(`INSERT INTO "Parent Record" VALUES
		(-9223372036854775808,12345678901234567890123456789.123456789),
		(9223372036854775807,12345678901234567890123456789.123456789)`)
	seed(`INSERT INTO "Child Record" VALUES
		(10,-9223372036854775808,12345678901234567890123456789.123456789),
		(11,9223372036854775807,12345678901234567890123456789.123456789),
		(12,NULL,12345678901234567890123456789.123456789)`)
	seed(`CREATE TABLE "Label Parent"("Name" VARCHAR COLLATE NOCASE PRIMARY KEY)`)
	seed(`CREATE TABLE "Label Child"("id" INTEGER PRIMARY KEY, "Reference" VARCHAR COLLATE NOCASE REFERENCES "label parent"("name"))`)
	seed(`INSERT INTO "Label Parent" VALUES ('Cafe')`)
	if _, err := fixture.ExecContext(t.Context(), `INSERT INTO "Label Child" VALUES (0,'CAFE')`); err == nil {
		t.Fatal("native FK collation matched different bytes; exact text discovery needs a narrower scope")
	}
	seed(`INSERT INTO "Label Child" VALUES (1,'Cafe')`)
	seed(`CREATE TABLE "Blob Parent"("Payload" BLOB PRIMARY KEY)`)
	seed(`CREATE TABLE "Blob Child"("id" INTEGER PRIMARY KEY, "Bytes" BLOB REFERENCES "blob parent"("payload"))`)
	seed(`INSERT INTO "Blob Parent" VALUES (from_hex('00ff'))`)
	seed(`INSERT INTO "Blob Child" VALUES (0,from_hex('00ff'))`)
	seed(`CREATE TABLE "Limited"(id INT PRIMARY KEY)`)
	for i := 0; i < duckDBIncomingSourceLimit+1; i++ {
		seed(fmt.Sprintf(`CREATE TABLE candidate%02d(id INT PRIMARY KEY, ref INT REFERENCES "Limited"(id))`, i))
	}
	seed(`CREATE TABLE Unsupported(id DATE PRIMARY KEY)`)
	seed(`CREATE TABLE UnsupportedChild(id INT PRIMARY KEY, ref DATE REFERENCES Unsupported(id))`)
	seed(`CREATE TABLE "Keyless Parent"(id INT PRIMARY KEY)`)
	seed(`CREATE TABLE "Keyless Child"(ref INT REFERENCES "keyless parent"(id))`)
	seed(`CREATE TABLE "Self"(id INT PRIMARY KEY, previous INT REFERENCES "self"(id))`)
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	owner, peer := open(t, path), open(t, path)
	browse := func(target, query string, filters ...protocol.CatalogFilter) protocol.Response {
		return owner.Catalog(t.Context(), protocol.Command{Type: "catalog", RequestID: query, QueryID: query,
			SessionID: "browse-owner", ResultValues: protocol.NativeResultValuesFormat,
			Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", ObjectKind: "table", Object: target, Filters: filters}})
	}
	incoming := func(on *Session, table, query string) protocol.Response {
		return on.Catalog(t.Context(), protocol.Command{Type: "catalog", RequestID: "lookup", QueryID: "lookup", SessionID: "browse-owner",
			Catalog: &protocol.CatalogRequest{Kind: protocol.DuckDBIncomingRelationsCatalogKind, Schema: "main", ObjectKind: "table",
				Object: table, DuckDBIncomingSourceQueryID: query}})
	}
	requireComplete := func(table, query string, mappings int) protocol.Response {
		t.Helper()
		if result := browse(table, query); result.Type != "query.result" || result.NativeValues == nil {
			t.Fatalf("native Browse failed: %s", result.Message)
		}
		result := incoming(owner, table, query)
		if result.Type != "query.result" || !result.Connected || result.Truncated || len(result.Rows) != mappings || result.SessionID != "browse-owner" {
			t.Fatalf("native incoming failed: type=%s category=%s notice=%s rows=%d", result.Type, result.Category, result.DisplayNotice, len(result.Rows))
		}
		return result
	}
	if result := incoming(owner, "Parent Record", "not-browsed"); result.Type != "error" || result.Category != "conflict" {
		t.Fatal("a metadata-only owner fabricated a source Browse")
	}
	got := requireComplete("Parent Record", "composite", 2)
	if *got.Rows[0][1] != "Child Record" || *got.Rows[0][5] != "Ref B" || *got.Rows[0][6] != "Key B" || *got.Rows[0][7] != "1" ||
		*got.Rows[1][5] != "Ref A" || *got.Rows[1][6] != "Key A" || *got.Rows[1][7] != "2" {
		t.Fatal("the native composite order or exact catalog identifiers changed")
	}
	for _, denied := range []protocol.Response{incoming(peer, "Parent Record", "composite"), incoming(owner, "parent record", "composite")} {
		if denied.Type != "error" || denied.Category != "conflict" {
			t.Fatal("another owner or alias inherited the captured parent Browse")
		}
	}
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	catalog := protocol.CatalogRequest{Kind: protocol.DuckDBIncomingRelationsCatalogKind, Schema: "main", ObjectKind: "table",
		Object: "Parent Record", DuckDBIncomingSourceQueryID: "composite"}
	refused := owner.Catalog(cancelled, protocol.Command{Type: "catalog", RequestID: "cancelled", QueryID: "cancelled",
		SessionID: "browse-owner", Catalog: &catalog})
	if refused.Type != "error" || refused.Category != "cancelled" || !refused.Connected {
		t.Fatal("cancelled incoming discovery changed the original read owner")
	}
	number, decimal := "-9223372036854775808", "12345678901234567890123456789.123456789"
	got = browse("Child Record", "child", protocol.CatalogFilter{Column: "Ref B", Operator: "eq", Value: &decimal},
		protocol.CatalogFilter{Column: "Ref A", Operator: "eq", Value: &number})
	if got.Type != "query.result" || len(got.Rows) != 1 || *got.Rows[0][0] != "10" {
		t.Fatal("exact bound composite conditions missed or widened the native child match")
	}
	if stale := incoming(owner, "Parent Record", "composite"); stale.Type != "error" || stale.Category != "conflict" {
		t.Fatal("a newer Browse did not revoke the previous native source")
	}
	requireComplete("Label Parent", "labels", 1)
	label := "Cafe"
	got = browse("Label Child", "label-child", protocol.CatalogFilter{Column: "Reference", Operator: "eq", Value: &label})
	if got.Type != "query.result" || len(got.Rows) != 1 || *got.Rows[0][0] != "1" {
		t.Fatal("native exact text equality did not agree with the declared FK")
	}
	requireComplete("Blob Parent", "blob", 1)
	binary := "AP8="
	got = browse("Blob Child", "blob-child", protocol.CatalogFilter{Column: "Bytes", Operator: "eq", Value: &binary})
	if got.Type != "query.result" || len(got.Rows) != 1 || *got.Rows[0][0] != "0" {
		t.Fatal("bound binary FK value did not select the native child")
	}
	requireComplete("Self", "self", 1)
	for _, test := range []struct {
		table, query string
		count        int
	}{{"Limited", "limit", duckDBIncomingSourceLimit}, {"Unsupported", "unsupported", 0}, {"Keyless Parent", "keyless", 0}} {
		browse(test.table, test.query)
		finite := incoming(owner, test.table, test.query)
		if finite.Type != "query.result" || !finite.Truncated || finite.DisplayNotice == "" || len(finite.Rows) != test.count {
			t.Fatalf("unsupported or capped scope was presented as complete: %s", test.table)
		}
	}

	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	if wrongMode, err := Open(t.Context(), settings); err == nil {
		wrongMode.Close()
		t.Fatal("another native session obtained write access beside the original read-only owner")
	}

	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("incoming discovery or child Browse changed the selected file", err)
	}
	moved := path + ".moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if result := incoming(owner, "Keyless Parent", "keyless"); result.Type != "error" || result.Category != "conflict" || result.Connected {
		t.Fatal("a same-path replacement inherited the original Browse")
	}
}
