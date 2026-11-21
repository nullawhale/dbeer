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
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedReviewedARTIndexRequiresDedicatedOriginalOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "native art.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE witness (id BIGINT PRIMARY KEY, payload BIGINT NOT NULL)",
		"INSERT INTO witness VALUES(-9223372036854775808,7),(2,7),(9223372036854775807,-9)",
	} {
		if _, err := fixture.ExecContext(t.Context(), statement); err != nil {
			_ = fixture.Close()
			t.Fatal(err)
		}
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
	encoder, decoder := json.NewEncoder(writer), json.NewDecoder(reader)
	replies := make(chan protocol.Response, 4)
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
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	read := func() protocol.Response {
		t.Helper()
		select {
		case response, ok := <-replies:
			if !ok {
				t.Fatal("native helper closed")
			}
			return response
		case <-time.After(5 * time.Second):
			t.Fatal("native ART structure did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBARTIndexCreateCapability) {
		t.Fatal("helper did not negotiate scoped ART creation")
	}
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", SessionPurpose: protocol.DuckDBARTIndexPurpose,
		DuckDB: &protocol.DuckDBSettings{Path: path}, Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}}
	connect := func(id, purpose string) protocol.Response {
		t.Helper()
		settings.SessionPurpose = purpose
		send(protocol.Command{Type: "connect", RequestID: id, Connection: &settings})
		return read()
	}
	if denied := connect("readonly", protocol.DuckDBARTIndexPurpose); denied.Type != "error" || len(denied.Capabilities) != 0 {
		t.Fatal("readonly profile obtained managed index authority")
	}
	settings.DuckDB.ReviewedWrites = true
	settings.Policy.ReadOnly = false
	ordinary := connect("ordinary", "")
	create := connect("table-create", "structure")
	owner := connect("art", protocol.DuckDBARTIndexPurpose)
	want := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBARTIndexCreateCapability}
	if ordinary.Type != "connect.result" || !slices.Contains(ordinary.Capabilities, protocol.DuckDBARTIndexCreateCapability) ||
		!slices.Contains(ordinary.Capabilities, protocol.DuckDBStructureCreateCapability) || slices.Contains(ordinary.Capabilities, tableedit.Capability) ||
		create.Type != "connect.result" || slices.Contains(create.Capabilities, protocol.DuckDBARTIndexCreateCapability) ||
		owner.Type != "connect.result" || owner.TransactionStatus != "idle" || !slices.Equal(owner.Capabilities, want) {
		t.Fatal("dedicated ART, table creation and ordinary owner capability scopes were mixed")
	}
	load := tableedit.Request{Target: &tableedit.Target{Schema: "main", Table: "witness"}}
	for _, other := range []protocol.Response{ordinary, create} {
		id := "wrong-" + other.RequestID
		send(protocol.Command{Type: "structure.load", RequestID: id, QueryID: id + "-q", SessionID: other.SessionID, Structure: &load})
		if rejected := read(); rejected.Type != "error" || rejected.Category != "capability" {
			t.Fatal("another owner could begin the ART review")
		}
	}
	send(protocol.Command{Type: "execute", RequestID: "raw", QueryID: "raw-q", SessionID: owner.SessionID,
		SQL: "CREATE INDEX unsupported ON witness USING ART (payload)"})
	if denied := read(); denied.Type != "error" || denied.Category != "capability" || !denied.SQLNotExecuted {
		t.Fatal("dedicated ART owner admitted raw SQL")
	}
	structure := func(kind, id string, request tableedit.Request, authorization string) *tableedit.Reply {
		t.Helper()
		send(protocol.Command{Type: kind, RequestID: id, QueryID: id + "-q", SessionID: owner.SessionID,
			Structure: &request, Authorization: authorization})
		started, reply := read(), read()
		if started.Type != "query.started" || started.QueryID != id+"-q" || started.SessionID != owner.SessionID ||
			reply.Type != kind+".result" || reply.QueryID != started.QueryID || reply.SessionID != owner.SessionID || reply.Structure == nil {
			t.Fatalf("%s lost the original native ART owner: %s / %s", kind, reply.Type, reply.Category)
		}
		return reply.Structure
	}
	base := structure("structure.load", "load", load, "").Baseline
	if base == nil || base.Target.Create || !tableedit.IsDigest(base.DuckDBARTIndexTableIdentity) || len(base.Indexes) != 0 ||
		len(base.Columns) != 2 || base.Columns[0].Nullable || base.Columns[1].Nullable {
		t.Fatal("native ART wire baseline omitted table identity or original exact shape")
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{}, Indexes: []tableedit.IndexEdit{{Action: "add", Name: "payload_idx", Columns: []string{"payload"}}}}
	plan := structure("structure.preview", "preview", tableedit.Request{BaselineID: base.ID, Draft: &draft}, "").Plan
	if plan == nil || !slices.Equal(plan.SQL, []string{`CREATE INDEX "payload_idx" ON "native art"."main"."witness" USING ART ("payload");`}) {
		t.Fatal("native ART Preview did not render exactly the reviewed plan")
	}
	apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "native-art"}
	send(protocol.Command{Type: "operation.assess", RequestID: "assess", QueryID: "assess-q", SessionID: owner.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &apply}}})
	review := read()
	if review.Assessment == nil || review.Assessment.Decision != "allow" || review.Assessment.Authorization == "" {
		t.Fatal("ART Apply did not obtain a one-use original authorization")
	}
	grant := review.Assessment.Authorization
	terminal := structure("structure.apply", "apply", tableedit.Request{Apply: &apply}, grant).Outcome
	if terminal == nil || terminal.State != "applied" || terminal.Observed == nil || terminal.ExecutionID != apply.ExecutionID ||
		terminal.Observed.DuckDBARTIndexTableIdentity != base.DuckDBARTIndexTableIdentity || len(terminal.Observed.Indexes) != 1 ||
		terminal.Observed.Indexes[0].Name != "payload_idx" {
		t.Fatal("ART Apply did not retain an acknowledged exact observation")
	}
	send(protocol.Command{Type: "structure.apply", RequestID: "replay", QueryID: "replay-q", SessionID: owner.SessionID,
		Structure: &tableedit.Request{Apply: &apply}, Authorization: grant})
	if rejected := read(); rejected.Type != "error" || rejected.Category != "policy" {
		t.Fatal("consumed ART plan remained replayable")
	}
	status := structure("structure.status", "status", tableedit.Request{}, "").Outcome
	if status == nil || status.State != "applied" || status.Observed == nil || status.Observed.ID != terminal.Observed.ID ||
		status.Observed.DuckDBARTIndexTableIdentity != base.DuckDBARTIndexTableIdentity {
		t.Fatal("retained ART status rebound to a different observation")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if reply := read(); reply.Type != "shutdown.ack" {
		t.Fatal("could not close disposable ART helper")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
