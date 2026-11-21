//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"dbeer/helper/internal/exportfile"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBManagedSchemaObserverNativeIsolationAndExactScope(t *testing.T) {
	writer, observer := reviewedCreateOwners(t)
	ctx := t.Context()
	start := func() {
		t.Helper()
		if !runReadTransactionCommand(ctx, observer.conn, "BEGIN TRANSACTION READ ONLY") {
			t.Fatal("could not establish native readonly observation")
		}
	}
	stop := func() {
		t.Helper()
		if !runReadTransactionCommand(ctx, observer.conn, "ROLLBACK") {
			t.Fatal("could not settle native readonly observation")
		}
	}
	exact := func() [][]any {
		t.Helper()
		_, rows, err := observer.catalogQuery(ctx, visibleCatalogRelations+`
			SELECT database_oid, schema_oid, oid, sql FROM visible_relations
			WHERE schema_name = ? AND name = ? AND kind = 'table'`, "main", "café")
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	reviewedCreate := func(name, operation string) {
		t.Helper()
		var store tableedit.Store
		_, apply := reviewedCreateFixture(t, &store, writer, name, operation)
		result, err := store.Apply(ctx, writer, apply)
		if err != nil || result.Outcome == nil || result.Outcome.State != "applied" {
			t.Fatalf("reviewed creation did not commit: %v", err)
		}
	}
	start()
	if runReadTransactionCommand(ctx, observer.conn, "CREATE TABLE main.unapproved(id BIGINT)") {
		t.Fatal("native observer was able to write")
	}
	stop()
	start()
	if rows := exact(); len(rows) != 0 {
		t.Fatal("absent selected name already exists")
	}
	stop()
	reviewedCreate("café", "other")
	start()
	if rows := exact(); len(rows) != 0 {
		t.Fatal("canonically equivalent but byte-distinct name changed the selected observation")
	}
	reviewedCreate("café", "selected")
	if rows := exact(); len(rows) != 0 {
		t.Fatal("a committed writer changed an already-started readonly observation")
	}
	stop()
	start()
	first := exact()
	if len(first) != 1 || len(first[0]) != 4 || first[0][3] == nil {
		t.Fatal("a new readonly observation missed the selected reviewed creation")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := observer.catalogQuery(cancelled, "SELECT 'never'"); err == nil {
		t.Fatal("cancelled native catalog probe executed")
	}
	stop()
	start()
	if rows := exact(); !reflect.DeepEqual(rows, first) {
		t.Fatal("cancelled observer changed committed catalog identity")
	}
	stop()
}

func TestDuckDBSchemaWatchDoesNotAttachToAnotherManagedFile(t *testing.T) {
	_, original := reviewedCreateOwners(t)
	_, replacement := reviewedCreateOwners(t)
	alias := filepath.Join(t.TempDir(), "selection.duckdb")
	if err := os.Symlink(original.selected, alias); err != nil {
		t.Fatal(err)
	}
	settings := connection(alias)
	settings.SessionPurpose = protocol.DuckDBSchemaWatchPurpose
	settings.DuckDBSchemaWatchSource = "original"
	settings.DuckDBSchemaWatchIdentity = original.DuckDBManagedSchemaWatchIdentity()
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}
	first, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	watch := first.(*Session)
	if watch.SupportsDuckDBTypedParameters() || watch.SupportsDuckDBCatalogMetadata() || watch.SupportsDuckDBBrowseFilters() ||
		watch.SupportsDuckDBRunToFile() || watch.SupportsDuckDBParquetRunToFile() {
		t.Fatal("observer inherited an ordinary native read route")
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(alias))
	if err != nil {
		t.Fatal(err)
	}
	exportPath := filepath.Join(folder, "watch.parquet")
	destination, err := exportfile.CaptureDestination(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	output := protocol.ExportRequest{Format: "parquet", Path: exportPath, Destination: &destination}
	reply := watch.ExecuteToParquet(t.Context(), protocol.Command{Type: "execute", SQL: "SELECT 1::BIGINT AS id",
		ResultValues: protocol.NativeResultValuesFormat, Authorization: "internal-probe", Export: &output}, nil)
	if reply.Type != "error" || !reply.SQLNotExecuted || reply.ExportPublication != "notPublished" {
		t.Fatal("direct adapter admitted the observer's Parquet export")
	}
	if _, err := os.Lstat(exportPath); !os.IsNotExist(err) {
		t.Fatal("direct observer export modified the destination")
	}
	command := protocol.Command{Type: "monitor.schema", SchemaObservation: &protocol.SchemaObservationRequest{
		Action: "poll", Tables: []protocol.SchemaObservationTable{{Schema: "main", Name: "missing"}},
	}}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if reply := watch.ObserveSchema(stopped, command); reply.Type != "error" || reply.Category != "cancelled" || !reply.Connected {
		t.Fatal("cancelled scoped poll did not retain the idle original observer")
	}
	if reply := watch.ObserveSchema(t.Context(), command); reply.SchemaObservation == nil || !reply.SchemaObservation.Complete {
		t.Fatal("a stopped poll prevented one fresh original-owner poll")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement.selected, alias); err != nil {
		t.Fatal(err)
	}
	if second, err := Open(t.Context(), settings); err == nil || second != nil {
		t.Fatal("a previously authorized source attached to another already-open managed file")
	}
	if reply := watch.ObserveSchema(t.Context(), command); reply.Type != "error" || reply.Category != "conflict" || reply.Connected {
		t.Fatal("the original observer published metadata after file replacement")
	}
}
