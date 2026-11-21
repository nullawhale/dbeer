//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	_ "github.com/duckdb/duckdb-go/v2"
)

func TestDuckDBFramedFilteredBrowseIsScopedRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "filtered.duckdb")
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.ExecContext(t.Context(), `CREATE TABLE choices(id BIGINT PRIMARY KEY, v VARCHAR, b BLOB);
		INSERT INTO choices VALUES (1,'NULL',from_hex('00ff')), (2,NULL,NULL), (3,'null',from_hex('00fe')); CHECKPOINT`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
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
		case <-time.After(5 * time.Second):
			t.Fatal("filtered Browse helper did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBBrowseFiltersCapability) {
		t.Fatal("native helper did not advertise filtered Browse")
	}
	send(protocol.Command{Type: "connect", RequestID: "connect", Connection: &protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path}}})
	owner := read()
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.DuckDBBrowseFiltersCapability) ||
		!slices.Contains(owner.Capabilities, protocol.BrowseFilterTreeCapability) || slices.Contains(owner.Capabilities, protocol.QueryParametersCapability) {
		t.Fatal("exact native Browse capability drifted into generic parameter admission")
	}
	wantText, wantBytes := "NULL", "AP8="
	expression := protocol.CatalogFilterExpression{Kind: "and", Children: []protocol.CatalogFilterExpression{
		{Kind: "condition", Condition: &protocol.CatalogFilter{Column: "v", Operator: "eq", Value: &wantText}},
		{Kind: "condition", Condition: &protocol.CatalogFilter{Column: "b", Operator: "eq", Value: &wantBytes}},
	}}
	send(protocol.Command{Type: "catalog", RequestID: "filtered", SessionID: owner.SessionID, QueryID: "browse",
		ResultValues: protocol.NativeResultValuesFormat, Stream: true, Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "choices", ObjectKind: "table", FilterExpression: &expression}})
	if started := read(); started.Type != "query.started" {
		t.Fatal("normal catalog route did not start")
	}
	if result := read(); result.Type != "query.result" || result.RequestID != "filtered" || result.QueryID != "browse" || result.SessionID != owner.SessionID ||
		result.SQL != "" || result.RowCount != 1 || len(result.NativeValues) != 1 || *result.NativeValues[0][0].Value != "1" || *result.NativeValues[0][2].Value != "AP8=" {
		t.Fatal("filtered native Browse lost exact correlated result or exposed replayable SQL")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if read().Type != "shutdown.ack" || <-ended != nil {
		t.Fatal("ordinary filtered owner did not shut down")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("ordinary filtered Browse changed the selected file")
	}
}
