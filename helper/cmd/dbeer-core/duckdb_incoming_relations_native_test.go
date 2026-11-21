//go:build cgo && darwin && arm64

package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBFramedIncomingRelationsRequiresOriginalReadonlyBrowse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "incoming.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fixture.Close() })
	if _, err := fixture.ExecContext(t.Context(), `CREATE TABLE parent(k BIGINT PRIMARY KEY);
		CREATE TABLE child(id BIGINT PRIMARY KEY, ref BIGINT REFERENCES parent(k));
		INSERT INTO parent VALUES (9223372036854775807);
		INSERT INTO child VALUES (10,9223372036854775807),(11,NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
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
	replies := make(chan protocol.Response, 4)
	go func() {
		defer close(replies)
		decoder := json.NewDecoder(reader)
		for {
			var reply protocol.Response
			if decoder.Decode(&reply) != nil {
				return
			}
			select {
			case replies <- reply:
			case <-t.Context().Done():
				return
			}
		}
	}()
	encoder := json.NewEncoder(writer)
	execute := func(command protocol.Command) (protocol.Response, bool) {
		t.Helper()
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
		timeout := time.After(5 * time.Second)
		started := false
		for {
			select {
			case reply := <-replies:
				if reply.RequestID != command.RequestID || reply.Type == "" {
					t.Fatal("incoming lookup lost its frame correlation")
				}
				if reply.Type != "query.started" {
					return reply, started
				}
				started = true
			case <-timeout:
				t.Fatal("native incoming frame did not settle")
			}
		}
	}
	if hello, _ := execute(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version}); !slices.Contains(hello.Capabilities, protocol.DuckDBIncomingRelationsCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBStorageInfoCapability) {
		t.Fatal("hello omitted read-only catalog scopes")
	}
	connect := func(id, purpose string) protocol.Response {
		t.Helper()
		reply, _ := execute(protocol.Command{Type: "connect", RequestID: id, Connection: &protocol.Connection{
			Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path}, SessionPurpose: purpose,
			Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true},
		}})
		if reply.Type != "connect.result" {
			t.Fatalf("fixture connect failed: %s", reply.Category)
		}
		return reply
	}
	owner, peer, search := connect("owner", ""), connect("peer", ""), connect("search", protocol.DuckDBValueSearchPurpose)
	if !slices.Contains(owner.Capabilities, protocol.DuckDBIncomingRelationsCapability) ||
		slices.Contains(search.Capabilities, protocol.DuckDBIncomingRelationsCapability) {
		t.Fatal("ordinary and dedicated owner capabilities were mixed")
	}
	catalog := func(id, session, kind, table string) protocol.Command {
		return protocol.Command{Type: "catalog", RequestID: id, SessionID: session, QueryID: id,
			Catalog: &protocol.CatalogRequest{Kind: kind, Schema: "main", Object: table, ObjectKind: "table"}}
	}
	if !slices.Contains(owner.Capabilities, protocol.DuckDBStorageInfoCapability) ||
		slices.Contains(search.Capabilities, protocol.DuckDBStorageInfoCapability) {
		t.Fatal("storage inspection capability escaped the ordinary owner")
	}
	storage := catalog("storage", owner.SessionID, protocol.DuckDBStorageInfoCatalogKind, "parent")
	reply, started := execute(storage)
	if !started || reply.Type != "query.result" || reply.SessionID != owner.SessionID ||
		reply.TransactionStatus != "idle" || len(reply.Columns) != 11 || reply.Columns[0].Name != "rowGroup" ||
		reply.Columns[10].Name != "persistent" || len(reply.Rows) != 2 || reply.Truncated ||
		reply.Rows[0][1] == nil || *reply.Rows[0][1] != "k" || reply.Rows[0][10] == nil || *reply.Rows[0][10] != "true" {
		t.Fatal("native storage inspection lost the original owner or exact segment receipt", reply.Type, reply.Category)
	}
	storage.RequestID, storage.QueryID, storage.SessionID = "storage-dedicated", "storage-dedicated", search.SessionID
	if reply, started := execute(storage); started || reply.Type != "error" ||
		reply.Category != "capability" || !reply.SQLNotExecuted {
		t.Fatal("dedicated search owner acquired storage information authority", reply.Type, reply.Category)
	}
	browse := catalog("browse-parent", owner.SessionID, "browse", "parent")
	browse.ResultValues = protocol.NativeResultValuesFormat
	if reply, started := execute(browse); !started || reply.Type != "query.result" || len(reply.Rows) != 1 {
		t.Fatal("native parent Browse did not settle")
	}
	for _, command := range []struct {
		id, session, category string
		start                 bool
	}{
		{"wrong", peer.SessionID, "conflict", true},
		{"dedicated", search.SessionID, "capability", false},
		{"incoming", owner.SessionID, "", true},
	} {
		req := catalog(command.id, command.session, protocol.DuckDBIncomingRelationsCatalogKind, "parent")
		req.Catalog.DuckDBIncomingSourceQueryID = browse.QueryID
		reply, started := execute(req)
		if started != command.start || reply.Category != command.category {
			t.Fatalf("wrong incoming owner disposition: %s %s", reply.Type, reply.Category)
		}
		if command.category == "" && (reply.Type != "query.result" || reply.TransactionStatus != "idle" || reply.SessionID != owner.SessionID ||
			len(reply.Rows) != 1 || *reply.Rows[0][1] != "child" || *reply.Rows[0][5] != "ref") {
			t.Fatal("declared native child was not returned to the original owner")
		}
	}
	child := catalog("browse-child", owner.SessionID, "browse", "child")
	value := "9223372036854775807"
	child.Catalog.Filters = []protocol.CatalogFilter{{Column: "ref", Operator: "eq", Value: &value}}
	if reply, started := execute(child); !started || reply.Type != "query.result" || len(reply.Rows) != 1 || *reply.Rows[0][0] != "10" {
		t.Fatal("original owner did not execute the exact bound child filter")
	}
	if reply, _ := execute(protocol.Command{Type: "shutdown", RequestID: "shutdown"}); reply.Type != "shutdown.ack" {
		t.Fatal("framed helper did not close")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
