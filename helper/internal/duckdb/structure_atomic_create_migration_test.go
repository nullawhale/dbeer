//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type createMigrationProbe struct {
	actor, peer *Session
	targets     []tableedit.Target
	drafts      []tableedit.Draft
	statements  []reviewedStatement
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
	column := func(name, kind string, nullable bool) tableedit.Column {
		return tableedit.Column{Name: name, Nullable: nullable, Type: tableedit.DataType{Kind: kind},
			Default: tableedit.Default{Kind: "none"}}
	}
	decimal := column("amount", "numeric", false)
	decimal.Type.Precision, decimal.Type.Scale = 38, 38
	draft := func(columns []tableedit.Column, pk ...string) tableedit.Draft {
		return tableedit.Draft{Columns: columns, Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: pk}}}
	}
	probe := &createMigrationProbe{actor: actor, peer: peer, targets: []tableedit.Target{
		first, second, {Schema: "main", Table: "Middle Conflict", Create: true}, {Schema: "main", Table: "Final Witness", Create: true},
	}, drafts: []tableedit.Draft{
		draft([]tableedit.Column{decimal, column("id", "bigint", false), column("enabled", "boolean", true)}, "id", "amount"),
		draft([]tableedit.Column{column("ordered payload", "blob", true), column("distinct PK", "integer", false), column("label", "text", false)}, "label", "distinct PK"),
		draft([]tableedit.Column{column("id", "bigint", false), column("sample", "integer", true)}, "id"),
		draft([]tableedit.Column{column("key only", "blob", false)}, "key only"),
	}}
	probe.original = probe.snapshot(t)
	wanted := []string{
		`CREATE TABLE "reviewed structure"."main"."New ""Records" ("amount" DECIMAL(38,38) NOT NULL, "id" BIGINT NOT NULL, "enabled" BOOLEAN, PRIMARY KEY ("id", "amount"));`,
		`CREATE TABLE "reviewed structure"."main"."Later Witness" ("ordered payload" BLOB, "distinct PK" INTEGER NOT NULL, "label" VARCHAR NOT NULL, PRIMARY KEY ("label", "distinct PK"));`,
		`CREATE TABLE "reviewed structure"."main"."Middle Conflict" ("id" BIGINT NOT NULL, "sample" INTEGER, PRIMARY KEY ("id"));`,
		`CREATE TABLE "reviewed structure"."main"."Final Witness" ("key only" BLOB NOT NULL, PRIMARY KEY ("key only"));`,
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
		probe.statements = append(probe.statements, reviewedStatement{sql: plan.SQL[0], kind: db.StatementTypeCreate})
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

func (p *createMigrationProbe) verifyTable(t *testing.T, owner *Session, index int, base tableedit.Baseline) string {
	t.Helper()
	draft := p.drafts[index]
	identity, err := owner.observeDuckDBCreateIdentity(t.Context(), base, draft)
	if err != nil || !tableedit.IsDigest(identity) {
		t.Fatal("independent peer did not observe the exact empty table and key", err)
	}
	return identity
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
	_, winner, err := p.peer.catalogQuery(t.Context(), `SELECT winner FROM main."middle conflict"`)
	if err != nil || !reflect.DeepEqual(winner, [][]any{{int64(77)}}) {
		t.Fatal("the separate winning target changed", err)
	}
}

type atomicCreateReceiptProbe struct {
	*Session
	afterNative func(reviewedTxCommand) bool
}

func (p atomicCreateReceiptProbe) StructureApplyAtomicCreate(ctx context.Context, bases []tableedit.Baseline, plans []tableedit.Plan) []tableedit.Execution {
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
				draft.Objects = append(draft.Objects, tableedit.MigrationObject{ID: "object-" + strconv.Itoa(i+1),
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
				len(review.Plan.Baselines) != len(p.targets) || len(review.Plan.Steps) != len(p.targets) ||
				!slices.Equal(review.Plan.Risks, []string{tableedit.DuckDBAtomicCreateGroupRisk}) || review.Plan.Destructive {
				t.Fatal("exact grouped migration was not reviewed", err)
			}
			for i, step := range review.Plan.Steps {
				if !step.Atomic || step.Target != p.targets[i] || len(step.SQL) != 1 || step.SQL[0] != p.statements[i].sql ||
					len(step.Before) != len(p.targets) || len(step.After) != len(p.targets) {
					t.Fatal("review changed authored order, exact SQL, or atomic checkpoints")
				}
			}
			conflict := func() {
				managedFixtureSQL(t, p.peer.conn, `CREATE TABLE main."middle conflict"(winner BIGINT PRIMARY KEY);
					INSERT INTO main."middle conflict" VALUES (77)`)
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
					if scenario == "late-conflict" && steps == 2 {
						conflict()
					}
				}
				return scenario == "lost" && c == reviewedCommitCommand
			}}
			invocation := tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: "native-group"}
			reply, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation)
			if err != nil || reply.Outcome == nil || !reply.Outcome.DuckDBAtomicCreate || !reply.Outcome.ReconciliationRequired ||
				len(reply.Outcome.Steps) != len(p.targets) || reply.Outcome.ExecutionID != invocation.ExecutionID {
				t.Fatal("native group did not retain its original receipt", err)
			}
			wantState, wantStatements := "applied", slices.Repeat([]string{"applied"}, len(p.targets))
			switch scenario {
			case "lost":
				wantState, wantStatements = "outcomeUnknown", slices.Repeat([]string{"unknown"}, len(p.targets))
				if actor.conn.Ptr != nil || actor.TransactionStatus() != "unknown" {
					t.Fatal("lost native COMMIT retained a writable owner")
				}
			case "stale":
				wantState, wantStatements = "failed", slices.Repeat([]string{"notStarted"}, len(p.targets))
				if steps != 0 {
					t.Fatal("stale absence staged an unrelated first CREATE")
				}
			case "late-conflict":
				wantState, wantStatements = "failed", []string{"rolledBack", "rolledBack", "failed", "notStarted"}
			}
			if reply.Outcome.State != wantState {
				t.Fatalf("native group state = %s, want %s", reply.Outcome.State, wantState)
			}
			for i, step := range reply.Outcome.Steps {
				if step.ID != review.Plan.Steps[i].ID || len(step.Statements) != 1 || step.Statements[0].State != wantStatements[i] {
					t.Fatalf("the retained native per-step receipt changed: %s", scenario)
				}
				if scenario == "known" {
					proof := p.verifyTable(t, p.peer, i, review.Plan.Baselines[i])
					if len(step.Observed) != 1 || step.Observed[0].IdentityDigest != proof {
						t.Fatal("durable original native identity not verified")
					}
				} else if len(step.Observed) != 0 {
					t.Fatal("unacknowledged or rolled back operation produced a catalog observation")
				}
			}
			if scenario == "lost" {
				for i := range p.targets {
					p.verifyTable(t, p.peer, i, review.Plan.Baselines[i])
				}
			} else if scenario != "known" {
				for i := range p.targets {
					if i != 2 {
						p.absentOn(t, p.peer, i)
					}
				}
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

type atomicCreateAppendReceiptProbe struct {
	*Session
	afterNative func(reviewedTxCommand) bool
}

func (p atomicCreateAppendReceiptProbe) StructureApplyAtomicCreateAppend(ctx context.Context, bases []tableedit.Baseline, plans []tableedit.Plan) []tableedit.Execution {
	return p.applyDuckDBAtomicCreateGroup(ctx, bases, plans, true, p.afterNative)
}

func TestDuckDBAtomicCreateAppendExactWholeGroup(t *testing.T) {
	if !AtomicCreateAppendAvailable() {
		t.Skip("mixed migrations require native file admission")
	}
	for _, scenario := range []struct {
		name        string
		appendFirst bool
		statements  []string
		state       string
	}{
		{"create-first", false, []string{"applied", "applied"}, "applied"},
		{"append-first", true, []string{"applied", "applied"}, "applied"},
		{"stale-row", false, []string{"notStarted", "notStarted"}, "failed"},
		{"late-conflict", true, []string{"rolledBack", "failed"}, "failed"},
		{"lost-commit", false, []string{"unknown", "unknown"}, "outcomeUnknown"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			_, peer := reviewedCreateOwners(t)
			managedFixtureSQL(t, peer.conn, `CREATE TABLE source(id BIGINT PRIMARY KEY, payload BIGINT);
				INSERT INTO source VALUES (1,9223372036854775807),(2,NULL)`)
			settings := connection(peer.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
			native, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(native.Close)
			actor := native.(*Session)
			create := tableedit.MigrationObject{ID: "create", Target: tableedit.Target{Schema: "main", Table: "mixed target", Create: true},
				Draft: tableedit.Draft{Columns: []tableedit.Column{{Name: "code", Type: tableedit.DataType{Kind: "text"}, Default: tableedit.Default{Kind: "none"}}},
					Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"code"}}}}, After: []string{}}
			appendObject := tableedit.MigrationObject{ID: "append", Target: tableedit.Target{Schema: "main", Table: "source"},
				Draft: tableedit.Draft{Columns: []tableedit.Column{{Name: "extra", Type: tableedit.DataType{Kind: "blob"}, Nullable: true,
					Default: tableedit.Default{Kind: "none"}}}}, After: []string{}}
			draft := tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{create, appendObject}, Repairs: []tableedit.MigrationRepair{}}
			appendIndex, createIndex := 1, 0
			if scenario.appendFirst {
				draft.Objects[0], draft.Objects[1] = draft.Objects[1], draft.Objects[0]
				appendIndex, createIndex = 0, 1
			}
			original, err := actor.readReviewedPayload(ctx, appendObject.Target, "BIGINT")
			if err != nil {
				t.Fatal(err)
			}
			var store tableedit.MigrationStore
			if _, err := store.PreviewDuckDBAtomicCreate(ctx, actor, draft); !errors.Is(err, tableedit.ErrUnsupported) {
				t.Fatal("pure CREATE review accepted a mixed draft", err)
			}
			review, err := store.PreviewDuckDBAtomicCreateAppend(ctx, actor, draft)
			if err != nil || review.Plan == nil || !review.Plan.DuckDBAtomicCreateAppend || review.Plan.DuckDBAtomicCreate ||
				review.Plan.Steps[appendIndex].Target != appendObject.Target || review.Plan.Steps[createIndex].Target != create.Target {
				t.Fatal("mixed review did not bind the exact author order", err)
			}
			if scenario.name == "stale-row" {
				managedFixtureSQL(t, peer.conn, "UPDATE source SET payload=8 WHERE id=1")
			}
			dispatched := 0
			probe := atomicCreateAppendReceiptProbe{actor, func(command reviewedTxCommand) bool {
				if command == reviewedApplyCommand {
					dispatched++
					if dispatched == 1 {
						peerProof, peerErr := peer.readReviewedPayload(ctx, appendObject.Target, "BIGINT")
						if peerErr != nil || !sameReviewedPayload(peerProof, original) {
							t.Fatal("peer saw staged append or changed original rows", peerErr)
						}
						_, rows, peerErr := peer.catalogQuery(ctx, `SELECT table_oid FROM duckdb_tables() WHERE table_name='mixed target'`)
						if peerErr != nil || len(rows) != 0 {
							t.Fatal("peer saw staged CREATE", peerErr)
						}
						if scenario.name == "late-conflict" {
							managedFixtureSQL(t, peer.conn, `CREATE TABLE "mixed target"(winner INTEGER);`)
						}
					}
				}
				return scenario.name == "lost-commit" && command == reviewedCommitCommand
			}}
			invocation := tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: scenario.name}
			applied, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation)
			receipt := applied.Outcome
			if err != nil || receipt == nil || !receipt.DuckDBAtomicCreateAppend || !receipt.ReconciliationRequired ||
				receipt.State != scenario.state || receipt.ExecutionID != invocation.ExecutionID || len(receipt.Steps) != 2 {
				t.Fatal("mixed receipt did not retain the exact group outcome", err)
			}
			for i, result := range receipt.Steps {
				if len(result.Statements) != 1 || result.Statements[0].State != scenario.statements[i] ||
					(scenario.state == "applied") != (len(result.Observed) == 1) {
					t.Fatalf("mixed statement %d did not retain its exact evidence: %+v", i, result)
				}
			}
			switch scenario.name {
			case "stale-row":
				if dispatched != 0 {
					t.Fatal("stale original values dispatched unrelated DDL")
				}
			case "late-conflict":
				if current, err := peer.readReviewedPayload(ctx, appendObject.Target, "BIGINT"); err != nil || !sameReviewedPayload(current, original) {
					t.Fatal("failed later CREATE left the appended column or changed rows", err)
				}
			default:
				appended := reviewedAppendedColumn{name: "extra", nativeType: "BLOB"}
				current, err := peer.readReviewedPayloadWithAppend(ctx, appendObject.Target, "BIGINT", appended)
				created, createErr := peer.observeDuckDBCreateIdentity(ctx, review.Plan.Baselines[createIndex], create.Draft)
				if err != nil || !sameReviewedPayload(current, original) || createErr != nil || !tableedit.IsDigest(created) {
					t.Fatal("committed group did not preserve exact original rows and independent CREATE", err, createErr)
				}
				if scenario.name == "lost-commit" {
					if actor.conn.Ptr != nil || actor.TransactionStatus() != "unknown" {
						t.Fatal("lost native COMMIT retained a write owner")
					}
				} else if receipt.Steps[appendIndex].Observed[0].IdentityDigest != review.Plan.Baselines[appendIndex].NativeTargetID ||
					receipt.Steps[createIndex].Observed[0].IdentityDigest != created {
					t.Fatal("known observations did not retain both native identities")
				}
			}
			if _, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("mixed receipt could replay", err)
			}
			store.Close()
			if !reflect.DeepEqual(store.Status().Outcome, receipt) {
				t.Fatal("mixed receipt changed across close/status")
			}
		})
	}
}

func TestDuckDBAtomicCreateAppendGroup(t *testing.T) {
	if !AtomicCreateAppendAvailable() {
		t.Skip("grouped appends require native file admission")
	}
	for _, scenario := range []struct {
		name, state string
		statements  []string
	}{
		{"append-only", "applied", []string{"applied", "applied"}},
		{"interleaved", "applied", slices.Repeat([]string{"applied"}, tableedit.DuckDBAtomicCreateMaxTables)},
		{"prerequisites", "applied", slices.Repeat([]string{"applied"}, 5)},
		{"stale-last", "failed", slices.Repeat([]string{"notStarted"}, 5)},
		{"late-conflict", "failed", []string{"rolledBack", "rolledBack", "rolledBack", "failed", "notStarted"}},
		{"lost-commit", "outcomeUnknown", slices.Repeat([]string{"unknown"}, 5)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			_, peer := reviewedCreateOwners(t)
			settings := connection(peer.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
			native, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(native.Close)
			actor := native.(*Session)
			draft := tableedit.MigrationDraft{Version: 1, Repairs: []tableedit.MigrationRepair{}}
			originals := make([]reviewedPayloadState, len(scenario.statements))
			for i := range scenario.statements {
				suffix := strconv.Itoa(i)
				target := tableedit.Target{Schema: "main", Table: "item" + suffix, Create: i%2 == 1 && scenario.name != "append-only"}
				column := tableedit.Column{Name: "new" + suffix, Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}}
				var intent tableedit.Draft
				if target.Create {
					intent.Keys = []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{column.Name}}}
				} else {
					managedFixtureSQL(t, peer.conn, "CREATE TABLE "+target.Table+"(id BIGINT PRIMARY KEY, payload BIGINT); INSERT INTO "+target.Table+" VALUES ("+suffix+",NULL),(20,9223372036854775807)")
					originals[i], err = peer.readReviewedPayload(ctx, target, "BIGINT")
					if err != nil {
						t.Fatal(err)
					}
					column.Nullable = true
					column.Type.Kind = []string{"blob", "text", "boolean"}[i%3]
				}
				intent.Columns = []tableedit.Column{column}
				draft.Objects = append(draft.Objects, tableedit.MigrationObject{ID: target.Table, Target: target, Draft: intent, After: []string{}})
			}
			if scenario.name == "prerequisites" {
				draft.Objects[0].After = []string{"item2", "item3"}
				draft.Objects[2].After = []string{"item3"}
			}
			var store tableedit.MigrationStore
			review, err := store.PreviewDuckDBAtomicCreateAppend(ctx, actor, draft)
			if err != nil || review.Plan == nil || !review.Plan.DuckDBAtomicCreateAppend ||
				!slices.Equal(review.Plan.Risks, []string{tableedit.DuckDBAtomicCreateAppendGroupRisk}) || len(review.Plan.Steps) != len(draft.Objects) {
				t.Fatal("group preview was incomplete", err)
			}
			if scenario.name == "stale-last" {
				managedFixtureSQL(t, peer.conn, "UPDATE item4 SET payload=7 WHERE id=4")
			}
			dispatched := 0
			probe := atomicCreateAppendReceiptProbe{actor, func(command reviewedTxCommand) bool {
				if command == reviewedApplyCommand {
					dispatched++
					if scenario.name == "late-conflict" && dispatched == 3 {
						managedFixtureSQL(t, peer.conn, "CREATE TABLE item3(winner INTEGER)")
					}
				}
				return scenario.name == "lost-commit" && command == reviewedCommitCommand
			}}
			invocation := tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: scenario.name}
			if scenario.name == "prerequisites" {
				draft.Objects[0].After[0] = "item1"
				if review.Plan.Draft.Objects[0].After[0] != "item2" {
					t.Fatal("a caller edit changed the retained graph")
				}
				review.Plan.Draft.Objects[0].After = []string{"item2"}
				if _, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation); !errors.Is(err, tableedit.ErrStale) || dispatched != 0 {
					t.Fatal("a changed graph reused approval for the same statement order", err)
				}
				draft.Objects[0].After[0] = "item2"
				review, err = store.PreviewDuckDBAtomicCreateAppend(ctx, actor, draft)
				if err != nil || review.Plan == nil {
					t.Fatal("fresh review failed", err)
				}
				invocation.PlanID, invocation.Digest = review.Plan.ID, review.Plan.Digest
			}
			applied, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation)
			receipt := applied.Outcome
			if err != nil || receipt == nil || receipt.State != scenario.state || len(receipt.Steps) != len(scenario.statements) ||
				!receipt.DuckDBAtomicCreateAppend || !receipt.ReconciliationRequired || !reflect.DeepEqual(store.Status().Outcome, receipt) {
				t.Fatal("incorrect aggregate receipt", err)
			}
			if scenario.name == "stale-last" && dispatched != 0 {
				t.Fatal("the last append was stale but an earlier statement ran")
			}
			for i, unit := range receipt.Steps {
				index := i
				if scenario.name == "prerequisites" {
					index = []int{1, 3, 2, 0, 4}[i]
				}
				object := draft.Objects[index]
				if unit.ID != review.Plan.Steps[i].ID || review.Plan.Steps[i].Target != object.Target ||
					len(unit.Statements) != 1 || unit.Statements[0].State != scenario.statements[i] ||
					(scenario.state == "applied") != (len(unit.Observed) == 1) {
					t.Fatalf("incorrect step disposition at ordinal %d", i)
				}
				if scenario.state == "failed" {
					if !object.Target.Create && !(scenario.name == "stale-last" && i == 4) {
						current, err := peer.readReviewedPayload(ctx, object.Target, "BIGINT")
						if err != nil || !sameReviewedPayload(current, originals[index]) {
							t.Fatal("a failed group changed an independent append target", err)
						}
					}
					continue
				}
				if object.Target.Create {
					if _, err := peer.observeDuckDBCreateIdentity(ctx, review.Plan.Baselines[i], object.Draft); err != nil {
						t.Fatal("a committed CREATE was missing", err)
					}
					continue
				}
				column := object.Draft.Columns[0]
				expected := reviewedAppendedColumn{column.Name, tableedit.DuckDBScalarNativeType(column.Type)}
				current, err := peer.readReviewedPayloadWithAppend(ctx, object.Target, "BIGINT", expected)
				if err != nil || !sameReviewedPayload(current, originals[index]) {
					t.Fatal("a committed append lost its original table or rows", err)
				}
				if scenario.state == "applied" && unit.Observed[0].IdentityDigest != review.Plan.Baselines[i].NativeTargetID {
					t.Fatal("append evidence did not match its own baseline")
				}
			}
			if _, err := store.ApplyDuckDBAtomicCreate(ctx, probe, invocation); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("group receipt could replay", err)
			}
		})
	}
}

func TestDuckDBAtomicCreateColumns(t *testing.T) {
	if !AtomicCreateAppendAvailable() {
		t.Skip("ordered columns require native file admission")
	}
	for _, scenario := range []struct {
		name, state string
		statements  []string
	}{
		{"new", "applied", []string{"applied", "applied", "applied"}},
		{"existing", "applied", []string{"applied", "applied", "applied"}},
		{"both", "applied", slices.Repeat([]string{"applied"}, 6)},
		{"stale", "failed", slices.Repeat([]string{"notStarted"}, 6)},
		{"conflict", "failed", []string{"rolledBack", "rolledBack", "rolledBack", "failed", "notStarted", "notStarted"}},
		{"lost", "outcomeUnknown", slices.Repeat([]string{"unknown"}, 6)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			_, peer := reviewedCreateOwners(t)
			managedFixtureSQL(t, peer.conn, "CREATE TABLE olds(id BIGINT PRIMARY KEY, payload BIGINT); INSERT INTO olds VALUES (1,NULL),(2,9223372036854775807)")
			settings := connection(peer.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
			native, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(native.Close)
			actor := native.(*Session)
			column := func(name, kind string, nullable bool) tableedit.Column {
				return tableedit.Column{Name: name, Type: tableedit.DataType{Kind: kind}, Nullable: nullable, Default: tableedit.Default{Kind: "none"}}
			}
			extra := []tableedit.Column{column("enabled", "boolean", true), column("audit\"note", "text", true)}
			create := tableedit.MigrationObject{ID: "create", Target: tableedit.Target{Schema: "main", Table: "news", Create: true},
				Draft: tableedit.Draft{Columns: []tableedit.Column{column("code", "text", false)}, Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"code"}}}},
				After: []string{}, DuckDBAppendColumns: extra}
			old := tableedit.MigrationObject{ID: "old", Target: tableedit.Target{Schema: "main", Table: "olds"},
				Draft: tableedit.Draft{Columns: []tableedit.Column{column("bytes", "blob", true)}}, After: []string{}, DuckDBAppendColumns: extra}
			draft := tableedit.MigrationDraft{Version: 1, Repairs: []tableedit.MigrationRepair{}}
			switch scenario.name {
			case "new":
				draft.Objects = []tableedit.MigrationObject{create}
			case "existing":
				draft.Objects = []tableedit.MigrationObject{old}
			default:
				create.After = []string{old.ID}
				draft.Objects = []tableedit.MigrationObject{create, old}
			}
			var store tableedit.MigrationStore
			before, err := peer.readReviewedPayload(ctx, old.Target, "BIGINT")
			if err != nil {
				t.Fatal(err)
			}
			collision := old
			collision.DuckDBAppendColumns = []tableedit.Column{column("ID", "integer", true)}
			if _, err := store.PreviewDuckDBAtomicCreateAppend(ctx, actor, tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{collision}, Repairs: []tableedit.MigrationRepair{}}); !errors.Is(err, tableedit.ErrUnsupported) {
				t.Fatal("an appended name collided with an original column", err)
			}
			preview, err := store.PreviewDuckDBAtomicCreateAppend(ctx, actor, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.DuckDBAtomicCreateAppend || len(preview.Plan.Steps) != len(draft.Objects) || len(preview.Plan.Baselines) != len(draft.Objects) {
				t.Fatal("missing grouped review", err)
			}
			plan := preview.Plan
			for i, step := range plan.Steps {
				if step.Target != plan.Baselines[i].Target || len(step.SQL) != 3 || len(step.Draft.Columns) != 3 || !slices.Equal(step.Draft.Columns[1:], extra) || step.Risks[1] != tableedit.DuckDBAtomicMigrationColumnsRisk {
					t.Fatal("lost reviewed definition or statement order")
				}
			}
			if scenario.name == "stale" {
				managedFixtureSQL(t, peer.conn, "UPDATE olds SET payload=10 WHERE id=2")
			}
			dispatched := 0
			probe := atomicCreateAppendReceiptProbe{actor, func(command reviewedTxCommand) bool {
				if command == reviewedApplyCommand {
					dispatched++
					if scenario.name == "conflict" && dispatched == 3 {
						managedFixtureSQL(t, peer.conn, "CREATE TABLE news(winner BIGINT)")
					}
				}
				return scenario.name == "lost" && command == reviewedCommitCommand
			}}
			apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "columns"}
			reply, err := store.ApplyDuckDBAtomicCreate(ctx, probe, apply)
			if err != nil || reply.Outcome == nil || reply.Outcome.State != scenario.state || len(reply.Outcome.Steps) != len(plan.Steps) ||
				!reflect.DeepEqual(reply.Outcome, store.Status().Outcome) || !reflect.DeepEqual(reply.Draft, &draft) {
				t.Fatal("missing retained status", err)
			}
			if scenario.name == "stale" && dispatched != 0 {
				t.Fatal("stale original values reached DDL")
			}
			var states []string
			for i, step := range reply.Outcome.Steps {
				if step.ID != plan.Steps[i].ID || len(step.Statements) != 3 || (len(step.Observed) == 1) != (scenario.state == "applied") {
					t.Fatal("incorrect grouped receipt")
				}
				if len(step.Observed) > 0 && (step.Observed[0].Target.Table != plan.Steps[i].Target.Table || !plan.Steps[i].Target.Create && step.Observed[0].IdentityDigest != plan.Baselines[i].NativeTargetID) {
					t.Fatal("final identity detached from the reviewed table")
				}
				for _, statement := range step.Statements {
					states = append(states, statement.State)
				}
			}
			if !slices.Equal(states, scenario.statements) {
				t.Fatalf("incorrect dispositions %v", states)
			}
			if scenario.name == "conflict" {
				after, err := peer.readReviewedPayload(ctx, old.Target, "BIGINT")
				if err != nil || !sameReviewedPayload(before, after) {
					t.Fatal("the earlier appends did not roll back together", err)
				}
			} else if scenario.name != "stale" && scenario.name != "new" {
				proof, err := peer.observeReviewedPayloadWithAppends(ctx, old.Target, "BIGINT", []reviewedAppendedColumn{{"bytes", "BLOB"}, {"enabled", "BOOLEAN"}, {"audit\"note", "VARCHAR"}})
				if err != nil || !sameReviewedPayload(before, proof) {
					t.Fatal("the appended table changed original rows or failed to populate NULL", err)
				}
			}
			if scenario.name == "lost" {
				requireLostCommitInspection(t, actor, settings, apply, &store, reply.Outcome)
			}
			if _, err := store.ApplyDuckDBAtomicCreate(ctx, probe, apply); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("a completed invocation replayed")
			}
		})
	}
}
