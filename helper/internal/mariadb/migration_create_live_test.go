package mariadb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func migrationCreateDraft(target tableedit.Target) tableedit.MigrationDraft {
	return tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{
		{ID: "create", Target: target, Draft: tableedit.Draft{
			Columns: []tableedit.Column{
				{Name: "id", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}},
				{Name: "value", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"}},
			},
			Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id"}}},
		}},
	}}
}

func TestMariaDBMigrationCreateRetainsOnlyNativeAcknowledgementLive(t *testing.T) {
	for _, scenario := range []string{"acknowledged", "replacedAfterAck", "droppedAfterAck", "occupiedBefore", "nativeCollision", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			name := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("migration_create_%d", owner.connectionID), Create: true}
			target := name
			target.Create = false
			qualified := QuoteIdentifier(name.Schema) + "." + QuoteIdentifier(name.Table)
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+qualified)
			var store tableedit.MigrationStore
			preview, err := store.Preview(ctx, owner, migrationCreateDraft(name))
			if err != nil || preview.Plan == nil || len(preview.Plan.Steps) != 1 || len(preview.Plan.Baselines) != 1 {
				t.Fatalf("standalone CREATE review unavailable: %v", err)
			}
			retained := preview.Plan
			step := retained.Steps[0]
			sql := mariaDBDDLPrefix + "CREATE TABLE " + qualified + " (" + QuoteIdentifier("id") + " BIGINT NOT NULL, " + QuoteIdentifier("value") + " INT DEFAULT NULL, PRIMARY KEY (" + QuoteIdentifier("id") + ")) ENGINE=InnoDB;"
			if step.Phase != "object" || step.Atomic || step.Target != name || retained.Baselines[0].Target != name ||
				!reflect.DeepEqual(step.SQL, []string{sql}) || retained.Destructive {
				t.Fatalf("review did not contain only the exact native CREATE: %+v", step)
			}
			if unchanged, err := peer.StructureLoad(ctx, name); err != nil || !unchanged.Target.Create {
				t.Fatal("Preview changed the destination")
			}

			var otherIdentity string
			occupy := func() {
				dataRun(t, peer, sql)
				dataRun(t, peer, "INSERT INTO "+qualified+" VALUES (9007199254740993,NULL)")
				other, err := peer.StructureLoad(ctx, target)
				if err != nil || other.NativeTargetID == "" {
					t.Fatal("equivalent foreign table identity unavailable")
				}
				otherIdentity = other.NativeTargetID
			}
			dispatched := false
			switch scenario {
			case "replacedAfterAck", "droppedAfterAck":
				owner.afterStructureStep = func(_ int) {
					owner.afterStructureStep = nil
					first, err := peer.StructureLoad(ctx, target)
					if err != nil || first.NativeTargetID == "" {
						t.Fatal("native acknowledgement did not create a table")
					}
					dataRun(t, peer, "DROP TABLE "+qualified)
					if scenario == "replacedAfterAck" {
						occupy()
						replacement, err := peer.StructureLoad(ctx, target)
						if err != nil || replacement.NativeTargetID == first.NativeTargetID || replacement.Fingerprint != first.Fingerprint {
							t.Fatal("fixture did not replace original with an equivalent new InnoDB table")
						}
					}
				}
			case "occupiedBefore":
				occupy()
				owner.structureExecuteOverride = func(run func() error) error { dispatched = true; return run() }
			case "nativeCollision":
				owner.structureExecuteOverride = func(run func() error) error {
					occupy()
					dispatched = true
					return run()
				}
			case "unknown":
				owner.structureExecuteOverride = func(run func() error) error {
					if err := run(); err != nil {
						return err
					}
					return io.ErrUnexpectedEOF
				}
			}

			invocation := tableedit.Apply{PlanID: retained.ID, Digest: retained.Digest, ExecutionID: tableedit.Token()}
			reply, err := store.Apply(ctx, owner, invocation)
			if err != nil || reply.Outcome == nil || len(reply.Outcome.Steps) != 1 {
				t.Fatalf("retained CREATE receipt unavailable: %v", err)
			}
			outcome := reply.Outcome
			wantState, wantStatement := "applied", "applied"
			switch scenario {
			case "occupiedBefore":
				wantState, wantStatement = "failed", "notStarted"
				if dispatched {
					t.Fatal("owner dispatched after pre-dispatch name drift")
				}
			case "nativeCollision":
				wantState, wantStatement = "failed", "failed"
				if !dispatched || !strings.Contains(outcome.Steps[0].Statements[0].Message, "42S01") {
					t.Fatal("late native name collision was not classified as an acknowledged rejection")
				}
			case "unknown":
				wantState, wantStatement = "outcomeUnknown", "unknown"
				if !owner.closed.Load() {
					t.Fatal("lost acknowledgement failed to retire the original owner")
				}
			}
			receipt := outcome.Steps[0]
			if outcome.State != wantState || receipt.Statements[0].State != wantStatement || len(receipt.Observed) != 0 ||
				!outcome.ReconciliationRequired || outcome.ExecutionID != invocation.ExecutionID ||
				!reflect.DeepEqual(store.Status().Outcome, outcome) {
				t.Fatalf("unexpected CREATE acknowledgement or attached name evidence: %+v", outcome)
			}
			if _, err := store.Apply(ctx, owner, invocation); err == nil {
				t.Fatal("the consumed review was replayed")
			}
			if otherIdentity != "" {
				current, err := peer.StructureLoad(ctx, target)
				rows := dataRun(t, peer, "SELECT CAST(id AS CHAR),"+QuoteIdentifier("value")+" FROM "+qualified).Rows
				if err != nil || current.NativeTargetID != otherIdentity || len(rows) != 1 || *rows[0][0] != "9007199254740993" || rows[0][1] != nil {
					t.Fatal("the independently created table or its contents were replaced")
				}
			}
			if scenario == "unknown" {
				present, err := peer.StructureLoad(ctx, target)
				if err != nil || present.NativeTargetID == "" {
					t.Fatal("lost-ACK fixture did not create the table on the server")
				}
				if _, err := store.Reconcile(ctx, owner); err == nil || !reflect.DeepEqual(store.Status().Outcome.Steps[0], receipt) {
					t.Fatal("retired owner reconciled or rewrote the unknown receipt")
				}
				return
			}

			reconciled, err := store.Reconcile(ctx, owner)
			if err != nil || reconciled.Plan != nil || len(reconciled.Observed) != 1 || reconciled.Outcome.ReconciliationRequired {
				t.Fatalf("explicit read-only reconciliation unavailable: %v", err)
			}
			current := reconciled.Observed[0]
			if current.Target.Create != (scenario == "droppedAfterAck") || current.NativeTargetID != "" ||
				!reflect.DeepEqual(reconciled.Outcome.Steps[0], receipt) || reconciled.Outcome.State != wantState {
				t.Fatal("reconciliation conflated current name evidence with native acknowledgement")
			}
			if !current.Target.Create && (len(current.Keys) != 1 || current.Keys[0].Name != "PRIMARY" ||
				!reflect.DeepEqual(current.Keys[0].Columns, []string{"id"}) || len(current.Columns) != 2 || current.Columns[0].Nullable ||
				!current.Columns[1].Nullable || current.Facts.Table.Storage.Value == nil || *current.Facts.Table.Storage.Value != "InnoDB") {
				t.Fatal("the explicit observation did not contain the current plain InnoDB primary-key definition")
			}
			if _, err := store.Resolve(invocation); err == nil {
				t.Fatal("fresh name observation conferred replay authority")
			}
			encoded, _ := json.Marshal(reconciled)
			if strings.Contains(string(encoded), "NativeTargetID") || strings.Contains(string(encoded), "MariaDBMigrationCreate") {
				t.Fatal("private engine evidence was serialized")
			}
		})
	}
}

func TestMariaDBMigrationCreateRefusesMixedAndUnmodeledIntentLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("migration_create_reject_%d", owner.connectionID), Create: true}
	existing := target
	existing.Create = false
	existing.Table += "_existing"
	q := QuoteIdentifier(existing.Schema) + "." + QuoteIdentifier(existing.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB")
	defer dataRun(t, peer, "DROP TABLE "+q)
	for _, scenario := range []string{"mixed", "dependent", "twoCreates", "noKey", "foreign", "nullableKey", "composite", "computed", "duplicateName", "type"} {
		t.Run(scenario, func(t *testing.T) {
			draft := migrationCreateDraft(target)
			operation := &draft.Objects[0].Draft
			switch scenario {
			case "mixed", "dependent":
				appendObject := tableedit.MigrationObject{ID: "append", Target: existing, Draft: tableedit.Draft{
					Columns: []tableedit.Column{{Name: "later", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"}}},
				}}
				if scenario == "dependent" {
					appendObject.After = []string{"create"}
				}
				draft.Objects = append(draft.Objects, appendObject)
			case "twoCreates":
				later := draft.Objects[0]
				later.ID = "second"
				later.Target.Table += "_second"
				draft.Objects = append(draft.Objects, later)
			case "noKey":
				operation.Keys = nil
			case "foreign":
				operation.Keys[0] = tableedit.KeyEdit{Action: "add", Kind: "foreign", Name: "linked", Columns: []string{"id"}, Reference: &existing, ReferenceColumns: []string{"id"}, OnUpdate: "RESTRICT", OnDelete: "RESTRICT"}
			case "nullableKey":
				operation.Columns[0].Nullable = true
			case "composite":
				operation.Columns[1].Nullable = false
				operation.Columns[1].Default.Kind = "none"
				operation.Keys[0].Columns = append(operation.Keys[0].Columns, "value")
			case "computed":
				value := "1 + 2"
				operation.AuthoringVersion = 2
				operation.Columns[1].Default = tableedit.Default{Kind: "expression", Value: &value}
			case "duplicateName":
				operation.Columns[1].Name = "ID"
			case "type":
				operation.Columns[1].Type = tableedit.DataType{Kind: "text"}
			}
			var store tableedit.MigrationStore
			if preview, err := store.Preview(ctx, owner, draft); err == nil || preview.Plan != nil {
				t.Fatal("unreviewed ordinary CREATE shape received execution authority")
			}
			if after, err := owner.StructureLoad(ctx, target); err != nil || !after.Target.Create {
				t.Fatal("unsupported preview changed the destination")
			}
		})
	}
}
