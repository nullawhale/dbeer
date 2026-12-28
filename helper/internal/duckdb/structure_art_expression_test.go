//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

func expressionARTEdit(fn string, unique bool) tableedit.IndexEdit {
	return tableedit.IndexEdit{Action: "add", Name: `by"expression`, Unique: unique,
		Definition: tableedit.DuckDBARTDefinition([]tableedit.DuckDBARTTerm{
			{Column: `part"no`, Function: fn}, {Column: "amount"},
		})}
}

func TestDuckDBARTExpressionTypedInventory(t *testing.T) {
	for _, scenario := range []string{"lower", "upper", "trim", "length", "drop", "stale row", "stale index", "rollback", "lost create", "lost drop"} {
		t.Run(scenario, func(t *testing.T) {
			drop := scenario == "drop" || scenario == "lost drop"
			actor, peer, target := orderedARTFixture(t, drop)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if drop {
				artFixtureSQL(t, peer, `CREATE UNIQUE INDEX "by""expression" ON ordered_items ((system.main.lower("part""no")),amount)`)
			}
			artFixtureSQL(t, peer, `CREATE INDEX by_trim ON ordered_items ((system.main.trim("part""no")))`)
			owner := artIndexReceiptProbe{actor, func(command reviewedTxCommand) bool {
				if scenario == "rollback" && command == reviewedApplyCommand {
					cancel()
				}
				return command == reviewedCommitCommand && (scenario == "lost create" || scenario == "lost drop")
			}}
			var store tableedit.Store
			load, err := store.Load(ctx, owner, target)
			if err != nil || load.Baseline == nil {
				t.Fatal("missing expression baseline", err)
			}
			base := *load.Baseline
			before, err := actor.readDuckDBARTIndexObservation(ctx, target)
			if err != nil || before.typed == nil {
				t.Fatal("missing native expression inventory", err)
			}
			if _, _, err := actor.typedARTMetadata(ctx, before.table); err == nil {
				t.Fatal("column-only inventory admitted an expression index")
			}
			fn := "lower"
			switch scenario {
			case "upper", "trim", "length":
				fn = scenario
			}
			edit := expressionARTEdit(fn, scenario != "length")
			prefix := "CREATE UNIQUE INDEX"
			if !edit.Unique {
				prefix = "CREATE INDEX"
			}
			want := prefix + ` "by""expression" ON "reviewed structure"."main"."ordered_items" USING ART ((system.main.` + fn + `("part""no")), "amount");`
			risks := []string{tableedit.DuckDBTypedARTCreate, tableedit.DuckDBARTExpressionRisk}
			if edit.Unique {
				risks = append(risks, tableedit.DuckDBTypedARTUnique)
			}
			if drop {
				edit = tableedit.IndexEdit{Action: "drop", Name: edit.Name}
				want = `DROP INDEX "reviewed structure"."main"."by""expression";`
				risks = []string{tableedit.DuckDBTypedARTDrop, tableedit.DuckDBARTExpressionDrop, tableedit.DuckDBTypedARTUniqueDrop}
			}
			draft := artIndexDraft(edit, drop)
			preview, err := store.PreviewContext(ctx, owner, base.ID, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive || !slices.Equal(preview.Plan.SQL, []string{want}) || !slices.Equal(preview.Plan.Risks, risks) {
				t.Fatal("unreviewable computed ART plan", err)
			}
			if scenario == "stale row" {
				artFixtureSQL(t, peer, `UPDATE ordered_items SET active=true WHERE id=2 AND shard=2`)
			}
			if scenario == "stale index" {
				artFixtureSQL(t, peer, "DROP INDEX by_trim")
				artFixtureSQL(t, peer, `CREATE INDEX by_trim ON ordered_items ((system.main.trim("part""no")))`)
			}
			apply := tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "computed"}
			reply, err := store.Apply(ctx, owner, apply)
			outcome := reply.Outcome
			if err != nil || outcome == nil || len(outcome.Steps) != 1 {
				t.Fatal("missing ART receipt", err)
			}
			switch scenario {
			case "stale row", "stale index":
				if outcome.State != "failed" || outcome.Steps[0].State != "notStarted" || outcome.Observed != nil {
					t.Fatal("stale ART dispatched")
				}
			case "lost create", "lost drop":
				if outcome.State != "outcomeUnknown" || outcome.Steps[0].State != "unknown" || outcome.Observed != nil || actor.TransactionStatus() != "unknown" {
					t.Fatal("lost acknowledgement regained a known result")
				}
			case "rollback":
				after, err := actor.readDuckDBARTIndexObservation(t.Context(), target)
				if err != nil || !reflect.DeepEqual(before, after) || outcome.Steps[0].State != "rolledBack" {
					t.Fatal("cancellation did not roll back", outcome.State, outcome.Steps[0].State, err)
				}
			default:
				after, err := actor.readDuckDBARTIndexObservation(ctx, target)
				if err != nil || !before.matchesResult(after, base, edit) || outcome.State != "applied" || outcome.Observed == nil || !reflect.DeepEqual(after.typed.indexes, outcome.Observed.Indexes) {
					t.Fatal("did not preserve exact computed keys, siblings and rows", outcome.State, outcome.Steps[0], err)
				}
				if scenario == "lower" {
					var result db.Result
					defer db.DestroyResult(&result)
					if db.Query(peer.conn, `INSERT INTO ordered_items VALUES(10,1,'ALPHA',1.25,NULL,NULL)`, &result) == db.StateSuccess {
						t.Fatal("UNIQUE accepted case-folded duplicate")
					}
				}
			}
			if _, err := store.Apply(t.Context(), owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
				t.Fatal("computed review replayed", err)
			}
		})
	}
}

func TestDuckDBARTExpressionRejectsUnboundFunctionsAndDuplicateValues(t *testing.T) {
	actor, peer, target := orderedARTFixture(t, false)
	artFixtureSQL(t, peer, `UPDATE ordered_items SET "part""no"='ALPHA' WHERE id=2 AND shard=1`)
	ctx := t.Context()
	var store tableedit.Store
	load, err := store.Load(ctx, actor, target)
	if err != nil || load.Baseline == nil {
		t.Fatal(err)
	}
	base := *load.Baseline
	only := expressionARTEdit("lower", true)
	only.Definition.Terms = only.Definition.Terms[:1]
	if _, err := store.PreviewContext(ctx, actor, base.ID, artIndexDraft(only, false)); err == nil {
		t.Fatal("case-folded duplicate reached UNIQUE preview")
	}
	if _, err := store.PreviewContext(ctx, actor, base.ID, artIndexDraft(tableedit.IndexEdit{Action: "add", Name: "by_case", Unique: true, Columns: []string{`part"no`}}, false)); err != nil {
		t.Fatal("different raw labels should remain distinct", err)
	}
	for i, mutate := range []func(*tableedit.IndexDefinition){
		func(def *tableedit.IndexDefinition) {
			v := "lower(label)"
			def.Terms[0] = tableedit.IndexTerm{Expression: &v}
		},
		func(def *tableedit.IndexDefinition) { v := "amount > 0"; def.Predicate = &v },
		func(def *tableedit.IndexDefinition) { def.Terms[0].Options[0].Value = "year" },
		func(def *tableedit.IndexDefinition) { def.Terms[0].Options[0].Value = "lower); DROP INDEX by_blob; --" },
		func(def *tableedit.IndexDefinition) { def.Terms[0].Options[0].Name = "function" },
		func(def *tableedit.IndexDefinition) { def.Terms[0].Options = nil },
		func(def *tableedit.IndexDefinition) {
			def.Terms[0].Options = append(def.Terms[0].Options, tableedit.IndexOption{Name: "other", Value: "trim"})
		},
		func(def *tableedit.IndexDefinition) { def.Terms[1].Column = def.Terms[0].Column },
		func(def *tableedit.IndexDefinition) { v := false; def.Terms[1].Descending = &v },
		func(def *tableedit.IndexDefinition) { def.Includes = []string{"amount"} },
		func(def *tableedit.IndexDefinition) { def.Method = "art" },
	} {
		edit := expressionARTEdit("lower", false)
		mutate(edit.Definition)
		if _, err := store.PreviewContext(ctx, actor, base.ID, artIndexDraft(edit, false)); err == nil {
			t.Fatal("untyped expression accepted", i)
		}
		bad := base
		bad.Indexes = slices.Clone(base.Indexes)
		bad.Indexes[0].Columns = []string{`part"no`, "amount"}
		bad.Indexes[0].Definition = edit.Definition
		if tableedit.ValidBaseline(bad) {
			t.Fatal("untyped inventory accepted", i)
		}
	}
	for i, mutate := range []func(*tableedit.Draft){
		func(d *tableedit.Draft) { d.AuthoringVersion = 2 },
		func(d *tableedit.Draft) { d.AuthoringVersion = 4 },
		func(d *tableedit.Draft) { d.AllowDestructive = true },
		func(d *tableedit.Draft) { d.Indexes[0].Columns = []string{"amount"} },
	} {
		draft := artIndexDraft(expressionARTEdit("lower", false), false)
		mutate(&draft)
		if _, err := store.PreviewContext(ctx, actor, base.ID, draft); err == nil {
			t.Fatal("mixed or unversioned draft accepted", i)
		}
	}
	for _, statement := range []string{
		`CREATE INDEX bad ON ordered_items ((lower("part""no")))`,
		`CREATE INDEX bad ON ordered_items ((system.main.reverse("part""no")))`,
		`CREATE INDEX bad ON ordered_items ((system.main.lower(system.main.trim("part""no"))))`,
		`CREATE INDEX bad ON ordered_items ((system.main.lower("part""no")), "part""no")`,
	} {
		artFixtureSQL(t, peer, statement)
		if _, err := actor.StructureLoad(ctx, target); err == nil {
			t.Fatal("unsupported native expression reached the editor")
		}
		artFixtureSQL(t, peer, "DROP INDEX bad")
	}
}

func TestDuckDBARTExpressionMixedTemporalInputs(t *testing.T) {
	actor, peer, target := orderedARTFixture(t, false)
	target.Table = "events"
	artFixtureSQL(t, peer, `CREATE TABLE events (id BIGINT PRIMARY KEY, label VARCHAR, stamp DATE, ts TIMESTAMP, ns TIMESTAMP_NS, ms TIMESTAMP_MS, sec TIMESTAMP_S)`)
	artFixtureSQL(t, peer, `INSERT INTO events VALUES(1,'x','2025-01-03','2025-01-03','2025-01-03','2025-01-03','2025-01-03'),
	(2,'X','2026-01-03','2026-01-03','2026-01-03','2026-01-03','2026-01-03'),
	(3,'X',NULL,NULL,NULL,NULL,NULL),(4,'x',NULL,NULL,NULL,NULL,NULL)`)
	terms := []tableedit.DuckDBARTTerm{{Column: "label", Function: "upper"}}
	for _, column := range []string{"stamp", "ts", "ns", "ms", "sec"} {
		terms = append(terms, tableedit.DuckDBARTTerm{Column: column, Function: "year"})
	}
	edit := tableedit.IndexEdit{Action: "add", Name: "calendar", Definition: tableedit.DuckDBARTDefinition(terms), Unique: true}
	var store tableedit.Store
	ctx := t.Context()
	load, err := store.Load(ctx, actor, target)
	if err != nil || load.Baseline == nil {
		t.Fatal("missing temporal baseline", err)
	}
	preview, err := store.PreviewContext(ctx, actor, load.Baseline.ID, artIndexDraft(edit, false))
	if err != nil || preview.Plan == nil {
		t.Fatal("missing temporal preview", err)
	}
	reply, err := store.Apply(ctx, actor, tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "calendar"})
	if err != nil || reply.Outcome == nil || reply.Outcome.State != "applied" || reply.Outcome.Observed == nil || !reflect.DeepEqual(reply.Outcome.Observed.Indexes[0].Definition, edit.Definition) {
		t.Fatal("temporal index not observed", err)
	}
}
