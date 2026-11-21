//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type createMigrationProbe struct {
	actor, peer *Session
	targets     [2]tableedit.Target
	drafts      [2]tableedit.Draft
	statements  [2]reviewedStatement
	original    [][][]any
}

func newCreateMigrationProbe(t *testing.T) *createMigrationProbe {
	t.Helper()
	actor, peer := reviewedCreateOwners(t)
	managedFixtureSQL(t, peer.conn, `CREATE TABLE main.original_parent(id BIGINT PRIMARY KEY, amount DECIMAL(38,9));
		CREATE TABLE main.original_child(id BIGINT PRIMARY KEY, inherited BIGINT REFERENCES main.original_parent(id), payload BLOB);
		CREATE INDEX original_child_payload ON main.original_child(payload);
		CREATE VIEW main.original_links AS SELECT p.id, p.amount, c.payload
		  FROM main.original_parent p JOIN main.original_child c ON p.id = c.inherited;
		INSERT INTO main.original_parent VALUES
		  (-9223372036854775808, -12345678901234567890123456789.123456789),
		  (9223372036854775807, NULL);
		INSERT INTO main.original_child VALUES
		  (1,-9223372036854775808,from_hex('00ff')), (2,9223372036854775807,NULL), (3,NULL,from_hex(''))`)
	first := tableedit.Target{Schema: "main", Table: `New "Records`, Create: true}
	second := tableedit.Target{Schema: "main", Table: "Later Witness", Create: true}
	column := func(name string, nullable bool) tableedit.Column {
		return tableedit.Column{Name: name, Nullable: nullable, Type: tableedit.DataType{Kind: "bigint"},
			Default: tableedit.Default{Kind: "none"}}
	}
	draft := func(columns []tableedit.Column, pk string) tableedit.Draft {
		return tableedit.Draft{Columns: columns, Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{pk}}}}
	}
	probe := &createMigrationProbe{actor: actor, peer: peer, targets: [2]tableedit.Target{first, second},
		drafts: [2]tableedit.Draft{draft([]tableedit.Column{column("id", false), column("amount", true)}, "id"),
			draft([]tableedit.Column{column("ordered payload", true), column("distinct PK", false)}, "distinct PK")}}
	probe.original = probe.snapshot(t)
	wanted := []string{
		`CREATE TABLE "reviewed structure"."main"."New ""Records" ("id" BIGINT NOT NULL, "amount" BIGINT, PRIMARY KEY ("id"));`,
		`CREATE TABLE "reviewed structure"."main"."Later Witness" ("ordered payload" BIGINT, "distinct PK" BIGINT NOT NULL, PRIMARY KEY ("distinct PK"));`,
	}
	for i, target := range probe.targets {
		base, err := actor.StructureLoad(t.Context(), target)
		if err != nil {
			t.Fatal("cannot prove native target absence", err)
		}
		plan, err := actor.StructurePrepare(t.Context(), base, probe.drafts[i])
		if err != nil || len(plan.SQL) != 1 || plan.SQL[0] != wanted[i] {
			t.Fatal("existing reviewed CREATE renderer did not produce the exact qualified intent", err)
		}
		probe.statements[i] = reviewedStatement{sql: plan.SQL[0], kind: db.StatementTypeCreate}
	}
	return probe
}

func (p *createMigrationProbe) snapshot(t *testing.T) [][][]any {
	t.Helper()
	var before [][][]any
	for _, sql := range []string{
		`SELECT table_name, database_oid, schema_oid, table_oid, sql FROM system.main.duckdb_tables()
		 WHERE database_name=system.main.current_database() AND schema_name='main'
		 AND table_name IN ('original_parent','original_child') ORDER BY table_name`,
		`SELECT view_oid, sql FROM system.main.duckdb_views()
		 WHERE database_name=system.main.current_database() AND schema_name='main' AND view_name='original_links'`,
		`SELECT index_oid, table_oid, sql FROM system.main.duckdb_indexes()
		 WHERE database_name=system.main.current_database() AND schema_name='main' AND index_name='original_child_payload'`,
		`SELECT table_oid, constraint_type, constraint_text FROM system.main.duckdb_constraints()
		 WHERE database_name=system.main.current_database() AND schema_name='main'
		 AND table_name IN ('original_parent','original_child') ORDER BY table_name,constraint_type,constraint_text`,
		`SELECT id, CAST(amount AS VARCHAR) FROM main.original_parent ORDER BY id`,
		`SELECT id,inherited,system.main.hex(payload) FROM main.original_child ORDER BY id`,
		`SELECT id,CAST(amount AS VARCHAR),system.main.hex(payload) FROM main.original_links ORDER BY id`,
	} {
		_, rows, err := p.peer.catalogQuery(t.Context(), sql)
		if err != nil || len(rows) == 0 {
			t.Fatal("failed to capture the exact original schema and data", err)
		}
		before = append(before, rows)
	}
	return before
}

func (p *createMigrationProbe) verifyOriginal(t *testing.T) {
	t.Helper()
	if !reflect.DeepEqual(p.snapshot(t), p.original) {
		t.Fatal("original table, key, index, view, rows or object identities changed")
	}
}

func (p *createMigrationProbe) verifyTable(t *testing.T, owner *Session, index int) reviewedChangeTable {
	t.Helper()
	target, draft := p.targets[index], p.drafts[index]
	state, err := owner.reviewedChangeTable(t.Context(), target.Schema, target.Table)
	if err != nil || state.tableOID == 0 || state.target.Catalog != "reviewed structure" ||
		state.columns != [2]string{draft.Columns[0].Name, draft.Columns[1].Name} || state.target.Key != draft.Keys[0].Columns[0] {
		t.Fatal("new table did not match the exact typed identity and order", err)
	}
	qualified := catalogRelation{database: state.target.Catalog}.name(target.Schema, target.Table, true)
	_, rows, err := owner.catalogQuery(t.Context(), "SELECT count(*) FROM "+qualified)
	if err != nil || len(rows) != 1 || len(rows[0]) != 1 || rows[0][0] != int64(0) {
		t.Fatal("new table did not remain empty", err)
	}
	return state
}

func (p *createMigrationProbe) absentOn(t *testing.T, owner *Session, index int) {
	t.Helper()
	target := p.targets[index]
	_, rows, err := owner.catalogQuery(t.Context(), visibleCatalogRelations+
		` SELECT name FROM visible_relations WHERE schema_name=? AND
		system.main.translate(name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=?`,
		target.Schema, foldCatalogIdentifier(target.Table))
	if err != nil || len(rows) != 0 {
		t.Fatal("the uncommitted or rejected target unexpectedly exists", err)
	}
}

func (p *createMigrationProbe) requireWinner(t *testing.T) {
	t.Helper()
	_, winner, err := p.peer.catalogQuery(t.Context(), `SELECT winner FROM main."later witness"`)
	if err != nil || !reflect.DeepEqual(winner, [][]any{{int64(77)}}) {
		t.Fatal("the separate winning target changed", err)
	}
}

type atomicCreateReceiptProbe struct {
	*Session
	afterNative func(reviewedTxCommand) bool
}

func (p atomicCreateReceiptProbe) StructureApplyAtomicCreate(ctx context.Context, bases [2]tableedit.Baseline, plans [2]tableedit.Plan) [2]tableedit.Execution {
	return p.applyDuckDBAtomicCreate(ctx, bases, plans, p.afterNative)
}

func TestDuckDBAtomicCreateMigrationProductRetainsExactWholeGroup(t *testing.T) {
	for _, scenario := range []string{"known", "lost", "stale", "late-conflict"} {
		t.Run(scenario, func(t *testing.T) {
			p := newCreateMigrationProbe(t)
			ctx := t.Context()
			settings := connection(p.actor.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
			native, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(native.Close)
			actor := native.(*Session)
			if !actor.SupportsReviewedAtomicCreateMigration() || actor.SupportsReviewedStructureCreate() {
				t.Fatal("atomic group advertised single-object writes")
			}
			draft := tableedit.MigrationDraft{Version: 1, Repairs: []tableedit.MigrationRepair{}}
			for i, target := range p.targets {
				draft.Objects = append(draft.Objects, tableedit.MigrationObject{ID: []string{"first", "second"}[i],
					Target: target, Draft: p.drafts[i], After: []string{}})
			}
			var store tableedit.MigrationStore
			mixed := draft
			mixed.Objects = append([]tableedit.MigrationObject{}, draft.Objects...)
			mixed.Objects[1].Target.Table = `new "records`
			if _, err := store.PreviewDuckDBAtomicCreate(ctx, actor, mixed); !errors.Is(err, tableedit.ErrUnsupported) {
				t.Fatal("case alias collision could enter reviewed migration", err)
			}
			review, err := store.PreviewDuckDBAtomicCreate(ctx, actor, draft)
			if err != nil || review.Plan == nil || !review.Plan.DuckDBAtomicCreate || review.Plan.Engine != "duckdb" ||
				len(review.Plan.Baselines) != 2 || len(review.Plan.Steps) != 2 || review.Plan.Destructive {
				t.Fatal("exact grouped migration was not reviewed", err)
			}
			for i, step := range review.Plan.Steps {
				if !step.Atomic || step.Target != p.targets[i] || len(step.SQL) != 1 || step.SQL[0] != p.statements[i].sql ||
					len(step.Before) != 2 || len(step.After) != 2 {
					t.Fatal("review changed authored order, exact SQL, or atomic checkpoints")
				}
			}
			conflict := func() {
				managedFixtureSQL(t, p.peer.conn, `CREATE TABLE main."later witness"(winner BIGINT PRIMARY KEY);
					INSERT INTO main."later witness" VALUES (77)`)
			}
			if scenario == "stale" {
				conflict()
			}
			steps := 0
			probe := atomicCreateReceiptProbe{actor, func(c reviewedTxCommand) bool {
				if c == reviewedApplyCommand {
					if scenario == "known" || scenario == "lost" {
						p.absentOn(t, p.peer, steps)
					}
					steps++
					if scenario == "late-conflict" && steps == 1 {
						conflict()
					}
				}
				return scenario == "lost" && c == reviewedCommitCommand
			}}
			invocation := tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: "native-group"}
			reply, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation)
			if err != nil || reply.Outcome == nil || !reply.Outcome.DuckDBAtomicCreate || !reply.Outcome.ReconciliationRequired ||
				len(reply.Outcome.Steps) != 2 || reply.Outcome.ExecutionID != invocation.ExecutionID {
				t.Fatal("native group did not retain its original receipt", err)
			}
			wantState, wantStatements := "applied", [2]string{"applied", "applied"}
			switch scenario {
			case "lost":
				wantState, wantStatements = "outcomeUnknown", [2]string{"unknown", "unknown"}
				if actor.conn.Ptr != nil || actor.TransactionStatus() != "unknown" {
					t.Fatal("lost native COMMIT retained a writable owner")
				}
			case "stale":
				wantState, wantStatements = "failed", [2]string{"notStarted", "notStarted"}
				if steps != 0 {
					t.Fatal("stale absence staged an unrelated first CREATE")
				}
			case "late-conflict":
				wantState, wantStatements = "failed", [2]string{"rolledBack", "failed"}
			}
			if reply.Outcome.State != wantState {
				t.Fatalf("native group state = %s, want %s", reply.Outcome.State, wantState)
			}
			for i, step := range reply.Outcome.Steps {
				if step.ID != review.Plan.Steps[i].ID || len(step.Statements) != 1 || step.Statements[0].State != wantStatements[i] {
					t.Fatalf("the retained native per-step receipt changed: %s", scenario)
				}
				if scenario == "known" {
					proof := p.verifyTable(t, p.peer, i)
					if len(step.Observed) != 1 || step.Observed[0].IdentityDigest != proof.identity {
						t.Fatal("durable original native identity not verified")
					}
				} else if len(step.Observed) != 0 {
					t.Fatal("unacknowledged or rolled back operation produced a catalog observation")
				}
			}
			if scenario == "lost" {
				p.verifyTable(t, p.peer, 0)
				p.verifyTable(t, p.peer, 1)
			} else if scenario != "known" {
				p.absentOn(t, p.peer, 0)
				p.requireWinner(t)
			}
			if _, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("the same original grant could replay after the group terminal", err)
			}
			store.Close()
			if retained := store.Status(); !reflect.DeepEqual(retained.Outcome, reply.Outcome) {
				t.Fatal("Status or Close replaced the original group evidence")
			}
			p.verifyOriginal(t)
		})
	}
}
