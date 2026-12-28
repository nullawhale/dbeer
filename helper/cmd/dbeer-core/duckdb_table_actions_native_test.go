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

func TestDuckDBFramedTableActionsBindNativeSourceAndDestructiveGrant(t *testing.T) {
	type scenario struct {
		Draft   tableedit.Draft
		Plan    tableedit.Plan
		Outcome tableedit.Outcome
	}
	var fixture struct {
		Version             int
		Capability, Purpose string
		Baseline            tableedit.Baseline
		Rename, Drop        scenario
	}
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-table-actions-v1.json")
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Version != 1 || fixture.Capability != protocol.DuckDBTableActionsCapability || fixture.Purpose != protocol.DuckDBTableActionsPurpose {
		t.Fatal("invalid reviewed table actions fixture", err)
	}
	path := filepath.Join(t.TempDir(), "reviewed structure.duckdb")
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `CREATE TABLE action_items(id BIGINT PRIMARY KEY,label VARCHAR);
	COMMENT ON TABLE action_items IS 'Reviewed objects';COMMENT ON COLUMN action_items.label IS 'Display name';
	INSERT INTO action_items VALUES(1,'X'),(2,NULL);`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal("could not create disposable table", err, closeErr)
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
	execute := func(command protocol.Command) protocol.Response {
		t.Helper()
		started = false
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
		timeout := time.NewTimer(45 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case reply, ok := <-replies:
				if !ok || reply.RequestID != command.RequestID {
					t.Fatal("table action lost its original request")
				}
				if reply.Type != "query.started" {
					return reply
				}
				started = true
			case <-timeout.C:
				t.Fatal("table action did not settle")
			}
		}
	}
	hello := execute(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if !slices.Contains(hello.Capabilities, fixture.Capability) {
		t.Fatal("missing table action capability")
	}
	connect := func(id, purpose string, managed bool) protocol.Response {
		return execute(protocol.Command{Type: "connect", RequestID: id, Connection: &protocol.Connection{
			Engine: "duckdb", SSLMode: "disable", SessionPurpose: purpose, DuckDB: &protocol.DuckDBSettings{Path: path, ReviewedWrites: managed}, Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: !managed},
		}})
	}
	if refused := connect("readonly", fixture.Purpose, false); refused.Type != "error" {
		t.Fatal("read-only profile obtained a DDL owner")
	}
	ordinary := connect("ordinary", "", true)
	if ordinary.Type != "connect.result" || !slices.Contains(ordinary.Capabilities, fixture.Capability) {
		t.Fatal("missing managed launch capability")
	}
	for _, example := range []scenario{fixture.Rename, fixture.Drop} {
		// In this live run the rename and removal scenarios share one file.
		// Bind removal to the object at the exact name returned by RENAME.
		if example.Draft.DropTable {
			if !slices.Equal(example.Plan.SQL, []string{`DROP TABLE "reviewed structure"."main"."action_items" RESTRICT;`}) {
				t.Fatal("unexpected removal fixture")
			}
			example.Plan.SQL = []string{`DROP TABLE "reviewed structure"."main"."new""items" RESTRICT;`}
		}
		id := example.Plan.ID
		owner := connect("owner-"+id, fixture.Purpose, true)
		if !slices.Equal(owner.Capabilities, []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability, protocol.DuckDBReviewedWriteCapability, fixture.Capability}) {
			t.Fatal("table action owner mixed operation scopes")
		}
		if raw := execute(protocol.Command{Type: "execute", RequestID: "raw-" + id, QueryID: "raw-" + id, SessionID: owner.SessionID, SQL: "DROP TABLE action_items"}); raw.Category != "capability" || started {
			t.Fatal("raw SQL reached a dedicated table owner")
		}
		structure := func(command, tag, grant string, request tableedit.Request) protocol.Response {
			return execute(protocol.Command{Type: "structure." + command, RequestID: tag + id, QueryID: tag + id, SessionID: owner.SessionID, Structure: &request, Authorization: grant})
		}
		load := structure("load", "load-", "", tableedit.Request{Target: &fixture.Baseline.Target})
		if load.Structure == nil || load.Structure.Baseline == nil || !started {
			t.Fatal("table action lost the requested baseline", load.Category)
		}
		base := load.Structure.Baseline
		sameShape := func(actual, expected tableedit.Baseline) bool {
			expected.ID, expected.Fingerprint, expected.DuckDBReconstructionTableIdentity = actual.ID, actual.Fingerprint, actual.DuckDBReconstructionTableIdentity
			return reflect.DeepEqual(actual, expected) && tableedit.IsDigest(actual.DuckDBReconstructionTableIdentity)
		}
		if !sameShape(*base, fixture.Baseline) {
			t.Fatal("native source metadata diverged from fixture")
		}
		invalid := example.Draft
		invalid.AllowDestructive = false
		if bad := structure("preview", "unapproved-", "", tableedit.Request{BaselineID: base.ID, Draft: &invalid}); bad.Type != "error" || started {
			t.Fatal("unreviewed table action dispatched")
		}
		preview := structure("preview", "preview-", "", tableedit.Request{BaselineID: base.ID, Draft: &example.Draft})
		if preview.Structure == nil || preview.Structure.Plan == nil || !started {
			t.Fatal("could not review table action", preview.Category)
		}
		plan := preview.Structure.Plan
		if !plan.Destructive || plan.Target != base.Target || plan.BaselineID != base.ID || !slices.Equal(plan.SQL, example.Plan.SQL) || !slices.Equal(plan.Risks, example.Plan.Risks) || plan.DroppedTarget != example.Plan.DroppedTarget || !reflect.DeepEqual(plan.ResultTarget, example.Plan.ResultTarget) {
			t.Fatal("scope or SQL changed during table action preview")
		}
		attempt := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "attempt-" + id}
		request := tableedit.Request{Apply: &attempt}
		if denied := structure("apply", "denied-", "", request); denied.Category != "policy" || started {
			t.Fatal("unapproved table DDL dispatched")
		}
		grant := execute(protocol.Command{Type: "operation.assess", SessionID: owner.SessionID, QueryID: "assess-" + id, RequestID: "assess-" + id, Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &attempt}}}).Assessment
		if grant == nil || grant.Decision != "confirm" || grant.Authorization == "" || len(grant.Operations) != 1 || grant.Operations[0].Kind != "destructive" {
			t.Fatal("missing mandatory destructive confirmation")
		}
		terminal := structure("apply", "apply-", grant.Authorization, request)
		if terminal.Structure == nil || terminal.Structure.Outcome == nil || !started {
			t.Fatal("missing retained acknowledgement", terminal.Category)
		}
		out := terminal.Structure.Outcome
		if out.State != "applied" || out.DroppedTarget != example.Outcome.DroppedTarget || out.RefreshError != "" || len(out.Steps) != 1 || out.Steps[0].State != "applied" {
			t.Fatal("unverified table action", out.State)
		}
		if out.DroppedTarget {
			if out.Observed != nil {
				t.Fatal("dropped table remained present")
			}
		} else if out.Observed == nil || !sameShape(*out.Observed, *example.Outcome.Observed) || out.Observed.DuckDBReconstructionTableIdentity != base.DuckDBReconstructionTableIdentity {
			t.Fatal("renamed table lost its original identity or shape")
		}
		if denied := structure("apply", "replay-", grant.Authorization, request); denied.Category != "policy" || started {
			t.Fatal("table DDL replayed")
		}
		if status := structure("status", "status-", "", tableedit.Request{}); status.Structure == nil || !reflect.DeepEqual(status.Structure.Outcome, out) {
			t.Fatal("retained table receipt changed")
		}
		if !out.DroppedTarget {
			fixture.Baseline.Target = out.Observed.Target
		}
	}
	if reply := execute(protocol.Command{Type: "shutdown", RequestID: "shutdown"}); reply.Type != "shutdown.ack" {
		t.Fatal("helper shutdown failed")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
