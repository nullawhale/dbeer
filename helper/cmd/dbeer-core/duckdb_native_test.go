//go:build cgo && darwin && arm64

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	_ "github.com/duckdb/duckdb-go/v2"
)

func TestDuckDBFramedCreateUsesExplicitLocalDestination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new native.duckdb")
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path}}
	encode := func(c protocol.Command) string {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	frames := []string{
		`{"type":"hello","requestId":"hello","protocolVersion":6}`,
		encode(protocol.Command{Type: "duckdb.create", RequestID: "create", Connection: &settings}),
		encode(protocol.Command{Type: "duckdb.create", RequestID: "repeat", Connection: &settings}),
		`{"type":"shutdown","requestId":"shutdown"}`,
	}
	results := runMessages(t, strings.Join(frames, "\n")+"\n")
	if len(results) != 4 || !slices.Contains(results[0].Capabilities, protocol.DuckDBCreateCapability) ||
		results[1].Type != "duckdb.create.result" || results[1].RequestID != "create" || results[1].SessionID != "" || results[1].QueryID != "" ||
		results[2].Type != "error" || results[2].RequestID != "repeat" || results[2].OutcomeUnknown || results[2].Connected || results[3].Type != "shutdown.ack" {
		t.Fatal("DuckDB creation lost framed command identity, ownership, or known exclusive outcome")
	}
	reopened, err := openDatabase(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
}

func TestDuckDBFramedStreamingCreditAndIndependentCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stream.duckdb")
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path}}
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	defer input.Close()
	defer writer.Close()
	defer reader.Close()
	defer output.Close()
	ended := make(chan error, 1)
	go func() { ended <- run(input, output) }()
	encoder, decoder := json.NewEncoder(writer), json.NewDecoder(reader)
	replies := make(chan protocol.Response, 8)
	go func() {
		defer close(replies)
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
	send := func(command protocol.Command) {
		t.Helper()
		if encoder.Encode(command) != nil {
			t.Fatal("could not send DuckDB test command")
		}
	}
	read := func() protocol.Response {
		t.Helper()
		select {
		case reply, open := <-replies:
			if !open {
				t.Fatal("DuckDB helper reply stream closed")
			}
			return reply
		case <-time.After(5 * time.Second):
			t.Fatal("DuckDB helper did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if read().Type != "hello.ack" {
		t.Fatal("DuckDB helper did not negotiate")
	}
	send(protocol.Command{Type: "duckdb.create", RequestID: "create", Connection: &settings})
	if read().Type != "duckdb.create.result" {
		t.Fatal("DuckDB test file could not be created")
	}
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.ExecContext(t.Context(), `CREATE TYPE exact_enum AS ENUM (SELECT * FROM (VALUES (''), ('a'), ('a' || chr(0) || 'b')));
		CREATE TABLE enum_fixture AS SELECT i AS id, CASE WHEN i = 0 THEN NULL::exact_enum
		WHEN i = 1 THEN ''::exact_enum ELSE ('a' || chr(0) || 'b')::exact_enum END AS label
		FROM system.main.range(3) t(i); CHECKPOINT`)
	if closeErr := database.Close(); err != nil || closeErr != nil {
		t.Fatal("native enum fixture unavailable", err, closeErr)
	}
	connect := func(id string) string {
		t.Helper()
		send(protocol.Command{Type: "connect", RequestID: id, Connection: &settings})
		response := read()
		if response.Type != "connect.result" || response.RequestID != id || response.SessionID == "" {
			t.Fatal("DuckDB test owner could not connect")
		}
		return response.SessionID
	}
	primary, peer := connect("primary"), connect("peer")
	long := protocol.Command{Type: "execute", RequestID: "long", QueryID: "long-query", SessionID: primary,
		SQL: `SELECT i FROM range(1000000000) q(i)`, Stream: true, ResultValues: protocol.NativeResultValuesFormat}
	send(long)
	if read().Type != "query.started" {
		t.Fatal("DuckDB native stream did not begin")
	}
	if header := read(); header.Type != "query.chunk" || header.Sequence != 1 || len(header.Columns) != 1 || len(header.Rows) != 0 {
		t.Fatal("DuckDB stream emitted rows before its metadata credit")
	}
	assertPeerRead := func(id, sid string) {
		t.Helper()
		send(protocol.Command{Type: "execute", RequestID: id, QueryID: id + "-q", SessionID: sid,
			SQL: `SELECT 9007199254740993::BIGINT AS exact`, ResultValues: protocol.NativeResultValuesFormat})
		if started := read(); started.Type != "query.started" || started.RequestID != id {
			t.Fatal("unacknowledged DuckDB stream blocked another owner")
		}
		terminal := read()
		if terminal.Type != "query.result" || terminal.RequestID != id || len(terminal.NativeValues) != 1 || *terminal.NativeValues[0][0].Value != "9007199254740993" {
			t.Fatal("unacknowledged DuckDB stream affected another owner or exact result")
		}
	}
	assertPeerRead("peer-read", peer)
	enumQuery := protocol.Command{Type: "execute", RequestID: "enum", QueryID: "enum-q", SessionID: peer,
		SQL: `SELECT label FROM enum_fixture ORDER BY id`, Stream: true, ResultValues: protocol.NativeResultValuesFormat}
	send(enumQuery)
	if started := read(); started.Type != "query.started" || started.RequestID != enumQuery.RequestID ||
		started.SessionID != peer || started.QueryID != enumQuery.QueryID {
		t.Fatal("paused native read displaced the original peer enum execution")
	}
	enumHeader := read()
	if enumHeader.Type != "query.chunk" || enumHeader.Sequence != 1 || len(enumHeader.Columns) != 1 ||
		enumHeader.Columns[0].NativeType != "ENUM" || !strings.HasPrefix(enumHeader.Columns[0].TypeIdentity, "duckdb:enum:") ||
		len(enumHeader.Rows) != 0 {
		t.Fatal("native enum metadata bypassed original stream credit")
	}
	send(protocol.Command{Type: "stream.ack", RequestID: "enum-metadata-credit", SessionID: peer, QueryID: enumQuery.QueryID, Sequence: 1})
	enumRows := read()
	if enumRows.Type != "query.chunk" || enumRows.RequestID != enumQuery.RequestID || len(enumRows.NativeValues) != 3 ||
		enumRows.NativeValues[0][0].Kind != "null" || *enumRows.NativeValues[1][0].Value != "" ||
		*enumRows.NativeValues[2][0].Value != "a\x00b" || enumRows.NativeValues[2][0].TypeIdentity != enumHeader.Columns[0].TypeIdentity {
		t.Fatal("streamed enum rows lost native NULL, labels, or dictionary")
	}
	send(protocol.Command{Type: "stream.ack", RequestID: "enum-values-credit", SessionID: peer, QueryID: enumQuery.QueryID, Sequence: 2})
	if terminal := read(); terminal.Type != "query.result" || terminal.SessionID != peer ||
		terminal.RequestID != enumQuery.RequestID || terminal.QueryID != enumQuery.QueryID || !terminal.Streamed || terminal.RowCount != 3 {
		t.Fatal("native enum stream did not settle on the original owner")
	}
	send(protocol.Command{Type: "stream.ack", RequestID: "metadata-credit", SessionID: primary, QueryID: long.QueryID, Sequence: 1})
	chunk := read()
	if chunk.Type != "query.chunk" || chunk.Sequence != 2 || chunk.RequestID != long.RequestID || len(chunk.Rows) == 0 ||
		len(chunk.Rows) != len(chunk.NativeValues) || *chunk.NativeValues[0][0].Value != "0" {
		t.Fatal("DuckDB stream did not deliver its exact first bounded native chunk")
	}
	assertPeerRead("peer-after-chunk", peer)
	send(protocol.Command{Type: "cancel", RequestID: "stop", QueryID: long.QueryID, SessionID: primary})
	first, second := read(), read()
	if first.Type == "cancel.ack" {
		first, second = second, first
	}
	if first.Type != "error" || first.QueryID != long.QueryID || first.Category != "cancelled" || !first.Connected ||
		first.SQLCompleted || second.Type != "cancel.ack" || second.RequestID != "stop" {
		t.Fatal("Stop did not retire only the paused native query with an incomplete result")
	}
	assertPeerRead("original-reused", primary)
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if read().Type != "shutdown.ack" {
		t.Fatal("DuckDB helper did not acknowledge shutdown")
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal("DuckDB helper returned a transport error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DuckDB helper did not retire its owners")
	}
}
