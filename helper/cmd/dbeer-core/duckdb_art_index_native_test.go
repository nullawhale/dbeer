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
		"CREATE TABLE contacts (id BIGINT PRIMARY KEY, email VARCHAR, tenant INTEGER NOT NULL)",
		"INSERT INTO contacts VALUES (1,'A',1),(2,'a',2),(3,NULL,1),(4,NULL,1)",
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
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBARTIndexCreateCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBARTIndexDropCapability) || !slices.Contains(reply.Capabilities, protocol.DuckDBARTExpressionCapability) {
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
	for _, purpose := range []string{protocol.DuckDBARTIndexPurpose, protocol.DuckDBARTIndexDropPurpose} {
		if denied := connect("readonly-"+purpose, purpose); denied.Type != "error" || len(denied.Capabilities) != 0 {
			t.Fatal("readonly profile obtained managed index authority")
		}
	}
	settings.DuckDB.ReviewedWrites = true
	settings.Policy.ReadOnly = false
	ordinary := connect("ordinary", "")
	create := connect("table-create", "structure")
	owner := connect("art", protocol.DuckDBARTIndexPurpose)
	want := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBARTIndexCreateCapability}
	if ordinary.Type != "connect.result" || !slices.Contains(ordinary.Capabilities, protocol.DuckDBARTIndexCreateCapability) ||
		!slices.Contains(ordinary.Capabilities, protocol.DuckDBARTIndexDropCapability) || !slices.Contains(ordinary.Capabilities, protocol.DuckDBARTExpressionCapability) ||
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
	owner = connect("art-drop", protocol.DuckDBARTIndexDropPurpose)
	want[slices.Index(want, protocol.DuckDBARTIndexCreateCapability)] = protocol.DuckDBARTIndexDropCapability
	if owner.Type != "connect.result" || owner.TransactionStatus != "idle" || !slices.Equal(owner.Capabilities, want) {
		t.Fatal("dedicated ART removal owner did not retain its exact narrow scope")
	}
	send(protocol.Command{Type: "execute", RequestID: "raw-drop", QueryID: "raw-drop-q", SessionID: owner.SessionID,
		SQL: "DROP INDEX main.payload_idx"})
	if denied := read(); denied.Type != "error" || denied.Category != "capability" || !denied.SQLNotExecuted {
		t.Fatal("dedicated ART removal owner admitted raw DROP")
	}
	originalIndex := structure("structure.load", "load-drop", load, "").Baseline
	if originalIndex == nil || originalIndex.DuckDBARTIndexTableIdentity != base.DuckDBARTIndexTableIdentity ||
		len(originalIndex.Indexes) != 1 || originalIndex.Indexes[0].Name != "payload_idx" ||
		originalIndex.Indexes[0].Unique || originalIndex.Indexes[0].Supported ||
		!slices.Equal(originalIndex.Indexes[0].Columns, []string{"payload"}) {
		t.Fatal("ART removal Load did not expose the one original index and table identity")
	}
	dropDraft := tableedit.Draft{Columns: []tableedit.Column{}, AllowDestructive: true,
		Indexes: []tableedit.IndexEdit{{Action: "drop", Name: "payload_idx"}}}
	dropPlan := structure("structure.preview", "preview-drop", tableedit.Request{BaselineID: originalIndex.ID, Draft: &dropDraft}, "").Plan
	if dropPlan == nil || !dropPlan.Destructive || !slices.Equal(dropPlan.SQL, []string{"DROP INDEX \"native art\".\"main\".\"payload_idx\";"}) {
		t.Fatal("ART removal Preview did not render one reviewed native statement")
	}
	dropApply := tableedit.Apply{PlanID: dropPlan.ID, Digest: dropPlan.Digest, ExecutionID: "native-art-drop"}
	for _, phase := range []string{"unapproved", "approved", "replay"} {
		if phase == "approved" {
			send(protocol.Command{Type: "operation.assess", RequestID: "assess-drop", QueryID: "assess-drop-q", SessionID: owner.SessionID,
				Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &dropApply}}})
			approval := read()
			if approval.Assessment == nil || approval.Assessment.Decision != "confirm" || approval.Assessment.Authorization == "" ||
				len(approval.Assessment.Operations) != 1 || approval.Assessment.Operations[0].Kind != "destructive" {
				t.Fatal("ART removal did not require an exact destructive confirmation")
			}
			grant = approval.Assessment.Authorization
			outcome := structure("structure.apply", "apply-drop", tableedit.Request{Apply: &dropApply}, grant).Outcome
			if outcome == nil || outcome.State != "applied" || outcome.DroppedTarget || outcome.Observed == nil ||
				outcome.Observed.DuckDBARTIndexTableIdentity != originalIndex.DuckDBARTIndexTableIdentity ||
				outcome.Observed.Target != originalIndex.Target || len(outcome.Observed.Indexes) != 0 {
				t.Fatal("removal receipt changed the original table or reported a surviving index")
			}
			status := structure("structure.status", "status-drop", tableedit.Request{}, "").Outcome
			if status == nil || status.ExecutionID != outcome.ExecutionID || status.Observed == nil || status.Observed.ID != outcome.Observed.ID {
				t.Fatal("retained ART removal refreshed a different observation")
			}
			continue
		}
		authorization := ""
		if phase == "replay" {
			authorization = grant
		}
		send(protocol.Command{Type: "structure.apply", RequestID: phase + "-drop", QueryID: phase + "-drop-q", SessionID: owner.SessionID,
			Structure: &tableedit.Request{Apply: &dropApply}, Authorization: authorization})
		if refusal := read(); refusal.Type != "error" || refusal.Category != "policy" || !refusal.SQLNotExecuted {
			t.Fatal("unconfirmed or replayed ART removal acquired execution", phase)
		}
	}
	send(protocol.Command{Type: "execute", RequestID: "witness-drop", QueryID: "witness-drop-q", SessionID: ordinary.SessionID,
		SQL: "SELECT id,payload FROM main.witness ORDER BY id"})
	started, witnessed := read(), read()
	if started.Type != "query.started" || witnessed.Type != "query.result" || len(witnessed.Rows) != 3 ||
		witnessed.Rows[0][0] == nil || *witnessed.Rows[0][0] != "-9223372036854775808" ||
		witnessed.Rows[2][0] == nil || *witnessed.Rows[2][0] != "9223372036854775807" {
		t.Fatal("ordinary managed owner lost the unchanged exact BIGINT witness after removal")
	}

	owner = connect("computed", protocol.DuckDBARTIndexPurpose)
	computed := structure("structure.load", "load-computed", tableedit.Request{Target: &tableedit.Target{Schema: "main", Table: "contacts"}}, "").Baseline
	if computed == nil || len(computed.Indexes) != 0 {
		t.Fatal("computed index target was not loaded")
	}
	terms := []tableedit.DuckDBARTTerm{{Column: "email", Function: "lower"}, {Column: "tenant"}}
	computedDraft := tableedit.Draft{Columns: []tableedit.Column{}, AuthoringVersion: 3, Indexes: []tableedit.IndexEdit{
		{Action: "add", Name: "by_email", Unique: true, Definition: tableedit.DuckDBARTDefinition(terms)},
	}}
	computedPlan := structure("structure.preview", "preview-computed", tableedit.Request{BaselineID: computed.ID, Draft: &computedDraft}, "").Plan
	if computedPlan == nil || !computedPlan.Destructive || !slices.Equal(computedPlan.SQL, []string{`CREATE UNIQUE INDEX "by_email" ON "native art"."main"."contacts" USING ART ((system.main.lower("email")), "tenant");`}) {
		t.Fatal("computed index preview did not preserve the exact function and key order")
	}
	attempt := tableedit.Apply{PlanID: computedPlan.ID, Digest: computedPlan.Digest, ExecutionID: "native-art-expression"}
	send(protocol.Command{Type: "operation.assess", RequestID: "assess-computed", QueryID: "assess-computed-q", SessionID: owner.SessionID, Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &attempt}}})
	authorization := read().Assessment
	if authorization == nil || authorization.Decision != "confirm" || authorization.Authorization == "" || len(authorization.Operations) != 1 || authorization.Operations[0].Kind != "destructive" {
		t.Fatal("computed index did not require a separate confirmation")
	}
	receipt := structure("structure.apply", "apply-computed", tableedit.Request{Apply: &attempt}, authorization.Authorization).Outcome
	if receipt == nil || receipt.State != "applied" || receipt.Observed == nil || len(receipt.Observed.Indexes) != 1 || !receipt.Observed.Indexes[0].Unique {
		t.Fatal("computed index was not observed on the original table")
	}
	actual, ok := tableedit.DuckDBARTTerms(receipt.Observed.Indexes[0].Definition, receipt.Observed.Columns)
	if !ok || !slices.Equal(terms, actual) {
		t.Fatal("wire dropped or reordered the computed keys")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if reply := read(); reply.Type != "shutdown.ack" {
		t.Fatal("could not close disposable ART helper")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
