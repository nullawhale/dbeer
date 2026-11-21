//go:build cgo && darwin && arm64

package duckdb

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func seedIndexCatalog(t *testing.T, path string) {
	t.Helper()
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	writer, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	queries := []string{
		`CREATE TABLE main.accounts(id BIGINT PRIMARY KEY, balance BIGINT)`,
		`INSERT INTO main.accounts VALUES (1, -9223372036854775808), (2, NULL)`,
		`CREATE INDEX "balance index" ON main.accounts (balance)`,
		`CREATE UNIQUE INDEX "balance offset" ON main.accounts ((balance % 7))`,
		`CREATE SCHEMA archive`,
		`CREATE TABLE archive.accounts(id BIGINT PRIMARY KEY, balance BIGINT)`,
		`CREATE INDEX unrelated ON archive.accounts (balance)`,
		`CREATE VIEW main.account_view AS SELECT * FROM main.accounts`,
	}
	for index, query := range queries {
		var result db.Result
		state := db.Query(writer.(*Session).conn, query, &result)
		db.DestroyResult(&result)
		if state != db.StateSuccess {
			t.Fatalf("could not seed index metadata (statement %d)", index)
		}
	}
}

func TestDuckDBCatalogIndexesKeepNativeDefinitionsAndTableIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index metadata.duckdb")
	seedIndexCatalog(t, path)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	physical, err := Open(t.Context(), connection(path))
	if err != nil {
		t.Fatal(err)
	}
	defer physical.Close()
	physicalSession := physical.(*Session)
	if !physicalSession.SupportsDuckDBIndexCatalog() {
		t.Fatal("ordinary native owner did not negotiate indexes")
	}
	request := protocol.CatalogRequest{Kind: "indexes", Schema: "main", Object: "accounts", ObjectKind: "table"}
	command := protocol.Command{Type: "catalog", SessionID: "catalog", RequestID: "indexes", QueryID: "indexes", Catalog: &request}
	main := physicalSession.Catalog(t.Context(), command)
	if main.Type != "query.result" || main.DisplayedRowCount != 2 || main.Truncated || main.Rows[0][0] == nil ||
		*main.Rows[0][0] != "balance index" || main.Rows[0][2] == nil || !strings.Contains(*main.Rows[0][2], "balance") ||
		main.Rows[0][3] == nil || *main.Rows[0][3] != "false" || main.Rows[1][0] == nil || *main.Rows[1][0] != "balance offset" ||
		main.Rows[1][2] == nil || !strings.Contains(*main.Rows[1][2], "% 7") || main.Rows[1][3] == nil || *main.Rows[1][3] != "true" {
		t.Fatal("native secondary index, unique flag or expression definition unavailable")
	}
	if main.Rows[0][1] == nil || main.Rows[1][1] == nil || *main.Rows[0][1] == *main.Rows[1][1] {
		t.Fatal("live index identities were not distinct")
	}
	request.Schema = "archive"
	archived := physicalSession.Catalog(t.Context(), command)
	if archived.Type != "query.result" || archived.DisplayedRowCount != 1 || archived.Rows[0][0] == nil || *archived.Rows[0][0] != "unrelated" {
		t.Fatal("another schema's same-name table was mixed into the index catalog")
	}
	request.Schema, request.Object, request.ObjectKind = "main", "account_view", "view"
	if result := physicalSession.Catalog(t.Context(), command); result.Type != "error" {
		t.Fatal("index metadata unexpectedly accepted a view")
	}
	if latest, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(latest, original) {
		t.Fatal("index metadata changed the selected file", err)
	}
}
