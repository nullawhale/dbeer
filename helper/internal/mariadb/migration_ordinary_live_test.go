package mariadb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBMigrationOrdinaryLive(t *testing.T) {
	for _, scenario := range []string{"applied", "replacedBefore", "replacedAfter", "occupied", "nativeRejected", "unknown", "dependent"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			ns := dataIntegrationSettings(t).Database
			qualify := func(target tableedit.Target) string { return QuoteIdentifier(ns) + "." + QuoteIdentifier(target.Table) }
			prefix := fmt.Sprintf("ordinary_%d_", owner.connectionID)
			appendTarget := tableedit.Target{Schema: ns, Table: prefix + "append"}
			renameTarget := tableedit.Target{Schema: ns, Table: prefix + "original"}
			destination := tableedit.Target{Schema: ns, Table: prefix + "renamed"}
			child := tableedit.Target{Schema: ns, Table: prefix + "child"}
			qA, qR, qD, qC := qualify(appendTarget), qualify(renameTarget), qualify(destination), qualify(child)
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+qC+","+qA+","+qR+","+qD)
			definition := "(id INT PRIMARY KEY,amount BIGINT DEFAULT NULL, raw_data VARBINARY(8) DEFAULT NULL, KEY retained_amount (amount)) ENGINE=InnoDB"
			for _, target := range []string{qA, qR} {
				dataRun(t, peer, "CREATE TABLE "+target+definition)
				dataRun(t, peer, "INSERT INTO "+target+" VALUES(3,9007199254740993,x'00ff5c27'),(4,NULL,NULL)")
			}
			dataRun(t, owner, "SELECT LAST_INSERT_ID(18446744073709551610)")
			if scenario == "dependent" {
				dataRun(t, peer, "CREATE TABLE "+qC+" (id INT PRIMARY KEY, fk INT, FOREIGN KEY(fk) REFERENCES "+qR+"(id)) ENGINE=InnoDB")
			}
			column := tableedit.Column{Name: "appended", Type: tableedit.DataType{Kind: "bigint"}, Nullable: true, Default: tableedit.Default{Kind: "null"}}
			draft := tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{
				{ID: "rename", Target: renameTarget, After: []string{"append"}, Draft: tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{}, RenameTable: &destination.Table}},
				{ID: "append", Target: appendTarget, Draft: tableedit.Draft{Columns: []tableedit.Column{column}}},
			}}
			var store tableedit.MigrationStore
			plan, err := store.Preview(ctx, owner, draft)
			if scenario == "dependent" {
				if err == nil || plan.Plan != nil {
					t.Fatal("rename silently accepted an unselected inbound foreign key")
				}
				return
			}
			if err != nil || plan.Plan == nil || len(plan.Plan.Steps) != 2 || plan.Plan.Destructive {
				t.Fatalf("ordinary migration could not be reviewed: %v", err)
			}
			for i, want := range []string{
				mariaDBDDLPrefix + "ALTER TABLE " + qA + " ADD COLUMN " + QuoteIdentifier(column.Name) + " BIGINT DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;",
				mariaDBDDLPrefix + "ALTER TABLE " + qR + " RENAME TO " + qD + ", ALGORITHM=INSTANT, LOCK=EXCLUSIVE;",
			} {
				step := plan.Plan.Steps[i]
				if step.Atomic || len(step.SQL) != 1 || step.SQL[0] != want {
					t.Fatalf("incorrect reviewed native unit or order at %d: %q", i, step.SQL)
				}
			}
			request := tableedit.Apply{PlanID: plan.Plan.ID, Digest: plan.Plan.Digest, ExecutionID: tableedit.Token()}
			originalA, err := owner.StructureLoad(ctx, appendTarget)
			if err != nil || originalA.NativeTargetID == "" || len(originalA.Columns) != 3 {
				t.Fatal("preview changed append target")
			}
			originalR, err := owner.StructureLoad(ctx, renameTarget)
			if err != nil || originalR.NativeTargetID == "" {
				t.Fatal("preview changed the rename source")
			}
			absentDestination := destination
			absentDestination.Create = true
			captured := false
			for _, b := range plan.Plan.Baselines {
				captured = captured || b.Target == absentDestination
			}
			if !captured {
				t.Fatal("rename destination was not retained as absent")
			}
			exactRows := func(q string) [][]*string {
				return dataRun(t, peer, "SELECT id,amount,HEX(raw_data) FROM "+q+" ORDER BY id").Rows
			}
			beforeA, beforeR := exactRows(qA), exactRows(qR)
			if scenario == "replacedBefore" {
				dataRun(t, peer, "DROP TABLE "+qA)
				dataRun(t, peer, "CREATE TABLE "+qA+definition)
				replacement, err := owner.StructureLoad(ctx, appendTarget)
				if err != nil || replacement.Fingerprint != originalA.Fingerprint || replacement.NativeTargetID == originalA.NativeTargetID {
					t.Fatal("expected same-definition physical replacement")
				}
			}
			if scenario == "replacedAfter" {
				owner.afterStructureStep = func(_ int) {
					owner.afterStructureStep = nil
					dataRun(t, peer, "DROP TABLE "+qA)
					dataRun(t, peer, "CREATE TABLE "+qA+strings.Replace(definition, ", KEY", ", appended BIGINT DEFAULT NULL, KEY", 1))
				}
			}
			if scenario == "occupied" || scenario == "nativeRejected" || scenario == "unknown" {
				owner.afterStructureStep = func(_ int) {
					owner.afterStructureStep = nil
					switch scenario {
					case "occupied":
						dataRun(t, peer, "CREATE TABLE "+qD+definition)
					case "nativeRejected":
						owner.structureExecuteOverride = func(run func() error) error {
							dataRun(t, peer, "CREATE TABLE "+qD+definition)
							return run()
						}
					case "unknown":
						owner.structureExecuteOverride = func(run func() error) error {
							if err := run(); err != nil {
								return err
							}
							return errors.New("test lost the native acknowledgement")
						}
					}
				}
			}
			result, err := store.Apply(ctx, owner, request)
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 2 {
				t.Fatalf("ordinary migration did not return its retained results: %v", err)
			}
			outcome := result.Outcome
			wantTerminal, wantAppend, wantRename := "applied", "applied", "applied"
			switch scenario {
			case "replacedBefore":
				wantTerminal, wantAppend, wantRename = "failed", "notStarted", "notStarted"
			case "replacedAfter", "occupied":
				wantTerminal, wantAppend, wantRename = "partiallyApplied", "applied", "notStarted"
			case "nativeRejected":
				wantTerminal, wantAppend, wantRename = "partiallyApplied", "applied", "failed"
			case "unknown":
				wantTerminal, wantAppend, wantRename = "outcomeUnknown", "applied", "unknown"
			}
			if outcome.State != wantTerminal || outcome.Steps[0].Statements[0].State != wantAppend || outcome.Steps[1].Statements[0].State != wantRename {
				t.Fatalf("unexpected ordinary receipt %s: %+v", outcome.State, outcome.Steps)
			}
			if scenario == "applied" {
				afterA, errA := owner.StructureLoad(ctx, appendTarget)
				afterR, errR := owner.StructureLoad(ctx, destination)
				missing := renameTarget
				missing.Create = true
				absent, missingErr := owner.StructureLoad(ctx, missing)
				lastID := dataRun(t, owner, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows
				if errA != nil || errR != nil || missingErr != nil || !absent.Target.Create ||
					afterA.NativeTargetID != originalA.NativeTargetID || afterR.NativeTargetID != originalR.NativeTargetID ||
					!reflect.DeepEqual(afterA.Indexes, originalA.Indexes) || !reflect.DeepEqual(afterR.Indexes, originalR.Indexes) ||
					!reflect.DeepEqual(beforeA, exactRows(qA)) || !reflect.DeepEqual(beforeR, exactRows(qD)) ||
					*lastID[0][0] != "18446744073709551610" ||
					len(dataRun(t, peer, "SELECT 1 FROM "+qA+" WHERE appended IS NOT NULL").Rows) != 0 {
					t.Fatal("native identities, retained rows/keys, new NULLs, or old name differ")
				}
				oldAbsent, exactDestination := false, false
				for _, observed := range outcome.Steps[1].Observed {
					oldAbsent = oldAbsent || observed.Target == missing
					exactDestination = exactDestination || observed.Target == destination
				}
				if !oldAbsent || !exactDestination {
					t.Fatal("receipt omitted the distinct old-name absence or new-name observation")
				}
			} else if scenario == "unknown" {
				moved, err := peer.StructureLoad(ctx, destination)
				if err != nil || moved.NativeTargetID != originalR.NativeTargetID || !owner.closed.Load() {
					t.Fatal("uncertain completion did not retire the original owner or preserve the native witness")
				}
			} else if unchanged, err := owner.StructureLoad(ctx, renameTarget); err != nil || unchanged.NativeTargetID != originalR.NativeTargetID {
				t.Fatal("a refused successor renamed the source")
			}
			if receipt := store.Status().Outcome; receipt == nil || receipt.ExecutionID != request.ExecutionID || !reflect.DeepEqual(receipt.Steps, outcome.Steps) {
				t.Fatal("original terminal receipt was not retained")
			}
			if _, err := store.Apply(ctx, owner, request); err == nil {
				t.Fatal("the consumed native migration could be replayed")
			}
			if scenario == "occupied" || scenario == "nativeRejected" {
				native := peer.Execute(ctx, protocol.Command{SQL: "SELECT id FROM " + qD})
				if native.Type != "query.result" || len(native.Rows) != 0 {
					t.Fatal("the concurrent destination was overwritten")
				}
			}
		})
	}
}

func TestMariaDBMigrationOrdinaryDefersUnsupportedLive(t *testing.T) {
	ctx := context.Background()
	owner := schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("ordinary_deferred_%d", owner.connectionID)}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, owner, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB")
	defer dataRun(t, owner, "DROP TABLE "+q)
	column := tableedit.Column{Name: "proposed", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"}}
	for _, scenario := range []string{"mixed", "notNull", "default", "twoColumns", "text", "create"} {
		t.Run(scenario, func(t *testing.T) {
			var store tableedit.MigrationStore
			intent := tableedit.MigrationObject{ID: "unsupported", Target: target, Draft: tableedit.Draft{Columns: []tableedit.Column{column}}}
			switch scenario {
			case "mixed":
				name := target.Table + "_renamed"
				intent.Draft.AuthoringVersion = 2
				intent.Draft.RenameTable = &name
			case "notNull":
				intent.Draft.Columns[0].Nullable = false
				intent.Draft.Columns[0].Default = tableedit.Default{Kind: "none"}
			case "default":
				value := "1"
				intent.Draft.Columns[0].Default = tableedit.Default{Kind: "numeric", Value: &value}
			case "twoColumns":
				second := column
				second.Name = "second"
				intent.Draft.Columns = append(intent.Draft.Columns, second)
			case "text":
				intent.Draft.Columns[0].Type = tableedit.DataType{Kind: "text"}
			case "create":
				intent.Target.Create = true
				intent.Target.Table += "_empty"
			}
			plan, err := store.Preview(ctx, owner, tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{intent}})
			if err == nil || plan.Plan != nil {
				t.Fatal("unreviewed ordinary MariaDB migration shape was accepted")
			}
		})
	}
}

func TestMariaDBMigrationRenameGrantGuardLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	source := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("ordinary_grants_%d", owner.connectionID)}
	destination := source.Table + "_vacant"
	qSource := QuoteIdentifier(source.Schema) + "." + QuoteIdentifier(source.Table)
	qDestination := QuoteIdentifier(source.Schema) + "." + QuoteIdentifier(destination)
	principal := fmt.Sprintf("'ordinary_grant_%d'@'127.0.0.1'", owner.connectionID)
	dataRun(t, peer, "CREATE USER "+principal)
	defer dataRun(t, peer, "DROP USER "+principal)
	dataRun(t, peer, "CREATE TABLE "+qSource+" (id INT PRIMARY KEY) ENGINE=InnoDB")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+qSource+","+qDestination)
	original, err := owner.StructureLoad(ctx, source)
	if err != nil || original.NativeTargetID == "" {
		t.Fatal("expected original physical table identity")
	}
	draft := tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{
		{ID: "rename", Target: source, Draft: tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{}, RenameTable: &destination}},
	}}
	var store tableedit.MigrationStore
	for ordinal, grant := range []string{"SELECT (id) ON " + qSource, "CREATE ON " + qDestination} {
		dataRun(t, peer, "GRANT "+grant+" TO "+principal)
		if plan, err := store.Preview(ctx, owner, draft); err == nil || plan.Plan != nil || !strings.Contains(err.Error(), "both names") {
			t.Fatalf("rename guard %d did not explicitly reject scoped grant: plan=%t error=%v", ordinal, plan.Plan != nil, err)
		}
		dataRun(t, peer, "REVOKE "+grant+" FROM "+principal)
	}
	plan, err := store.Preview(ctx, owner, draft)
	if err != nil || plan.Plan == nil {
		t.Fatalf("clean original rename could not be reviewed: %v", err)
	}
	dataRun(t, peer, "GRANT CREATE ON "+qDestination+" TO "+principal)
	request := tableedit.Apply{PlanID: plan.Plan.ID, Digest: plan.Plan.Digest, ExecutionID: tableedit.Token()}
	result, err := store.Apply(ctx, owner, request)
	unchanged, loadErr := owner.StructureLoad(ctx, source)
	if err != nil || result.Outcome == nil || result.Outcome.State != "failed" || result.Outcome.Steps[0].Statements[0].State != "notStarted" ||
		loadErr != nil || unchanged.NativeTargetID != original.NativeTargetID {
		t.Fatalf("a grant added after review did not prevent dispatch: %+v %v", result.Outcome, err)
	}
}
