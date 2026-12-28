//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type reconstructionReceiptProbe struct {
	duckDBReconstructionOwner
	loseAck func(reviewedTxCommand) bool
}

func (p reconstructionReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyReconstruction(ctx, base, plan, p.loseAck)}
}

func openReconstructionOwners(t *testing.T) (duckDBReconstructionOwner, *Session) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native rebuild.duckdb")
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	peer, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	settings.SessionPurpose = protocol.DuckDBReconstructionPurpose
	owner, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	return owner.(duckDBReconstructionOwner), peer.(*Session)
}

func reviewedReconstructionPlan(t *testing.T, store *tableedit.Store, owner duckDBReconstructionOwner, target tableedit.Target,
	order []string) (*tableedit.Baseline, *tableedit.Plan, tableedit.Apply) {
	t.Helper()
	load, err := store.Load(t.Context(), owner, target)
	if err != nil || load.Baseline == nil || !load.Baseline.DuckDBReconstruction {
		t.Fatal("could not load exact reconstruction source", err)
	}
	draft := tableedit.Draft{AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true, ColumnOrder: order}
	preview, err := store.PreviewContext(t.Context(), owner, load.Baseline.ID, draft)
	if err != nil || preview.Plan == nil || len(preview.Plan.SQL) != 1 || !preview.Plan.Destructive ||
		strings.Count(preview.Plan.SQL[0], ";\n") != 3 || !strings.HasSuffix(preview.Plan.SQL[0], ";") {
		t.Fatal("could not review an exact aggregate reconstruction", err)
	}
	p := preview.Plan
	return load.Baseline, p, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID}
}

func TestDuckDBReviewedReconstructionPreservesExactCompositeRows(t *testing.T) {
	for _, tc := range []struct {
		name              string
		empty, loseCommit bool
	}{{name: "reorder"}, {name: "empty rebuild", empty: true}, {name: "unknown COMMIT", loseCommit: true}} {
		t.Run(tc.name, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			ctx := t.Context()
			target := tableedit.Target{Schema: "main", Table: `quoted " table`}
			managedFixtureSQL(t, peer.conn, `CREATE TABLE main."quoted "" table"
				(id BIGINT, note VARCHAR, payload BLOB, amount DECIMAL(38,12) NOT NULL, PRIMARY KEY (note,id));`)
			if !tc.empty {
				managedFixtureSQL(t, peer.conn, `INSERT INTO main."quoted "" table" VALUES
					(1,'first'||chr(0)||'é',from_base64('AP8='),12345678901234567890123456.123456789012),
					(2,'',NULL,-99999999999999999999999999.999999999999),
					(3,'third',from_base64(''),0);`)
			}
			order := []string{"payload", "id", "amount", "note"}
			if tc.empty {
				order = nil
			}
			var store tableedit.Store
			base, plan, apply := reviewedReconstructionPlan(t, &store, owner, target, order)
			stage := tableedit.DuckDBReconstructionStage(base.ID)
			if !strings.Contains(plan.SQL[0], `"native rebuild"."main".`+quoteCatalogIdentifier(stage)) ||
				!strings.Contains(plan.SQL[0], `PRIMARY KEY ("note", "id")`) ||
				!strings.Contains(plan.SQL[0], `"amount" DECIMAL(38,12) NOT NULL`) {
				t.Fatal("review did not show exact generated table, native PK and NOT NULL semantics")
			}
			projection := []tableReadColumn{{"id", "BIGINT"}, {"note", "VARCHAR"}, {"payload", "BLOB"}, {"amount", "DECIMAL(38,12)"}}
			external := duckDBReconstructionOwner{peer}
			peer.managedReconstruction = true
			before, err := external.readReconstruction(ctx, target, projection, nil)
			if err != nil {
				t.Fatal(err)
			}
			probe := reconstructionReceiptProbe{owner, func(command reviewedTxCommand) bool {
				return tc.loseCommit && command == reviewedCommitCommand
			}}
			result, err := store.Apply(ctx, probe, apply)
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 {
				t.Fatal("reconstruction lost its single aggregate terminal", err)
			}
			out := result.Outcome
			if tc.loseCommit {
				if out.State != "outcomeUnknown" || out.Steps[0].State != "unknown" || out.Observed != nil ||
					out.RefreshError == "" || owner.conn.Ptr != nil {
					t.Fatal("unknown COMMIT was replayed, read back or marked known")
				}
			} else if out.State != "applied" || out.Observed == nil || out.Observed.NativeTargetID == base.NativeTargetID ||
				out.Observed.Scope != base.Scope || !reflect.DeepEqual(base.Keys, out.Observed.Keys) {
				t.Fatalf("known reconstruction lost verified metadata or physical identity: %+v", out)
			} else if reloaded, err := owner.StructureLoad(ctx, target); err != nil || reloaded.Fingerprint != out.Observed.Fingerprint {
				t.Fatal("the observed fingerprint did not use the committed column order", err)
			}
			after, err := external.readReconstruction(ctx, target, projection, nil)
			if err != nil || before.rows != after.rows || before.digest != after.digest || before.table.tableOID == after.table.tableOID ||
				!external.reconstructionStageAbsent(ctx, target.Schema, stage) {
				t.Fatal("independent peer could not verify the committed exact copy and stage cleanup", err)
			}
			if !tc.empty && after.table.typedColumns[0].name != "payload" {
				t.Fatal("native physical column order did not change")
			}
			if _, err := store.Apply(ctx, probe, apply); err == nil || !reflect.DeepEqual(store.Status().Outcome, out) {
				t.Fatal("execution status was rewritten or replayed")
			}
		})
	}
}

func TestDuckDBReconstructionAddsAnOrderedForeignKey(t *testing.T) {
	for _, scenario := range []string{"applied", "orphan", "stale parent"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			ctx := t.Context()
			managedFixtureSQL(t, peer.conn, `CREATE TABLE "parent key"(code VARCHAR, bucket INTEGER, PRIMARY KEY(bucket, code));
				INSERT INTO "parent key" VALUES ('ok'||chr(0)||'x', 3);
				CREATE TABLE child(id BIGINT PRIMARY KEY, label VARCHAR, group_id INTEGER, data BLOB);
				INSERT INTO child VALUES (1, 'ok'||chr(0)||'x', 3, from_hex('0001')), (2, NULL, NULL, from_hex(''));`)
			if scenario == "orphan" {
				managedFixtureSQL(t, peer.conn, `UPDATE child SET group_id=99 WHERE id=1`)
			}
			target := tableedit.Target{Schema: "main", Table: "child"}
			key := tableedit.KeyEdit{Action: "add", Kind: "foreign", Name: "FOREIGN", Columns: []string{"group_id", "label"},
				Reference: &tableedit.Target{Schema: "main", Table: "parent key"}, ReferenceColumns: []string{"bucket", "code"},
				OnUpdate: "NO ACTION", OnDelete: "NO ACTION"}
			draft := tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{key}}
			var store tableedit.Store
			load, err := store.Load(ctx, owner, target)
			if err != nil {
				t.Fatal(err)
			}
			preview, err := store.PreviewContext(ctx, owner, load.Baseline.ID, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive ||
				!strings.Contains(preview.Plan.SQL[0], `FOREIGN KEY ("group_id", "label") REFERENCES "parent key" ("bucket", "code")`) {
				t.Fatal("could not review the exact foreign key", err)
			}
			if scenario == "stale parent" {
				managedFixtureSQL(t, peer.conn, `DROP TABLE "parent key";
					CREATE TABLE "parent key"(code VARCHAR, bucket INTEGER, PRIMARY KEY(bucket, code));
					INSERT INTO "parent key" VALUES ('ok'||chr(0)||'x', 3);`)
			}
			plan := preview.Plan
			result, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: plan.ID})
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 {
				t.Fatal("foreign key lost its aggregate outcome", err)
			}
			out := result.Outcome
			if scenario == "applied" {
				if out.State != "applied" || out.Observed == nil || out.Observed.NativeTargetID == load.Baseline.NativeTargetID ||
					!reflect.DeepEqual(out.Observed.Keys, tableedit.DuckDBReconstructionKeys(*load.Baseline, &key)) {
					t.Fatalf("foreign key or reconstructed lineage was not verified: %+v", out)
				}
				requireDuckDBConstraintViolation(t, peer, `UPDATE child SET group_id=99 WHERE id=1`)
				return
			}
			want := "rolledBack"
			if scenario == "stale parent" {
				want = "notStarted"
			}
			current, err := owner.StructureLoad(ctx, target)
			if err != nil || current.NativeTargetID != load.Baseline.NativeTargetID || out.Steps[0].State != want || out.Observed != nil {
				t.Fatalf("refused foreign key changed the original or fabricated a receipt: %+v, %v", out, err)
			}
		})
	}
}

func TestDuckDBReconstructionBackfillsExactRequiredScalars(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dataType tableedit.DataType
		value    string
	}{
		{"integer", tableedit.DataType{Kind: "integer"}, "-2147483648"},
		{"bigint", tableedit.DataType{Kind: "bigint"}, "-9223372036854775808"},
		{"boolean", tableedit.DataType{Kind: "boolean"}, "false"},
		{"decimal", tableedit.DataType{Kind: "numeric", Precision: 38, Scale: 38}, "0.12345678901234567890123456789012345678"},
		{"text", tableedit.DataType{Kind: "text"}, "quoted 'é'\x00tail"},
		{"empty text", tableedit.DataType{Kind: "text"}, ""},
		{"copy or fallback", tableedit.DataType{Kind: "text"}, "missing"},
		{"blob", tableedit.DataType{Kind: "blob"}, "AID/"},
		{"empty blob", tableedit.DataType{Kind: "blob"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			ctx := t.Context()
			managedFixtureSQL(t, peer.conn, `CREATE TABLE source(id INTEGER PRIMARY KEY, "a\b""label" VARCHAR);
				INSERT INTO source VALUES (1, 'original'||chr(0)||'tail'), (2,NULL);`)
			target := tableedit.Target{Schema: "main", Table: "source"}
			backfill := tableedit.DuckDBBackfill{Column: tableedit.Column{
				Name: `new "value`, Type: tc.dataType, Default: tableedit.Default{Kind: "none"}}, Value: tc.value}
			if tc.name == "copy or fallback" {
				backfill.Source = `a\b"label`
			}
			var store tableedit.Store
			load, err := store.Load(ctx, owner, target)
			if err != nil {
				t.Fatal(err)
			}
			preview, err := store.PreviewContext(ctx, owner, load.Baseline.ID, backfill.Draft())
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive || !strings.Contains(preview.Plan.SQL[0], backfill.Expression()) {
				t.Fatal("could not review exact backfill SQL", err)
			}
			plan := preview.Plan
			result, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: plan.ID})
			if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || result.Outcome.Observed == nil {
				t.Fatalf("the typed backfill did not publish an exact observation: %+v, %v", result.Outcome, err)
			}
			observed := result.Outcome.Observed
			if reloaded, err := owner.StructureLoad(ctx, target); err != nil || reloaded.Fingerprint != observed.Fingerprint {
				t.Fatal("the observed fingerprint omitted the committed backfill", err)
			}
			if len(observed.Columns) != 3 || observed.Columns[2].Nullable || observed.Columns[2].DefaultExpression != nil ||
				observed.NativeTargetID == load.Baseline.NativeTargetID || !reflect.DeepEqual(observed.Columns[:2], load.Baseline.Columns) {
				t.Fatal("the backfill changed existing columns or left a default")
			}
			if backfill.Source != "" {
				_, rows, err := peer.catalogQuery(ctx, `SELECT "new ""value" FROM source ORDER BY id`)
				if err != nil || len(rows) != 2 || rows[0][0] != "original\x00tail" || rows[1][0] != "missing" {
					t.Fatal("COALESCE failed to preserve original text bytes or to replace NULL", err)
				}
			}
			requireDuckDBConstraintViolation(t, peer, `INSERT INTO source(id) VALUES (3)`)
		})
	}
}

func TestDuckDBReviewedReconstructionRefusesStaleDataAndRollsBackStage(t *testing.T) {
	owner, peer := openReconstructionOwners(t)
	ctx := t.Context()
	target := tableedit.Target{Schema: "main", Table: "witness"}
	managedFixtureSQL(t, peer.conn, `CREATE TABLE witness(id BIGINT PRIMARY KEY, label VARCHAR);
		INSERT INTO witness VALUES (1, 'before'||chr(0)||'exact')`)
	order := []string{"label", "id"}
	var store tableedit.Store
	base, _, apply := reviewedReconstructionPlan(t, &store, owner, target, order)
	managedFixtureSQL(t, peer.conn, `UPDATE witness SET label='before'||chr(0)||'changed'`)
	if reply, err := store.Apply(ctx, owner, apply); err != nil || reply.Outcome == nil ||
		reply.Outcome.Steps[0].State != "notStarted" || !owner.reconstructionStageAbsent(ctx, "main", tableedit.DuckDBReconstructionStage(base.ID)) {
		t.Fatal("stale source bytes reached staging", err)
	}
	base, _, apply = reviewedReconstructionPlan(t, &store, owner, target, order)
	stage := tableedit.DuckDBReconstructionStage(base.ID)
	managedFixtureSQL(t, peer.conn, "CREATE TABLE "+quoteCatalogIdentifier(stage)+"(sentinel BIGINT)")
	if reply, err := store.Apply(ctx, owner, apply); err != nil || reply.Outcome == nil ||
		reply.Outcome.Steps[0].State != "notStarted" || owner.reconstructionStageAbsent(ctx, "main", stage) {
		t.Fatal("an occupied staging name was accessed by reconstruction", err)
	}
	managedFixtureSQL(t, peer.conn, "DROP TABLE "+quoteCatalogIdentifier(stage))

	base, _, apply = reviewedReconstructionPlan(t, &store, owner, target, order)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	stagedSteps := 0
	probe := reconstructionReceiptProbe{owner, func(command reviewedTxCommand) bool {
		if command == reviewedApplyCommand {
			stagedSteps++
			if stagedSteps == 3 {
				cancel()
			}
		}
		return false
	}}
	reply, err := store.Apply(run, probe, apply)
	if err != nil || stagedSteps != 3 || reply.Outcome == nil || reply.Outcome.State != "cancelled" || reply.Outcome.Steps[0].State != "rolledBack" ||
		!owner.reconstructionStageAbsent(ctx, "main", tableedit.DuckDBReconstructionStage(base.ID)) {
		t.Fatal("cancellation after native DROP did not retain known rollback", err)
	}
	current, err := owner.StructureLoad(ctx, target)
	if err != nil || current.NativeTargetID != base.NativeTargetID || current.Fingerprint != base.Fingerprint {
		t.Fatal("rollback changed the original native table or exact bytes", err)
	}
}

func TestDuckDBReviewedReconstructionFencesDependenciesAndEvidenceBounds(t *testing.T) {
	owner, peer := openReconstructionOwners(t)
	ctx := t.Context()
	target := tableedit.Target{Schema: "main", Table: "witness"}
	managedFixtureSQL(t, peer.conn, "CREATE TABLE witness(id BIGINT PRIMARY KEY, label VARCHAR)")
	for _, dependency := range []struct{ name, create, remove string }{
		{"oversize table comment", "COMMENT ON TABLE witness IS '" + strings.Repeat("x", 4097) + "'", "COMMENT ON TABLE witness IS NULL"},
		{"oversize column comment", "COMMENT ON COLUMN witness.label IS '" + strings.Repeat("x", 4097) + "'", "COMMENT ON COLUMN witness.label IS NULL"},
		{"dependent view", "CREATE VIEW dependent AS SELECT * FROM witness", "DROP VIEW dependent"},
		{"dependent macro", "CREATE MACRO dependent() AS TABLE SELECT * FROM witness", "DROP MACRO dependent"},
		{"incoming foreign key", "CREATE TABLE dependent(id BIGINT REFERENCES witness(id))", "DROP TABLE dependent"},
		{"unreviewed index", "CREATE INDEX dependent ON witness((reverse(label)))", "DROP INDEX dependent"},
	} {
		t.Run(dependency.name, func(t *testing.T) {
			managedFixtureSQL(t, peer.conn, dependency.create)
			if _, err := owner.StructureLoad(ctx, target); err == nil {
				t.Fatal("dependency or stored metadata was admitted to reconstruction")
			}
			managedFixtureSQL(t, peer.conn, dependency.remove)
		})
	}
	managedFixtureSQL(t, peer.conn, "INSERT INTO witness SELECT id,NULL FROM range(1001) AS input(id)")
	if _, err := owner.StructureLoad(ctx, target); err == nil {
		t.Fatal("table beyond the reconstruction row limit was admitted")
	}
	managedFixtureSQL(t, peer.conn, "DELETE FROM witness WHERE id=1000")
	if _, err := owner.StructureLoad(ctx, target); err != nil {
		t.Fatal("could not short-read the exact row boundary", err)
	}
	managedFixtureSQL(t, peer.conn, "DELETE FROM witness; INSERT INTO witness SELECT id,repeat('x',450000) FROM range(18) AS input(id)")
	if _, err := owner.StructureLoad(ctx, target); err != nil {
		t.Fatal("complete exact evidence below the byte bound was refused", err)
	}
	managedFixtureSQL(t, peer.conn, "INSERT INTO witness VALUES (18,repeat('x',450000))")
	if _, err := owner.StructureLoad(ctx, target); err == nil {
		t.Fatal("table beyond the exact value-byte evidence limit was admitted")
	}
	t.Run("referencing trigger", func(t *testing.T) {
		owner, peer := openReconstructionOwners(t)
		managedFixtureSQL(t, peer.conn, `CREATE TABLE witness(id BIGINT PRIMARY KEY, label VARCHAR);
			CREATE TABLE events(id BIGINT);
			CREATE TRIGGER dependent AFTER INSERT ON events FOR EACH STATEMENT INSERT INTO witness VALUES (1, NULL)`)
		if _, err := owner.StructureLoad(t.Context(), target); err == nil {
			t.Fatal("a trigger with a dependency on the source table was admitted")
		}
	})
}

func TestDuckDBReconstructionChangesExistingForeignKey(t *testing.T) {
	for _, scenario := range []string{"drop", "replace", "orphan", "stale source", "stale parent", "unknown commit"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			ctx := t.Context()
			managedFixtureSQL(t, peer.conn, `CREATE TABLE parent (a INTEGER, b BIGINT, PRIMARY KEY (b, a));
				CREATE TABLE alternative (id BIGINT PRIMARY KEY);
				CREATE TABLE child (id BIGINT PRIMARY KEY, num INTEGER, ref BIGINT, data BLOB,
					FOREIGN KEY (ref, num) REFERENCES parent (b, a));
				INSERT INTO parent VALUES (2,1);
				INSERT INTO child VALUES (1,2,1,from_hex('00ff')), (2,NULL,NULL,NULL);`)
			if scenario != "orphan" {
				managedFixtureSQL(t, peer.conn, "INSERT INTO alternative VALUES (1)")
			}
			target := tableedit.Target{Schema: "main", Table: "child"}
			var store tableedit.Store
			load, err := store.Load(ctx, owner, target)
			if err != nil || load.Baseline == nil || len(load.Baseline.Keys) != 2 {
				t.Fatal("could not load exact ordered source relationship", err)
			}
			existing := tableedit.DuckDBExistingForeignKey(*load.Baseline)
			if !reflect.DeepEqual(existing.Columns, []string{"ref", "num"}) ||
				!reflect.DeepEqual(existing.ReferenceColumns, []string{"b", "a"}) {
				t.Fatal("wrong native key order")
			}
			same := *existing
			same.Action = "replace"
			for _, invalid := range []tableedit.Draft{
				{AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true},
				{AllowDestructive: true, Keys: []tableedit.KeyEdit{*existing}},
				{AllowDestructive: true, Keys: []tableedit.KeyEdit{same}},
			} {
				if _, err := store.PreviewContext(ctx, owner, load.Baseline.ID, invalid); err == nil {
					t.Fatal("accepted implicit removal or unchanged mapping")
				}
			}
			edit := tableedit.KeyEdit{Action: "replace", Kind: "foreign", Name: "FOREIGN", Columns: []string{"ref"},
				Reference: &tableedit.Target{Schema: "main", Table: "alternative"}, ReferenceColumns: []string{"id"},
				OnUpdate: "NO ACTION", OnDelete: "NO ACTION"}
			if scenario == "drop" || scenario == "unknown commit" {
				edit = tableedit.KeyEdit{Action: "drop", Kind: "foreign", Name: "FOREIGN"}
			}
			draft := tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{edit}}
			preview, err := store.PreviewContext(ctx, owner, load.Baseline.ID, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive || len(preview.Plan.SQL) != 1 ||
				strings.Contains(preview.Plan.SQL[0], "FOREIGN KEY") != (edit.Action == "replace") {
				t.Fatal("foreign key edit did not produce the expected review", err)
			}
			if scenario == "stale source" {
				managedFixtureSQL(t, peer.conn, "INSERT INTO child VALUES (3,NULL,NULL,NULL)")
			}
			if scenario == "stale parent" {
				managedFixtureSQL(t, peer.conn, "DROP TABLE alternative; CREATE TABLE alternative(id BIGINT PRIMARY KEY); INSERT INTO alternative VALUES (1)")
			}
			p := preview.Plan
			probe := reconstructionReceiptProbe{owner, func(command reviewedTxCommand) bool {
				return scenario == "unknown commit" && command == reviewedCommitCommand
			}}
			result, err := store.Apply(ctx, probe, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID})
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 || !reflect.DeepEqual(store.Status(), result) {
				t.Fatal("missing aggregate receipt", err)
			}
			out := result.Outcome
			switch scenario {
			case "unknown commit":
				if out.State != "outcomeUnknown" || out.Observed != nil || owner.conn.Ptr != nil {
					t.Fatal("lost commit acknowledgement reported a known result")
				}
			case "drop", "replace":
				if out.State != "applied" || out.Observed == nil ||
					!reflect.DeepEqual(out.Observed.Keys, tableedit.DuckDBReconstructionKeys(*load.Baseline, &edit)) {
					t.Fatal("did not verify exact key change", out.Steps[0].State, out.RefreshError)
				}
				if scenario == "replace" {
					managedFixtureSQL(t, peer.conn, "INSERT INTO alternative VALUES (5); INSERT INTO child VALUES (3,3,5,NULL)")
				} else {
					managedFixtureSQL(t, peer.conn, "INSERT INTO child VALUES (3,3,5,NULL)")
				}
			default:
				expected := "notStarted"
				if scenario == "orphan" {
					expected = "rolledBack"
				}
				current, err := owner.StructureLoad(ctx, target)
				if err != nil || out.Steps[0].State != expected || out.Observed != nil ||
					current.NativeTargetID != load.Baseline.NativeTargetID || !reflect.DeepEqual(current.Keys, load.Baseline.Keys) {
					t.Fatal("rejected operation did not retain the original table", err, out.Steps[0].State)
				}
			}
		})
	}
}

func TestDuckDBReconstructionNumericConversion(t *testing.T) {
	for _, tc := range []struct {
		name, original, converted, value, expected string
		target                                     tableedit.DataType
	}{
		{"round", "DECIMAL(38,5)", "DECIMAL(20,2)", "-9007199254740993.12500", "-9007199254740993.13", tableedit.DataType{Kind: "numeric", Precision: 20, Scale: 2}},
		{"integral", "DECIMAL(12,2)", "INTEGER", "27.50", "28", tableedit.DataType{Kind: "integer"}},
		{"unsigned to signed", "UINTEGER", "BIGINT", "4294967295", "4294967295", tableedit.DataType{Kind: "bigint"}},
		{"largest unsigned", "UBIGINT", "UHUGEINT", "18446744073709551615", "18446744073709551615", tableedit.DataType{Kind: "duckdbUHugeInt"}},
		{"signed128 to narrow", "HUGEINT", "SMALLINT", "-32768", "-32768", tableedit.DataType{Kind: "duckdbSmallInt"}},
		{"unsigned128 overflow", "UHUGEINT", "HUGEINT", "340282366920938463463374607431768211455", "", tableedit.DataType{Kind: "duckdbHugeInt"}},
		{"negative to unsigned", "TINYINT", "UTINYINT", "-1", "", tableedit.DataType{Kind: "duckdbUTinyInt"}},
		{"tiny decimal", "DECIMAL(8,3)", "USMALLINT", "65534.500", "65535", tableedit.DataType{Kind: "duckdbUSmallInt"}},
		{"signed to unsigned", "INTEGER", "UINTEGER", "2147483647", "2147483647", tableedit.DataType{Kind: "duckdbUInteger"}},
		{"signed lower bound", "HUGEINT", "TINYINT", "-128", "-128", tableedit.DataType{Kind: "duckdbTinyInt"}},
		{"to unsigned bigint", "HUGEINT", "UBIGINT", "18446744073709551615", "18446744073709551615", tableedit.DataType{Kind: "duckdbUBigInt"}},
		{"wide", "INTEGER", "BIGINT", "-2147483648", "-2147483648", tableedit.DataType{Kind: "bigint"}},
		{"overflow", "BIGINT", "INTEGER", "2147483648", "", tableedit.DataType{Kind: "integer"}},
		{"rounded overflow", "DECIMAL(10,4)", "DECIMAL(3,2)", "9.9999", "", tableedit.DataType{Kind: "numeric", Precision: 3, Scale: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			ctx := t.Context()
			managedFixtureSQL(t, peer.conn, `CREATE TABLE numbers (id BIGINT PRIMARY KEY, "a""b" `+tc.original+`, raw BLOB);
				INSERT INTO numbers VALUES (1,'`+tc.value+`',from_hex('00ff')), (2,NULL,from_hex(''));`)
			target := tableedit.Target{Schema: "main", Table: "numbers"}
			var store tableedit.Store
			load, err := store.Load(ctx, owner, target)
			if err != nil {
				t.Fatal(err)
			}
			draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: `a"b`, Type: &tc.target}}}
			preview, err := store.PreviewContext(ctx, owner, load.Baseline.ID, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive || len(preview.Plan.Risks) != 2 ||
				!strings.Contains(preview.Plan.SQL[0], `CAST("a""b" AS `+tc.converted+")") {
				t.Fatal("numeric conversion preview did not retain the exact cast and loss warning", err)
			}
			plan := preview.Plan
			result, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: plan.ID})
			if err != nil || result.Outcome == nil || !reflect.DeepEqual(store.Status(), result) {
				t.Fatal("missing conversion status", err)
			}
			after, err := owner.StructureLoad(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			if tc.expected == "" {
				if after.NativeTargetID != load.Baseline.NativeTargetID || after.Fingerprint != load.Baseline.Fingerprint || result.Outcome.Observed != nil ||
					result.Outcome.Steps[0].State != "rolledBack" {
					t.Fatal("overflow did not roll back", result.Outcome.Steps[0].State)
				}
				return
			}
			if result.Outcome.State != "applied" || result.Outcome.Observed == nil || after.Columns[1].NativeType != tc.converted ||
				after.NativeTargetID == load.Baseline.NativeTargetID {
				t.Fatal("numeric conversion failed", result.Outcome.State)
			}
			_, rows, err := peer.catalogQuery(ctx, `SELECT CAST("a""b" AS VARCHAR), system.main.hex(raw) FROM numbers ORDER BY id`)
			if err != nil || len(rows) != 2 || rows[0][0] != tc.expected || rows[1][0] != nil || rows[0][1] != "00FF" || rows[1][1] != "" {
				t.Fatal("numeric conversion changed NULL, BLOB or the rounded result", err)
			}
		})
	}
}
