//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedTypedRowsUseExactBrowseAndGrant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "typed-grid.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.ExecContext(t.Context(), `CREATE TABLE typed_rows(
		id BIGINT, note VARCHAR, data BLOB, amount DECIMAL(38,18), active BOOLEAN, qty INTEGER NOT NULL,
		tenant VARCHAR, PRIMARY KEY (tenant, id));
		INSERT INTO typed_rows VALUES
		(1, 'a' || chr(0) || 'b', from_hex('0080ff'), 1, false, -2147483648, 't' || chr(0) || 'a'),
		(1, 'a' || chr(0) || 'b', from_hex('0080ff'), 1, false, -2147483648, 't' || chr(0) || 'b')`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}

	input, send := io.Pipe()
	receive, output := io.Pipe()
	defer input.Close()
	defer send.Close()
	defer receive.Close()
	defer output.Close()
	ended := make(chan error, 1)
	go func() { ended <- run(input, output) }()
	replies := make(chan protocol.Response, 4)
	go func() {
		defer close(replies)
		decoder := json.NewDecoder(receive)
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
	encoder := json.NewEncoder(send)
	var started bool
	execute := func(command protocol.Command) protocol.Response {
		t.Helper()
		started = false
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case response, ok := <-replies:
				if !ok || response.RequestID != command.RequestID {
					t.Fatal("typed grid lost framed request correlation")
				}
				if response.Type != "query.started" {
					return response
				}
				started = true
			case <-timer.C:
				t.Fatalf("typed grid command %s did not settle", command.Type)
			}
		}
	}
	const capability = protocol.DuckDBReviewedTypedRowsCapability
	if hello := execute(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version}); hello.Type != "hello.ack" ||
		!slices.Contains(hello.Capabilities, capability) || !slices.Contains(hello.Capabilities, protocol.DuckDBReconstructionCapability) {
		t.Fatal("the OFD-enabled helper did not negotiate typed grid changes")
	}
	connect := func(id, purpose string, managed bool) protocol.Response {
		t.Helper()
		owner := execute(protocol.Command{Type: "connect", RequestID: id, Connection: &protocol.Connection{
			Engine: "duckdb", SSLMode: "disable", SessionPurpose: purpose,
			DuckDB: &protocol.DuckDBSettings{Path: path, ReviewedWrites: managed},
			Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: !managed},
		}})
		if owner.Type != "connect.result" || slices.Contains(owner.Capabilities, capability) != (managed && purpose == "") {
			t.Fatalf("typed grid capability escaped its ordinary managed owner: %s/%s", owner.Type, owner.Category)
		}
		return owner
	}
	readonly := connect("read-only", "", false)
	if closed := execute(protocol.Command{Type: "disconnect", RequestID: "close-readonly", SessionID: readonly.SessionID}); closed.Type != "disconnect.ack" {
		t.Fatal("could not retire the read-only fixture owner")
	}
	owner := connect("managed", "", true)
	connect("structure", "structure", true)
	browse := func(id string) protocol.Response {
		t.Helper()
		result := execute(protocol.Command{Type: "catalog", RequestID: id, QueryID: id, SessionID: owner.SessionID,
			ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
				Kind: "browse", Schema: "main", Object: "typed_rows", ObjectKind: "table",
			}})
		if result.Type != "query.result" || result.Source == nil || result.Source.SourceServerIdentity == "" ||
			len(result.Source.Columns) != 7 || len(result.NativeValues) != 2 {
			t.Fatalf("typed Browse did not issue editable provenance: %s/%s", result.Type, result.Category)
		}
		if result.Source.Columns[0].PrimaryKey != 2 || result.Source.Columns[0].Editable ||
			result.Source.Columns[6].PrimaryKey != 1 || result.Source.Columns[6].Editable {
			t.Fatal("typed Browse lost native composite key order or allowed key edits")
		}
		return result
	}
	grid := browse("load")
	columns := make([]protocol.SnapshotColumn, 0, len(grid.Columns))
	for _, col := range grid.Columns {
		columns = append(columns, protocol.SnapshotColumn{Name: col.Name, Engine: col.Engine, NativeType: col.NativeType})
	}
	value := func(kind, text string) protocol.CellValue { return protocol.CellValue{Kind: kind, Value: &text} }
	const exact = "99999999999999999999.998877665544332211"
	original := []protocol.CellValue{
		value("text", "1"), value("text", "a\x00b"), value("binary", "AID/"),
		value("text", "1.000000000000000000"), value("text", "false"), value("text", "-2147483648"),
		value("text", "t\x00a"),
	}
	assignments := []protocol.ColumnAssignment{
		{Column: "note", Value: value("text", "")}, {Column: "data", Value: value("binary", "")},
		{Column: "amount", Value: value("text", exact)}, {Column: "active", Value: protocol.CellValue{Kind: "null"}},
	}
	request := protocol.ChangesRequest{Schema: "main", Table: "typed_rows", Columns: columns,
		SourceServerIdentity: grid.Source.SourceServerIdentity,
		Changes:              []protocol.RowChange{{Kind: "update", Original: original, Values: assignments}}}
	preview := execute(protocol.Command{Type: "changes.preview", RequestID: "preview", QueryID: "preview", SessionID: owner.SessionID, Changes: &request})
	if preview.Type != "query.result" || len(preview.Rows) != 1 || preview.Rows[0][0] == nil || *preview.Rows[0][0] != "update" {
		t.Fatalf("the exact typed batch could not be previewed: %s/%s", preview.Type, preview.Category)
	}
	grant := func(id string) string {
		t.Helper()
		reply := execute(protocol.Command{Type: "operation.assess", RequestID: id, QueryID: id, SessionID: owner.SessionID,
			Operations: []protocol.OperationRequest{{Type: "changes.apply", Changes: &request}}})
		if reply.Assessment == nil || reply.Assessment.Authorization == "" {
			t.Fatalf("typed preview lost its approval route: %s/%s", reply.Type, reply.Category)
		}
		return reply.Assessment.Authorization
	}
	altered := request
	altered.Changes = []protocol.RowChange{{Kind: "update", Original: original, Values: []protocol.ColumnAssignment{
		{Column: "note", Value: value("text", "unreviewed")},
	}}}
	apply := func(id, authorization string, changes *protocol.ChangesRequest) protocol.Response {
		return execute(protocol.Command{Type: "changes.apply", RequestID: id, QueryID: id, SessionID: owner.SessionID,
			Changes: changes, Authorization: authorization})
	}
	if result := apply("changed", grant("first-grant"), &altered); result.Category != "policy" || started {
		t.Fatalf("changed grant did not refuse before dispatch: %s/%s", result.Type, result.Category)
	}
	authorization := grant("exact-grant")
	if result := apply("apply", authorization, &request); result.Type != "query.result" || result.AppliedChangeCount == nil || *result.AppliedChangeCount != 1 {
		t.Fatalf("typed batch did not commit exactly one update: %s/%s", result.Type, result.Category)
	}
	if result := apply("replay", authorization, &request); result.Category != "policy" || started {
		t.Fatal("typed grant was reusable after Apply")
	}
	observedRows := browse("observed").NativeValues
	observed := observedRows[0]
	if observed[1].Kind != "text" || observed[1].Value == nil || *observed[1].Value != "" ||
		observed[2].Kind != "binary" || observed[2].Value == nil || *observed[2].Value != "" ||
		observed[3].Kind != "decimal" || observed[3].Value == nil || *observed[3].Value != exact || observed[4].Kind != "null" {
		t.Fatal("framed typed update lost empty text, empty BLOB, exact decimal or NULL")
	}
	if other := observedRows[1]; other[1].Value == nil || *other[1].Value != "a\x00b" ||
		other[6].Value == nil || *other[6].Value != "t\x00b" {
		t.Fatal("framed typed update changed a second row sharing a primary key component")
	}

	// A rebuilt table gets a new native identity even when every row stays exact.
	rebuild := connect("rebuild-owner", protocol.DuckDBReconstructionPurpose, true)
	want := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBReconstructionCapability}
	if !slices.Equal(rebuild.Capabilities, want) || !slices.Contains(owner.Capabilities, protocol.DuckDBReconstructionCapability) {
		t.Fatal("reconstruction capability escaped its dedicated owner")
	}
	if reply := execute(protocol.Command{Type: "execute", RequestID: "raw-rebuild", QueryID: "raw-rebuild",
		SessionID: rebuild.SessionID, SQL: "SELECT 1"}); reply.Category != "capability" || started {
		t.Fatal("a reconstruction owner admitted ordinary SQL")
	}
	structure := func(kind, id, grant string, request tableedit.Request) protocol.Response {
		return execute(protocol.Command{Type: kind, RequestID: id, QueryID: id, SessionID: rebuild.SessionID,
			Authorization: grant, Structure: &request})
	}
	loaded := structure("structure.load", "rebuild-load", "", tableedit.Request{Target: &tableedit.Target{Schema: "main", Table: "typed_rows"}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil {
		t.Fatalf("reconstruction could not load the exact original table: %s/%s", loaded.Type, loaded.Category)
	}
	base := loaded.Structure.Baseline
	draft := tableedit.Draft{Columns: []tableedit.Column{}, AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true}
	rebuildPreview := structure("structure.preview", "rebuild-preview", "", tableedit.Request{BaselineID: base.ID, Draft: &draft})
	if rebuildPreview.Structure == nil || rebuildPreview.Structure.Plan == nil {
		t.Fatal("reconstruction did not preview a reviewed native group")
	}
	plan := rebuildPreview.Structure.Plan
	if !plan.Destructive || len(plan.SQL) != 1 || strings.Count(plan.SQL[0], "\n") != 3 {
		t.Fatal("reconstruction did not bind four statements to one destructive operation")
	}
	invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "rebuild-attempt"}
	applyRequest := tableedit.Request{Apply: &invocation}
	if refused := structure("structure.apply", "unconfirmed-rebuild", "", applyRequest); refused.Category != "policy" || started {
		t.Fatal("reconstruction dispatched without confirmation")
	}
	decision := execute(protocol.Command{Type: "operation.assess", RequestID: "assess-rebuild", QueryID: "assess-rebuild", SessionID: rebuild.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &invocation}}})
	if decision.Assessment == nil || decision.Assessment.Decision != "confirm" || decision.Assessment.Authorization == "" {
		t.Fatal("reconstruction did not request exact destructive confirmation")
	}
	terminal := structure("structure.apply", "apply-rebuild", decision.Assessment.Authorization, applyRequest)
	if terminal.Structure == nil || terminal.Structure.Outcome == nil || terminal.Structure.Outcome.State != "applied" ||
		len(terminal.Structure.Outcome.Steps) != 1 || terminal.Structure.Outcome.Observed == nil ||
		terminal.Structure.Outcome.Observed.DuckDBReconstructionTableIdentity == base.DuckDBReconstructionTableIdentity {
		t.Fatalf("acknowledged rebuild did not retain one receipt on the new native table: %s/%s", terminal.Type, terminal.Category)
	}
	status := structure("structure.status", "status-rebuild", "", tableedit.Request{})
	if status.Structure == nil || !reflect.DeepEqual(status.Structure.Outcome, terminal.Structure.Outcome) {
		t.Fatal("reconstruction status changed its terminal receipt")
	}
	fresh := browse("rebuilt-grid")
	if !reflect.DeepEqual(fresh.NativeValues, observedRows) || fresh.Source.SourceServerIdentity == request.SourceServerIdentity {
		t.Fatal("rebuilt Browse changed original values or reused retired grid provenance")
	}
	request.Changes = []protocol.RowChange{{Kind: "delete", Original: []protocol.CellValue{
		value("text", "1"), value("text", "a\x00b"), value("binary", "AID/"), value("text", "1.000000000000000000"),
		value("text", "false"), value("text", "-2147483648"), value("text", "t\x00b"),
	}}}
	stale := execute(protocol.Command{Type: "changes.preview", RequestID: "old-grid", QueryID: "old-grid", SessionID: owner.SessionID, Changes: &request})
	if stale.Type != "error" || stale.Category != "conflict" {
		t.Fatal("the original grid could still authorize changes after reconstruction")
	}
	if response := execute(protocol.Command{Type: "shutdown", RequestID: "shutdown"}); response.Type != "shutdown.ack" {
		t.Fatal("typed grid fixture helper failed to shut down")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
