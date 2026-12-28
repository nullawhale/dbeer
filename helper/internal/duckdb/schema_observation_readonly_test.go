//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/catalogmetadata"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBReadOnlySchemaWatchExactLeaseAndKeyPages(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-readonly-schema-watch-v1.json")
	var fixture struct {
		SourceCapability, KeyCapability string
		Source, Observer, Batch, Poll   json.RawMessage
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || fixture.SourceCapability != protocol.DuckDBReadOnlySchemaWatchCapability ||
		fixture.KeyCapability != protocol.DuckDBKeyMetadataCapability {
		t.Fatal("missing paired capabilities")
	}
	parse := func(message json.RawMessage) protocol.Command {
		t.Helper()
		c, err := protocol.ParseCommand(message)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	path := fixedFixture(t, `CREATE TABLE other(id INTEGER UNIQUE, code INTEGER, PRIMARY KEY(code,id));
		CREATE TABLE items(id INTEGER PRIMARY KEY, ref INTEGER, code INTEGER,
			FOREIGN KEY(code,ref) REFERENCES OTHER(CODE,id), FOREIGN KEY(id) REFERENCES other(id))`)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c := parse(fixture.Source)
	c.Connection.DuckDB.Path = path
	physical, err := Open(t.Context(), *c.Connection)
	if err != nil {
		t.Fatal(err)
	}
	defer physical.Close()
	source := physical.(*Session)
	peer := open(t, path)
	observation := parse(fixture.Observer)
	settings := observation.Connection
	settings.DuckDB.Path = path
	if settings.DuckDBSchemaWatchIdentity != "" || settings.DuckDBSchemaWatchSource != "original-service" {
		t.Fatal("untrusted lease")
	}
	if owner, err := Open(t.Context(), *settings); err == nil || owner != nil {
		t.Fatal("opened without internal owner proof")
	}
	settings.DuckDBSchemaWatchIdentity = source.DuckDBReadOnlySchemaWatchIdentity()
	if settings.DuckDBSchemaWatchIdentity == "" || peer.DuckDBReadOnlySchemaWatchIdentity() == settings.DuckDBSchemaWatchIdentity {
		t.Fatal("local owner binding missing")
	}
	watch, err := Open(t.Context(), *settings)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	reader := watch.(*Session)
	if !reader.SupportsDuckDBSchemaWatch() || reader.SupportsDuckDBCatalogMetadata() || reader.SupportsDuckDBExactBrowse() ||
		reader.SupportsDuckDBLocalMonitor() || reader.DuckDBReadOnlySchemaWatchIdentity() != "" ||
		reader.SupportsDuckDBCompletion() || reader.SupportsDuckDBRunToFile() || reader.SupportsDuckDBBrowseFilters() {
		t.Fatal("observer inherited another read route")
	}
	poll := parse(fixture.Poll)
	first := reader.ObserveSchema(t.Context(), poll)
	if first.SchemaObservation == nil || !first.SchemaObservation.Complete || !first.SchemaObservation.Valid() {
		t.Fatal("exact incoming watch failed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if r := reader.ObserveSchema(ctx, poll); r.Category != "cancelled" || r.SchemaObservation != nil || !r.Connected {
		t.Fatal("cancelled poll published evidence")
	}
	if r := reader.ObserveSchema(t.Context(), poll); r.SchemaObservation == nil || r.SchemaObservation.Revision != first.SchemaObservation.Revision {
		t.Fatal("cancelled poll changed the local snapshot")
	}
	var store catalogmetadata.Store
	defer store.Close()
	batch := parse(fixture.Batch)
	reply, err := store.Execute(t.Context(), source, batch)
	if err != nil || reply == nil || !reply.Valid() || len(reply.Collections) != 2 ||
		reply.Collections[0].State != "complete" || reply.Collections[0].NextCursor == "" {
		t.Fatal("unavailable key collections")
	}
	fk := reply.Collections[1]
	if fk.NextCursor == "" || len(fk.Rows) != 2 || *fk.Rows[0][2] != "other" || *fk.Rows[0][3] != "code" || *fk.Rows[0][5] != "1" ||
		*fk.Rows[1][3] != "ref" || *fk.Rows[1][4] != "id" || *fk.Rows[1][5] != "2" {
		t.Fatal("ordered composite FK did not stay together on the first page")
	}
	next := protocol.Command{Type: "catalog.page", CatalogMetadata: &protocol.CatalogMetadataRequest{Selectors: batch.CatalogMetadata.Selectors[1:], PageSize: 1, Cursor: fk.NextCursor}}
	page, err := store.Execute(t.Context(), source, next)
	if err != nil || page == nil || !page.Valid() || len(page.Collections[0].Rows) != 1 || *page.Collections[0].Rows[0][3] != "id" ||
		*page.Collections[0].Rows[0][4] != "id" || *page.Collections[0].Rows[0][5] != "1" || page.Collections[0].NextCursor != "" {
		t.Fatal("FK continuation reordered")
	}
	source.Close()
	if r := reader.ObserveSchema(t.Context(), poll); r.Category != "conflict" || r.Connected || r.SchemaObservation != nil {
		t.Fatal("other owners retained an obsolete observer")
	}
	if _, err := Open(t.Context(), *settings); err == nil {
		t.Fatal("retired proof reattached")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(data, after) {
		t.Fatal("observer modified database")
	}
}

func TestDuckDBSchemaWatchIncludesOnlyIncomingEdgesOfSelectedTarget(t *testing.T) {
	writer, source := reviewedCreateOwners(t)
	change := func(sql string) {
		t.Helper()
		if !runReadTransactionCommand(t.Context(), writer.conn, sql) {
			t.Fatal("fixture update failed")
		}
	}
	change("CREATE TABLE parent(id INTEGER PRIMARY KEY)")
	change("CREATE TABLE unrelated(id INTEGER PRIMARY KEY)")
	target := connection(source.selected)
	target.Policy = &protocol.ExecutionPolicy{ReadOnly: true, Environment: "development"}
	target.SessionPurpose = protocol.DuckDBSchemaWatchPurpose
	target.DuckDBSchemaWatchSource = "original-service"
	target.DuckDBSchemaWatchIdentity = source.DuckDBManagedSchemaWatchIdentity()
	observer, err := Open(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	poll := func() string {
		t.Helper()
		r := observer.(*Session).ObserveSchema(t.Context(), protocol.Command{Type: "monitor.schema", SchemaObservation: &protocol.SchemaObservationRequest{
			Action: "poll", Tables: []protocol.SchemaObservationTable{{Schema: "main", Name: "parent"}},
		}})
		if r.SchemaObservation == nil || !r.SchemaObservation.Complete {
			t.Fatal("selected table observation failed")
		}
		return r.SchemaObservation.Revision
	}
	before := poll()
	change("CREATE TABLE child_1(ref INTEGER REFERENCES unrelated(id))")
	if poll() != before {
		t.Fatal("unselected edge invalidated watch")
	}
	change("CREATE TABLE child_2(ref INTEGER REFERENCES PARENT(ID))")
	if poll() == before {
		t.Fatal("incoming edge omitted from watch")
	}
}
