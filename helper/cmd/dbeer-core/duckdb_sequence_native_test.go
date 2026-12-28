//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedSequenceCreateRequiresAnExclusiveReviewedPair(t *testing.T) {
	testDuckDBFramedCreatePair(t, "duckdb-sequence-create-v1.json")
}

func TestDuckDBFramedEnumCreateRequiresAnExclusiveReviewedPair(t *testing.T) {
	testDuckDBFramedCreatePair(t, "duckdb-enum-create-v1.json")
}

func testDuckDBFramedCreatePair(t *testing.T, name string) {
	t.Helper()
	var fixture struct {
		Purpose, Capability, SQL, Expression string
		Draft                                tableedit.Draft
		Target                               tableedit.Target
	}
	data, err := os.ReadFile(filepath.Join("../../../protocol/fixtures", name))
	if err != nil || json.Unmarshal(data, &fixture) != nil {
		t.Fatal("invalid fixture", err)
	}
	path := filepath.Join(t.TempDir(), "reviewed structure.duckdb")
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(t.Context()); err != nil || db.Close() != nil {
		t.Fatal("could not initialize scratch database", err)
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
	started := false
	send := func(command protocol.Command) protocol.Response {
		t.Helper()
		started = false
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
		timer := time.NewTimer(45 * time.Second)
		defer timer.Stop()
		for {
			select {
			case reply, ok := <-replies:
				if !ok || reply.RequestID != command.RequestID {
					t.Fatal("mismatched reply")
				}
				if reply.Type != "query.started" {
					return reply
				}
				started = true
			case <-timer.C:
				t.Fatal("paired creation did not settle")
			}
		}
	}
	hello := send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if !slices.Contains(hello.Capabilities, fixture.Capability) {
		t.Fatal("missing capability")
	}
	connect := func(id, purpose string, managed bool) protocol.Response {
		return send(protocol.Command{Type: "connect", RequestID: id, Connection: &protocol.Connection{
			Engine: "duckdb", SSLMode: "disable", SessionPurpose: purpose, DuckDB: &protocol.DuckDBSettings{Path: path, ReviewedWrites: managed},
			Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: !managed},
		}})
	}
	if refused := connect("read-only", fixture.Purpose, false); refused.Type != "error" {
		t.Fatal("read-only profile obtained a DDL owner")
	}
	ordinary := connect("ordinary", "", true)
	owner := connect("pair", fixture.Purpose, true)
	if !slices.Contains(ordinary.Capabilities, fixture.Capability) || !slices.Equal(owner.Capabilities,
		[]string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability, protocol.DuckDBReviewedWriteCapability, fixture.Capability}) {
		t.Fatal("unexpected owner scope", owner.Category)
	}
	if raw := send(protocol.Command{Type: "execute", RequestID: "raw", QueryID: "raw", SessionID: owner.SessionID, SQL: "CREATE SEQUENCE outside"}); raw.Category != "capability" || started {
		t.Fatal("raw DDL reached a dedicated owner")
	}
	structure := func(kind, id, grant string, request tableedit.Request) protocol.Response {
		return send(protocol.Command{Type: "structure." + kind, SessionID: owner.SessionID, QueryID: id, RequestID: id, Structure: &request, Authorization: grant})
	}
	load := structure("load", "load", "", tableedit.Request{Target: &fixture.Target})
	if load.Structure == nil || load.Structure.Baseline == nil {
		t.Fatal("missing baseline", load.Category)
	}
	base := load.Structure.Baseline
	plain := fixture.Draft.WithoutDuckDBSequence().WithoutDuckDBEnum()
	if denied := structure("preview", "plain", "", tableedit.Request{BaselineID: base.ID, Draft: &plain}); denied.Category != "capability" || started {
		t.Fatal("plain CREATE accepted by pair owner")
	}
	preview := structure("preview", "preview", "", tableedit.Request{BaselineID: base.ID, Draft: &fixture.Draft})
	if preview.Structure == nil || preview.Structure.Plan == nil || !slices.Equal(preview.Structure.Plan.SQL, []string{fixture.SQL}) {
		t.Fatal("missing exact atomic preview", preview.Category)
	}
	plan := preview.Structure.Plan
	attempt := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "exec"}
	request := tableedit.Request{Apply: &attempt}
	if denied := structure("apply", "denied", "", request); denied.Category != "policy" || started {
		t.Fatal("unapproved pair dispatched")
	}
	assessment := send(protocol.Command{Type: "operation.assess", SessionID: owner.SessionID, QueryID: "assess", RequestID: "assess",
		Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &attempt}}}).Assessment
	if assessment == nil || assessment.Authorization == "" {
		t.Fatal("missing grant")
	}
	applied := structure("apply", "apply", assessment.Authorization, request)
	if applied.Structure == nil || applied.Structure.Outcome == nil || !started {
		t.Fatal("missing outcome", applied.Category)
	}
	out := applied.Structure.Outcome
	if out.State != "applied" || out.Observed == nil {
		t.Fatal("missing paired observation", out.State)
	}
	if fixture.Draft.DuckDBEnum != nil {
		if !reflect.DeepEqual(fixture.Draft.DuckDBEnum, out.Observed.DuckDBEnum) ||
			!reflect.DeepEqual(tableedit.DuckDBEnumColumns(fixture.Draft), out.Observed.Columns) {
			t.Fatal("missing exact enum dictionaries")
		}
	} else if out.Observed.Columns[1].DefaultExpression == nil || *out.Observed.Columns[1].DefaultExpression != fixture.Expression {
		t.Fatal("missing observed sequence default", out.State)
	}
	if replay := structure("apply", "replay", assessment.Authorization, request); replay.Category != "policy" || started {
		t.Fatal("pair replayed")
	}
	if retained := structure("status", "status", "", tableedit.Request{}); retained.Structure == nil || !reflect.DeepEqual(retained.Structure.Outcome, out) {
		t.Fatal("retained receipt changed")
	}
	writer.Close()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("helper shutdown timed out")
	}
}
