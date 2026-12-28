//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	_ "github.com/duckdb/duckdb-go/v2"
)

func TestDuckDBFramedCatalogMetadataKeysPagesAndRetiresOriginalFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paged.duckdb")
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := t.Context()
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA capped"); err != nil {
		t.Fatal(err)
	}
	var declaration []string
	for index := range 1005 {
		declaration = append(declaration, fmt.Sprintf("c%04d INTEGER", 1004-index))
	}
	declaration[199], declaration[200] = `"é" VARCHAR DEFAULT 'NULL'`, `"é" VARCHAR`
	if _, err := tx.ExecContext(ctx, "CREATE TABLE wide("+strings.Join(declaration, ",")+")"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE VIEW visible_view AS SELECT * FROM wide;
		CREATE UNIQUE INDEX idx_a ON wide(c1004);
		CREATE INDEX idx_b ON wide(c1003,c1002);
		COMMENT ON INDEX idx_b IS 'NULL'`); err != nil {
		t.Fatal(err)
	}
	for index := range 10001 {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE TABLE capped.t%05d(id BIGINT)", index)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "selected.duckdb")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	defer input.Close()
	defer writer.Close()
	defer reader.Close()
	defer output.Close()
	ended := make(chan error, 1)
	go func() { ended <- run(input, output) }()
	replies := make(chan protocol.Response, 8)
	go func() {
		defer close(replies)
		decoder := json.NewDecoder(reader)
		for {
			var response protocol.Response
			if decoder.Decode(&response) != nil {
				return
			}
			select {
			case replies <- response:
			case <-t.Context().Done():
				return
			}
		}
	}()
	encoder := json.NewEncoder(writer)
	send := func(command protocol.Command) {
		t.Helper()
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	read := func() protocol.Response {
		t.Helper()
		select {
		case response := <-replies:
			return response
		case <-time.After(15 * time.Second):
			t.Fatal("DuckDB catalog metadata helper did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); !slices.Contains(reply.Capabilities, protocol.DuckDBCatalogMetadataCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBRelationMetadataCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBKeyMetadataCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBReadOnlySchemaWatchCapability) {
		t.Fatal("helper does not advertise its dedicated catalog scope")
	}
	connect := func(id, purpose string) protocol.Response {
		send(protocol.Command{Type: "connect", RequestID: id, Connection: &protocol.Connection{
			Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: alias},
			Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}, SessionPurpose: purpose,
		}})
		result := read()
		if result.Type != "connect.result" || result.RequestID != id {
			t.Fatalf("catalog owner refused: %s %s", result.Type, result.Category)
		}
		return result
	}
	first := connect("first", "")
	if !slices.Contains(first.Capabilities, protocol.CatalogMetadataCapability) ||
		!slices.Contains(first.Capabilities, protocol.DuckDBRelationMetadataCapability) ||
		!slices.Contains(first.Capabilities, protocol.DuckDBReadOnlySchemaWatchCapability) ||
		!slices.Contains(first.Capabilities, protocol.DuckDBKeyMetadataCapability) ||
		!slices.Contains(first.Capabilities, protocol.DuckDBCatalogMetadataCapability) ||
		slices.Contains(first.Capabilities, protocol.DuckDBValueSearchCapability) {
		t.Fatal("ordinary DuckDB owner lacks exactly scoped catalog admission")
	}
	second := connect("second", "")
	search := connect("search", protocol.DuckDBValueSearchPurpose)
	if slices.Contains(search.Capabilities, protocol.CatalogMetadataCapability) ||
		slices.Contains(search.Capabilities, protocol.DuckDBRelationMetadataCapability) ||
		slices.Contains(search.Capabilities, protocol.DuckDBReadOnlySchemaWatchCapability) ||
		slices.Contains(search.Capabilities, protocol.DuckDBCatalogMetadataCapability) {
		t.Fatal("dedicated search owner acquired general catalog observations")
	}
	newCommand := func(id, owner, kind string, request protocol.CatalogMetadataRequest) protocol.Command {
		return protocol.Command{Type: kind, RequestID: id, SessionID: owner, QueryID: id, CatalogMetadata: &request}
	}
	execute := func(command protocol.Command) protocol.Response {
		t.Helper()
		send(command)
		reply := read()
		if reply.Type == "query.started" {
			reply = read()
		}
		if reply.RequestID != command.RequestID || reply.QueryID != command.QueryID || reply.SessionID != command.SessionID {
			t.Fatal("catalog terminal lost original owner correlation")
		}
		return reply
	}
	watch := func(id, owner, selected string) protocol.Response {
		send(protocol.Command{Type: "connect", RequestID: id, Connection: &protocol.Connection{
			Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: selected},
			Policy:         &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true},
			SessionPurpose: protocol.DuckDBSchemaWatchPurpose, DuckDBSchemaWatchSource: owner,
		}})
		return read()
	}
	if watch("wrong-source", search.SessionID, alias).Type != "error" || watch("wrong-path", second.SessionID, path).Type != "error" {
		t.Fatal("schema observation accepted a dedicated source or different selected path")
	}
	source := connect("observe", "")
	observer := watch("attach", source.SessionID, alias)
	if observer.Type != "connect.result" || !slices.Equal(observer.Capabilities,
		[]string{"cancel", protocol.SchemaObservationCapability, protocol.DuckDBSchemaWatchCapability}) {
		t.Fatal("observer was not limited to polling")
	}
	poll := protocol.Command{Type: "monitor.schema", RequestID: "poll", SessionID: observer.SessionID, QueryID: "poll",
		SchemaObservation: &protocol.SchemaObservationRequest{Action: "poll", Tables: []protocol.SchemaObservationTable{{Schema: "capped", Name: "t00001"}}}}
	if r := execute(poll); r.SchemaObservation == nil || !r.SchemaObservation.Complete || r.SchemaObservation.SQL != "" {
		t.Fatal("read-only observer failed to verify a selected table")
	}
	send(protocol.Command{Type: "disconnect", RequestID: "retire", SessionID: source.SessionID})
	if read().Type != "disconnect.ack" {
		t.Fatal("cannot retire original read-only source")
	}
	poll.RequestID, poll.QueryID = "after-retire", "after-retire"
	if r := execute(poll); r.Type != "error" || r.Category != "conflict" || r.SchemaObservation != nil {
		t.Fatal("another local connection kept the old observation alive")
	}
	columns := protocol.CatalogRequest{Kind: "columns", Schema: "main", Object: "wide", ObjectKind: "table"}
	tables := protocol.CatalogRequest{Kind: "objects", Schema: "main", ObjectKind: "table"}
	batch := protocol.CatalogMetadataRequest{Selectors: []protocol.CatalogRequest{columns, tables}, PageSize: 200}
	command := newCommand("search-batch", search.SessionID, "catalog.batch", batch)
	if denied := execute(command); denied.Type != "error" || denied.Category != "capability" {
		t.Fatal("dedicated search owner used the ordinary batch route")
	}
	badSelector := columns
	badSelector.Kind, badSelector.ObjectKind = "indexes", "view"
	if denied := execute(newCommand("view", first.SessionID, "catalog.page", protocol.CatalogMetadataRequest{
		Selectors: []protocol.CatalogRequest{badSelector},
	})); denied.Type != "error" || denied.Category != "capability" {
		t.Fatal("ordinary DuckDB owner admitted unsupported metadata")
	}
	relations := protocol.CatalogMetadataRequest{PageSize: 1, Selectors: []protocol.CatalogRequest{
		{Kind: "objects", Schema: "main", ObjectKind: "view"},
		{Kind: "columns", Schema: "main", Object: "visible_view", ObjectKind: "view"},
		{Kind: "columns", Schema: "main", Object: "visible_view"},
		{Kind: "indexes", Schema: "main", Object: "wide", ObjectKind: "table"},
		{Kind: "search", Schema: "main", Search: "VISIBLE"},
		{Kind: "search", Schema: "capped", Search: "T0"},
	}}
	fresh := execute(newCommand("relations", first.SessionID, "catalog.batch", relations))
	if fresh.Type != "catalog.batch.result" || fresh.CatalogMetadata == nil || !fresh.CatalogMetadata.Valid() ||
		len(fresh.CatalogMetadata.Collections) != len(relations.Selectors) {
		t.Fatal("relation metadata batch refused")
	}
	var ids []string
	for i, name := range []string{"visible_view", "c1004", "c1004", "idx_a", "visible_view", "t00000"} {
		page := fresh.CatalogMetadata.Collections[i]
		if page.State != "complete" || len(page.Rows) != 1 || *page.Rows[0][0] != name || page.Consistency != "repeatableRead" {
			t.Fatal("missing or reordered relation in batch", i, page.State)
		}
		ids = append(ids, page.CaptureID)
	}
	indexes := fresh.CatalogMetadata.Collections[3]
	if indexes.NextCursor == "" || *indexes.Rows[0][3] != "true" || indexes.Rows[0][4] != nil {
		t.Fatal("wrong native index metadata")
	}
	nextIndex := protocol.CatalogMetadataRequest{Selectors: []protocol.CatalogRequest{relations.Selectors[3]}, Cursor: indexes.NextCursor}
	b := execute(newCommand("next-index", first.SessionID, "catalog.page", nextIndex)).CatalogMetadata
	if b == nil || b.Collections[0].CaptureID != indexes.CaptureID || len(b.Collections[0].Rows) != 1 ||
		*b.Collections[0].Rows[0][0] != "idx_b" || *b.Collections[0].Rows[0][4] != "NULL" {
		t.Fatal("index continuation lost identity or text NULL")
	}
	if r := execute(newCommand("close-relations", first.SessionID, "catalog.close", protocol.CatalogMetadataRequest{CaptureIDs: ids})); r.Type != "catalog.close.result" {
		t.Fatal("could not retire relation metadata batch")
	}
	reply := execute(newCommand("batch", first.SessionID, "catalog.batch", batch))
	if reply.Type != "catalog.batch.result" || reply.CatalogMetadata == nil || !reply.CatalogMetadata.Valid() ||
		len(reply.CatalogMetadata.Collections) != 2 {
		t.Fatalf("native batch is unavailable: %s %s %s", reply.Type, reply.Category, reply.Message)
	}
	firstPage, inventory := reply.CatalogMetadata.Collections[0], reply.CatalogMetadata.Collections[1]
	if firstPage.Consistency != "repeatableRead" || firstPage.State != "complete" || len(firstPage.Rows) != 200 ||
		firstPage.NextCursor == "" || *firstPage.Rows[0][0] != "c1004" || *firstPage.Rows[199][0] != "é" ||
		inventory.Consistency != "repeatableRead" || inventory.State != "complete" || len(inventory.Rows) != 1 ||
		*inventory.Rows[0][0] != "wide" {
		t.Fatal("native table/column batch changed shape, ordinal or bytes")
	}
	pageRequest := protocol.CatalogMetadataRequest{Selectors: []protocol.CatalogRequest{columns}, Cursor: firstPage.NextCursor, PageSize: 200}
	if foreign := execute(newCommand("foreign", second.SessionID, "catalog.page", pageRequest)); foreign.Type != "error" {
		t.Fatal("a different native owner resumed a retained catalog capture")
	}
	wrong := columns
	wrong.Object = "Wide"
	if wrongKey := execute(newCommand("wrong-key", first.SessionID, "catalog.page", protocol.CatalogMetadataRequest{
		Selectors: []protocol.CatalogRequest{wrong}, Cursor: firstPage.NextCursor,
	})); wrongKey.Type != "error" {
		t.Fatal("a differently spelled selector resumed catalog metadata")
	}
	allRows := append([][]*string{}, firstPage.Rows...)
	for index := 1; pageRequest.Cursor != ""; index++ {
		page := execute(newCommand(fmt.Sprintf("columns%d", index), first.SessionID, "catalog.page", pageRequest))
		if page.Type != "catalog.page.result" || page.CatalogMetadata == nil || len(page.CatalogMetadata.Collections) != 1 {
			t.Fatal("catalog continuation could not be read")
		}
		c := page.CatalogMetadata.Collections[0]
		if c.CaptureID != firstPage.CaptureID || c.ObservedAt != firstPage.ObservedAt || c.Consistency != firstPage.Consistency {
			t.Fatal("native continuation changed its original immutable snapshot")
		}
		allRows = append(allRows, c.Rows...)
		pageRequest.Cursor = c.NextCursor
	}
	if len(allRows) != 1005 || *allRows[200][0] != "é" || *allRows[1004][0] != "c0000" ||
		allRows[199][3] == nil || *allRows[199][3] != "'NULL'" || allRows[200][3] != nil {
		t.Fatal("ordered column names/defaults were changed or hit the old 1,000-row limit")
	}
	closed := execute(newCommand("close", first.SessionID, "catalog.close", protocol.CatalogMetadataRequest{CaptureIDs: []string{firstPage.CaptureID, inventory.CaptureID}}))
	if closed.Type != "catalog.close.result" || closed.CatalogMetadata == nil || !closed.CatalogMetadata.Closed {
		t.Fatalf("the original catalog capture was not released: %s %s %s", closed.Type, closed.Category, closed.Message)
	}
	pageRequest.Cursor = firstPage.NextCursor
	if expired := execute(newCommand("closed", first.SessionID, "catalog.page", pageRequest)); expired.Type != "error" {
		t.Fatal("a released DuckDB cursor remained readable")
	}
	capped := tables
	capped.Schema = "capped"
	capRequest := protocol.CatalogMetadataRequest{Selectors: []protocol.CatalogRequest{capped}, PageSize: 1000}
	capture := execute(newCommand("capped", first.SessionID, "catalog.page", capRequest))
	if capture.Type != "catalog.page.result" || capture.CatalogMetadata == nil {
		t.Fatal("bounded native table inventory unavailable")
	}
	capPage := capture.CatalogMetadata.Collections[0]
	count := 0
	for index := 1; ; index++ {
		if capPage.State != "partial" || !strings.Contains(capPage.Issue, "10,000") {
			t.Fatal("bounded DuckDB inventory was mislabeled as complete")
		}
		count += len(capPage.Rows)
		if capPage.NextCursor == "" {
			break
		}
		capRequest.Cursor = capPage.NextCursor
		capture = execute(newCommand(fmt.Sprintf("capped%d", index), first.SessionID, "catalog.page", capRequest))
		if capture.Type != "catalog.page.result" || capture.CatalogMetadata == nil {
			t.Fatal("bounded prefix could not be paged")
		}
		capPage = capture.CatalogMetadata.Collections[0]
	}
	if count != 10000 || *capPage.Rows[len(capPage.Rows)-1][0] != "t09999" {
		t.Fatal("bounded catalog prefix lost exact sorted names or count")
	}
	replacement := filepath.Join(t.TempDir(), "replacement.duckdb")
	if err := os.WriteFile(replacement, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement, alias); err != nil {
		t.Fatal(err)
	}
	if retired := execute(newCommand("retired", first.SessionID, "catalog.page", capRequest)); retired.Type != "error" ||
		retired.Category != "conflict" || retired.CatalogMetadata != nil || retired.Connected {
		t.Fatal("cached catalog cursor ignored replacement of the originally selected file")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if read().Type != "shutdown.ack" || <-ended != nil {
		t.Fatal("DuckDB paged catalog owner did not shut down")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("DuckDB catalog paging changed the selected file")
	}
}
