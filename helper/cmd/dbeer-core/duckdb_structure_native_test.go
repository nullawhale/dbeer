//go:build cgo && darwin && arm64

package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedReviewedStructureCreateRequiresDedicatedOriginalOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "native schema.duckdb")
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
	replies := make(chan protocol.Response, 4)
	go func() {
		defer close(replies)
		for {
			var reply json.RawMessage
			if err := decoder.Decode(&reply); err != nil {
				return
			}
			var response protocol.Response
			if err := json.Unmarshal(reply, &response); err != nil {
				t.Logf("native response did not decode: %v; %s", err, reply)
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
		case reply, open := <-replies:
			if !open {
				t.Fatal("native helper closed")
			}
			return reply
		case <-time.After(5 * time.Second):
			t.Fatal("native structure did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBStructureCreateCapability) {
		t.Fatal("native CREATE TABLE capability was not negotiated")
	}
	send(protocol.Command{Type: "duckdb.create", RequestID: "file", Connection: &settings})
	if reply := read(); reply.Type != "duckdb.create.result" {
		t.Fatal("could not create a disposable DuckDB file", reply.Category)
	}
	settings.SessionPurpose = "structure"
	send(protocol.Command{Type: "connect", RequestID: "readonly", Connection: &settings})
	if reply := read(); reply.Type != "error" || len(reply.Capabilities) != 0 {
		t.Fatal("read-only profile acquired a writable dedicated owner")
	}
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	send(protocol.Command{Type: "connect", RequestID: "dedicated", Connection: &settings})
	owner := read()
	wantCaps := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBStructureCreateCapability}
	if owner.Type != "connect.result" || owner.TransactionStatus != "idle" || !slices.Equal(owner.Capabilities, wantCaps) {
		t.Fatalf("dedicated owner exposed an unrelated capability: %s / %v", owner.Type, owner.Capabilities)
	}
	settings.SessionPurpose = ""
	send(protocol.Command{Type: "connect", RequestID: "ordinary", Connection: &settings})
	peer := read()
	if peer.Type != "connect.result" || !slices.Contains(peer.Capabilities, protocol.DuckDBStructureCreateCapability) || slices.Contains(peer.Capabilities, tableedit.Capability) {
		t.Fatal("ordinary managed owner failed to negotiate dedicated entry point")
	}
	request := tableedit.Request{Target: &tableedit.Target{Schema: "main", Table: "scoped", Create: true}}
	send(protocol.Command{Type: "structure.load", RequestID: "wrong-owner", QueryID: "wrong-query", SessionID: peer.SessionID, Structure: &request})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" {
		t.Fatal("ordinary owner admitted dedicated structure load")
	}
	send(protocol.Command{Type: "execute", RequestID: "raw", QueryID: "raw-query", SessionID: owner.SessionID, SQL: "CREATE TABLE raw(n BIGINT)"})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" || !refusal.SQLNotExecuted {
		t.Fatal("dedicated structure owner admitted raw SQL")
	}
	structure := func(kind, id string, settings tableedit.Request, authorization string) protocol.Response {
		t.Helper()
		send(protocol.Command{Type: kind, RequestID: id, QueryID: id + "-query", SessionID: owner.SessionID,
			Structure: &settings, Authorization: authorization})
		started := read()
		if started.Type != "query.started" || started.QueryID != id+"-query" || started.SessionID != owner.SessionID {
			t.Fatalf("%s did not dispatch to original native owner: %s / %s", kind, started.Type, started.Category)
		}
		reply := read()
		if reply.Type != kind+".result" || reply.QueryID != started.QueryID || reply.SessionID != owner.SessionID || reply.Structure == nil {
			t.Fatalf("%s did not retain a scope-specific terminal: %s / %s", kind, reply.Type, reply.Category)
		}
		return reply
	}
	load := structure("structure.load", "load", request, "")
	if load.Structure.Baseline == nil || load.Structure.Baseline.DuckDBCatalog != "native schema" || !load.Structure.Baseline.Target.Create {
		t.Fatal("native Load omitted original catalog name or create scope")
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{
		{Name: "id", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}},
		{Name: "value", Type: tableedit.DataType{Kind: "bigint"}, Nullable: true, Default: tableedit.Default{Kind: "none"}},
	}, Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id"}}}}
	plan := structure("structure.preview", "preview", tableedit.Request{BaselineID: load.Structure.Baseline.ID, Draft: &draft}, "").Structure.Plan
	if plan == nil || len(plan.SQL) != 1 || !plan.Target.Create {
		t.Fatal("typed Preview did not yield one retained CREATE")
	}
	apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "native-create"}
	send(protocol.Command{Type: "operation.assess", RequestID: "assessment", QueryID: "assessment-query", SessionID: owner.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &apply}}})
	review := read()
	if review.Assessment == nil || review.Assessment.Decision != "allow" || review.Assessment.Authorization == "" {
		t.Fatal("exact retained create did not receive a one-use grant", review.Category)
	}
	terminal := structure("structure.apply", "apply", tableedit.Request{Apply: &apply}, review.Assessment.Authorization)
	if terminal.Structure.Outcome == nil || terminal.Structure.Outcome.State != "applied" ||
		terminal.Structure.Outcome.Observed == nil || terminal.Structure.Outcome.Observed.Target.Create ||
		terminal.Structure.Outcome.ExecutionID != apply.ExecutionID {
		t.Fatal("unproven CREATE outcome escaped original owner")
	}
	send(protocol.Command{Type: "structure.apply", RequestID: "repeat", QueryID: "repeat-query", SessionID: owner.SessionID,
		Structure: &tableedit.Request{Apply: &apply}, Authorization: review.Assessment.Authorization})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "policy" {
		t.Fatal("consumed CREATE grant or plan dispatched twice")
	}
	state := structure("structure.status", "status", tableedit.Request{}, "").Structure.Outcome
	if state == nil || state.State != "applied" || state.ExecutionID != apply.ExecutionID ||
		state.Observed == nil || state.Observed.ID != terminal.Structure.Outcome.Observed.ID {
		t.Fatal("Check Status did not return the original CREATE observation")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if reply := read(); reply.Type != "shutdown.ack" {
		t.Fatal("could not shut down disposable helper")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
