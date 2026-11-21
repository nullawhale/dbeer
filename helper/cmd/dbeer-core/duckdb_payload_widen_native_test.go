//go:build cgo && darwin && arm64

package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedReviewedPayloadWidenRequiresDedicatedOriginalOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "native widen.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE witness (id BIGINT PRIMARY KEY, payload BIGINT)",
		"INSERT INTO witness VALUES(1,-9223372036854775808),(2,9223372036854775807),(3,NULL)",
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
			t.Fatal("native payload widening did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBPayloadWidenCapability) {
		t.Fatal("helper did not negotiate scoped payload widening")
	}
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", SessionPurpose: protocol.DuckDBPayloadWidenPurpose,
		DuckDB: &protocol.DuckDBSettings{Path: path}, Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}}
	connect := func(id, purpose string) protocol.Response {
		t.Helper()
		settings.SessionPurpose = purpose
		send(protocol.Command{Type: "connect", RequestID: id, Connection: &settings})
		return read()
	}
	if denied := connect("readonly", protocol.DuckDBPayloadWidenPurpose); denied.Type != "error" || len(denied.Capabilities) != 0 {
		t.Fatal("readonly profile obtained managed widening authority")
	}
	settings.DuckDB.ReviewedWrites = true
	settings.Policy.ReadOnly = false
	ordinary := connect("ordinary", "")
	create := connect("table-create", "structure")
	art := connect("art", protocol.DuckDBARTIndexPurpose)
	owner := connect("widen", protocol.DuckDBPayloadWidenPurpose)
	want := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBPayloadWidenCapability}
	if ordinary.Type != "connect.result" || !slices.Contains(ordinary.Capabilities, protocol.DuckDBPayloadWidenCapability) ||
		!slices.Contains(ordinary.Capabilities, protocol.DuckDBStructureCreateCapability) || slices.Contains(ordinary.Capabilities, tableedit.Capability) ||
		create.Type != "connect.result" || slices.Contains(create.Capabilities, protocol.DuckDBPayloadWidenCapability) ||
		art.Type != "connect.result" || slices.Contains(art.Capabilities, protocol.DuckDBPayloadWidenCapability) ||
		owner.Type != "connect.result" || owner.TransactionStatus != "idle" || !slices.Equal(owner.Capabilities, want) {
		t.Fatal("dedicated widening, ART, table creation and ordinary owner capability scopes were mixed")
	}
	load := tableedit.Request{Target: &tableedit.Target{Schema: "main", Table: "witness"}}
	for _, other := range []protocol.Response{ordinary, create} {
		id := "wrong-" + other.RequestID
		send(protocol.Command{Type: "structure.load", RequestID: id, QueryID: id + "-q", SessionID: other.SessionID, Structure: &load})
		if rejected := read(); rejected.Type != "error" || rejected.Category != "capability" {
			t.Fatal("another owner could begin the widening review")
		}
	}
	send(protocol.Command{Type: "execute", RequestID: "raw", QueryID: "raw-q", SessionID: owner.SessionID,
		SQL: "ALTER TABLE witness ALTER COLUMN payload TYPE DECIMAL(38,0)"})
	if denied := read(); denied.Type != "error" || denied.Category != "capability" || !denied.SQLNotExecuted {
		t.Fatal("dedicated widening owner admitted raw SQL")
	}
	structure := func(kind, id string, request tableedit.Request, authorization string) *tableedit.Reply {
		t.Helper()
		send(protocol.Command{Type: kind, RequestID: id, QueryID: id + "-q", SessionID: owner.SessionID,
			Structure: &request, Authorization: authorization})
		started, reply := read(), read()
		if started.Type != "query.started" || started.QueryID != id+"-q" || started.SessionID != owner.SessionID ||
			reply.Type != kind+".result" || reply.QueryID != started.QueryID || reply.SessionID != owner.SessionID || reply.Structure == nil {
			t.Fatalf("%s lost the original native widening owner: %s / %s", kind, reply.Type, reply.Category)
		}
		return reply.Structure
	}
	base := structure("structure.load", "load", load, "").Baseline
	if base == nil || base.Target.Create || !tableedit.IsDigest(base.DuckDBPayloadWidenTableIdentity) || len(base.Indexes) != 0 ||
		len(base.Columns) != 2 || base.Columns[0].Nullable || !base.Columns[1].Nullable {
		t.Fatal("native widening wire baseline omitted table identity or original exact shape")
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{{Name: "payload", Type: &tableedit.DataType{Kind: "numeric", Precision: 38}}}}
	reverse := tableedit.Draft{Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{{Name: "payload", Type: &tableedit.DataType{Kind: "bigint"}}}}
	send(protocol.Command{Type: "structure.preview", RequestID: "reverse", QueryID: "reverse-q", SessionID: owner.SessionID,
		Structure: &tableedit.Request{BaselineID: base.ID, Draft: &reverse}})
	if denied := read(); denied.Type != "error" || denied.Category != "capability" || denied.RequestID != "reverse" {
		t.Fatal("a reverse conversion reached the dedicated owner", denied.Type, denied.Category)
	}
	plan := structure("structure.preview", "preview", tableedit.Request{BaselineID: base.ID, Draft: &draft}, "").Plan
	if plan == nil || plan.Destructive || !slices.Equal(plan.SQL, []string{`ALTER TABLE "native widen"."main"."witness" ALTER COLUMN "payload" TYPE DECIMAL(38,0) USING CAST("payload" AS DECIMAL(38,0));`}) {
		t.Fatal("native widening Preview did not render exactly the reviewed plan")
	}
	apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "native-widen"}
	send(protocol.Command{Type: "structure.apply", RequestID: "unconfirmed", QueryID: "unconfirmed-q", SessionID: owner.SessionID,
		Structure: &tableedit.Request{Apply: &apply}})
	if denied := read(); denied.Type != "error" || denied.Category != "policy" || !denied.SQLNotExecuted {
		t.Fatal("a declined widening dispatched without a grant")
	}
	send(protocol.Command{Type: "operation.assess", RequestID: "assess", QueryID: "assess-q", SessionID: owner.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &apply}}})
	review := read()
	if review.Assessment == nil || review.Assessment.Decision != "allow" || review.Assessment.Authorization == "" {
		t.Fatal("widening Apply did not obtain a one-use original authorization")
	}
	grant := review.Assessment.Authorization
	terminal := structure("structure.apply", "apply", tableedit.Request{Apply: &apply}, grant).Outcome
	if terminal == nil || terminal.State != "applied" || terminal.Observed == nil || terminal.ExecutionID != apply.ExecutionID ||
		terminal.Observed.DuckDBPayloadWidenTableIdentity != base.DuckDBPayloadWidenTableIdentity || len(terminal.Observed.Indexes) != 0 ||
		len(terminal.Observed.Columns) != 2 || terminal.Observed.Columns[0] != base.Columns[0] ||
		terminal.Observed.Columns[1].NativeType != "DECIMAL(38,0)" || !terminal.Observed.Columns[1].Nullable ||
		terminal.Observed.Fingerprint == base.Fingerprint {
		t.Fatal("widening Apply did not retain an acknowledged exact observation")
	}
	send(protocol.Command{Type: "structure.apply", RequestID: "replay", QueryID: "replay-q", SessionID: owner.SessionID,
		Structure: &tableedit.Request{Apply: &apply}, Authorization: grant})
	if rejected := read(); rejected.Type != "error" || rejected.Category != "policy" {
		t.Fatal("consumed widening plan remained replayable")
	}
	status := structure("structure.status", "status", tableedit.Request{}, "").Outcome
	if !reflect.DeepEqual(status, terminal) {
		t.Fatal("retained widening status rebound to a different observation")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if reply := read(); reply.Type != "shutdown.ack" {
		t.Fatal("could not close disposable widening helper")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
