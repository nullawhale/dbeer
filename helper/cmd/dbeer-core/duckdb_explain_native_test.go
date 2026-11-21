//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBFramedExplainKeepsReviewedReadAndOriginalTerminal(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "reviewed plan.duckdb")
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path},
		Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}}
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	defer input.Close()
	defer writer.Close()
	defer reader.Close()
	defer output.Close()
	ended := make(chan error, 1)
	go func() { ended <- run(input, output) }()
	encoder := json.NewEncoder(writer)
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
	send := func(command protocol.Command) {
		t.Helper()
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	read := func() protocol.Response {
		t.Helper()
		select {
		case response, ok := <-replies:
			if !ok {
				t.Fatal("headless helper reply stream closed")
			}
			return response
		case <-time.After(5 * time.Second):
			t.Fatal("DuckDB Explain did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if hello := read(); hello.Type != "hello.ack" || !slices.Contains(hello.Capabilities, protocol.DuckDBExplainCapability) {
		t.Fatal("compiled native Explain did not negotiate")
	}
	send(protocol.Command{Type: "duckdb.create", RequestID: "create", Connection: &settings})
	if read().Type != "duckdb.create.result" {
		t.Fatal("explicit test file creation failed")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	send(protocol.Command{Type: "connect", RequestID: "owner", Connection: &settings})
	owner := read()
	if owner.Type != "connect.result" || owner.Engine != "duckdb" || owner.ExplainSupport == nil || !owner.ExplainSupport.Valid() ||
		!slices.Contains(owner.Capabilities, protocol.VisualExplainCapability) || !slices.Contains(owner.Capabilities, protocol.DuckDBExplainCapability) ||
		slices.Contains(owner.Capabilities, protocol.ExplainParametersCapability) || owner.TransactionStatus != "idle" {
		t.Fatal("only the exact native read-only mode should be offered")
	}
	makeRequest := func(sql, mode string) protocol.ExplainRequest {
		return protocol.ExplainRequest{SQL: sql, Mode: mode, Context: &protocol.ExplainContext{
			DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile", RangeLength: len(sql),
			SessionID: owner.SessionID, TransactionStatus: "idle",
		}}
	}
	assess := func(id string, request protocol.ExplainRequest) protocol.Response {
		send(protocol.Command{Type: "operation.assess", RequestID: "assess-" + id, QueryID: "review-" + id, SessionID: owner.SessionID,
			Operations: []protocol.OperationRequest{{Type: "explain.run", Explain: &request}}})
		return read()
	}
	const query = "SELECT i % 3 AS k, count(*) FROM range(1000) AS source(i) GROUP BY k ORDER BY k"
	for _, mode := range []string{"plan", "analyze"} {
		request := makeRequest(query, mode)
		review := assess(mode, request)
		want, prefix := "allow", "EXPLAIN (FORMAT JSON)\n"
		if mode == "analyze" {
			want, prefix = "confirm", "EXPLAIN (ANALYZE, FORMAT JSON)\n"
		}
		if review.Type != "operation.assessment" || review.Assessment == nil || review.Assessment.Decision != want ||
			review.Assessment.Authorization == "" || len(review.Assessment.Operations) != 1 {
			t.Fatal("Explain lost per-mode reviewed authorization")
		}
		op := review.Assessment.Operations[0]
		if op.Kind != "read" || op.Explain == nil || op.Explain.SQL != prefix+query {
			t.Fatal("the review did not retain the exact original input")
		}
		command := protocol.Command{Type: "explain.run", RequestID: mode, QueryID: "q-" + mode, SessionID: owner.SessionID,
			Explain: &request, Authorization: review.Assessment.Authorization}
		send(command)
		started, terminal := read(), read()
		if started.Type != "query.started" || started.QueryID != command.QueryID || terminal.Type != "explain.result" ||
			terminal.RequestID != mode || terminal.SessionID != owner.SessionID || terminal.QueryID != command.QueryID ||
			terminal.Explain == nil || terminal.Explain.Mode != mode || terminal.Explain.Status != "tree" ||
			!terminal.Connected || !terminal.SQLCompleted || terminal.TransactionStatus != "idle" {
			t.Fatalf("framed DuckDB Explain terminal lost owner, shape or ACK: %s %s", terminal.Type, terminal.Message)
		}
		command.RequestID, command.QueryID = "repeat-"+mode, "repeat-q-"+mode
		send(command)
		if forbidden := read(); forbidden.Type != "error" || !forbidden.SQLNotExecuted {
			t.Fatal("a used Explain grant dispatched twice")
		}
	}
	for i, sql := range []string{"SELECT 1; SELECT 2", "DELETE FROM unsupported", "SELECT * FROM '/synthetic/unshared.parquet'"} {
		if refusal := assess("blocked-"+strconv.Itoa(i), makeRequest(sql, "analyze")); refusal.Type != "error" || refusal.Assessment != nil {
			t.Fatal("unsafe target acquired an Analyze review")
		}
	}
	const longSQL = "SELECT sum(a.i*b.i) FROM range(150000) a(i), range(150000) b(i)"
	long := makeRequest(longSQL, "analyze")
	review := assess("cancel", long)
	if review.Assessment == nil || review.Assessment.Decision != "confirm" || review.Assessment.Authorization == "" {
		t.Fatal("long read did not receive an Analyze review")
	}
	send(protocol.Command{Type: "explain.run", RequestID: "cancelled-analyze", QueryID: "long-analyze", SessionID: owner.SessionID,
		Explain: &long, Authorization: review.Assessment.Authorization})
	if reply := read(); reply.Type != "query.started" || reply.QueryID != "long-analyze" {
		t.Fatal("prepared Analyze did not start on the original owner")
	}
	send(protocol.Command{Type: "cancel", RequestID: "stop", QueryID: "long-analyze", SessionID: owner.SessionID})
	var acknowledgement, cancelled bool
	for range 2 {
		reply := read()
		if reply.RequestID == "stop" {
			acknowledgement = reply.Type == "cancel.ack" && reply.QueryID == "long-analyze"
		}
		if reply.RequestID == "cancelled-analyze" {
			cancelled = reply.Type == "error" && reply.Category == "cancelled" && reply.Connected && !reply.OutcomeUnknown
		}
	}
	if !acknowledgement || !cancelled {
		t.Fatal("Analyze cancellation lost its original idle read owner")
	}
	send(protocol.Command{Type: "execute", RequestID: "owner-reused", QueryID: "after-stop", SessionID: owner.SessionID,
		SQL: "SELECT 42::BIGINT", ResultValues: protocol.NativeResultValuesFormat})
	started, retained := read(), read()
	if started.Type != "query.started" || retained.Type != "query.result" || retained.TransactionStatus != "idle" ||
		len(retained.Rows) != 1 || retained.Rows[0][0] == nil || *retained.Rows[0][0] != "42" {
		t.Fatal("the same owner could not read after Analyze cancellation")
	}
	send(protocol.Command{Type: "disconnect", RequestID: "close-ordinary", SessionID: owner.SessionID})
	if read().Type != "disconnect.ack" {
		t.Fatal("the ordinary owner did not disconnect")
	}
	for _, scope := range []string{"managed", "agent"} {
		scoped := settings
		scoped.DuckDB = &protocol.DuckDBSettings{Path: path, ReviewedWrites: scope == "managed"}
		scoped.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: scope != "managed"}
		if scope == "agent" {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			identity := info.Sys().(*syscall.Stat_t)
			scoped.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{
				Device: strconv.FormatUint(uint64(uint32(identity.Dev)), 10), Inode: strconv.FormatUint(identity.Ino, 10),
			}
		}
		send(protocol.Command{Type: "connect", RequestID: "owner-" + scope, Connection: &scoped})
		owner = read()
		if owner.Type != "connect.result" || owner.ExplainSupport != nil ||
			slices.Contains(owner.Capabilities, protocol.VisualExplainCapability) || slices.Contains(owner.Capabilities, protocol.DuckDBExplainCapability) {
			t.Fatal("a scoped owner could not connect or was offered Explain")
		}
		scopeCapability := protocol.DuckDBReviewedWriteCapability
		if scope == "agent" {
			scopeCapability = protocol.DuckDBAgentFileIdentityCapability
		}
		if !slices.Contains(owner.Capabilities, scopeCapability) {
			t.Fatal("the owner scope was lost while adding Explain")
		}
		request := makeRequest(query, "analyze")
		if refusal := assess("scoped-"+scope, request); refusal.Type != "error" || refusal.Category != "capability" || refusal.Assessment != nil {
			t.Fatal("a scoped owner acquired an Explain review")
		}
		send(protocol.Command{Type: "explain.run", RequestID: "direct-" + scope, QueryID: "query-" + scope,
			SessionID: owner.SessionID, Explain: &request, Authorization: "unexpected"})
		if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" || !refusal.SQLNotExecuted || !refusal.Connected {
			t.Fatal("a scoped owner ran a raw Explain")
		}
		send(protocol.Command{Type: "disconnect", RequestID: "close-" + scope, SessionID: owner.SessionID})
		if read().Type != "disconnect.ack" {
			t.Fatal("a scoped owner did not disconnect")
		}
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if read().Type != "shutdown.ack" {
		t.Fatal("headless helper did not acknowledge shutdown")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	files, listErr := os.ReadDir(directory)
	if err != nil || listErr != nil || !bytes.Equal(before, after) || len(files) != 1 {
		t.Fatal("Explain changed database bytes or created an output file")
	}
}
