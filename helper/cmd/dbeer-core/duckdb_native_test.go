//go:build cgo && darwin && arm64

package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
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
