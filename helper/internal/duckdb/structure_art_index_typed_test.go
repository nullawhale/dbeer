//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBTypedARTIndexSharedFixture(t *testing.T) {
	verifyTypedARTFixture(t, "duckdb-reviewed-typed-art-index-v1.json", "")
}

func TestDuckDBARTExpressionSharedFixture(t *testing.T) {
	verifyTypedARTFixture(t, "duckdb-reviewed-art-expression-v1.json", protocol.DuckDBARTExpressionCapability)
}

func verifyTypedARTFixture(t *testing.T, name, capability string) {
	t.Helper()
	raw, err := os.ReadFile("../../../protocol/fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	type scenario struct {
		Baseline tableedit.Baseline
		Draft    tableedit.Draft
		Plan     tableedit.Plan
		Observed tableedit.Baseline
	}
	var fixture struct {
		Version      int
		Capability   string
		Create, Drop scenario
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != capability {
		t.Fatal("invalid ART fixture", err)
	}
	for i, example := range []scenario{fixture.Create, fixture.Drop} {
		drop := i == 1
		restore := func(b tableedit.Baseline) tableedit.Baseline {
			b.Scope = tableedit.Fingerprint([]any{"fixture", drop})
			b.NativeTargetID = b.DuckDBARTIndexTableIdentity
			b.DuckDBARTIndexTableIdentity = ""
			b.DuckDBARTIndexCreate, b.DuckDBARTIndexDrop = !drop, drop
			return b
		}
		base, observed := restore(example.Baseline), restore(example.Observed)
		prepared, err := duckDBARTIndexPlan(base, example.Draft)
		if err != nil || !slices.Equal(prepared.SQL, example.Plan.SQL) || !slices.Equal(prepared.Risks, example.Plan.Risks) ||
			example.Plan.Destructive != (drop || example.Draft.RequiresEffectConfirmation()) || example.Plan.Target != base.Target || example.Plan.BaselineID != base.ID {
			t.Fatal("unexpected typed ART plan", err)
		}
		inventory, err := tableedit.DuckDBTypedARTIndexResult(base, example.Draft.Indexes[0])
		if err != nil || !tableedit.ValidBaseline(observed) || !reflect.DeepEqual(inventory, observed.Indexes) ||
			observed.NativeTargetID != base.NativeTargetID || !reflect.DeepEqual(base.Columns, observed.Columns) ||
			!reflect.DeepEqual(base.Keys, observed.Keys) || observed.Target != base.Target || observed.Fingerprint == base.Fingerprint {
			t.Fatal("unexpected typed ART observation", err)
		}
	}
}

func orderedARTFixture(t *testing.T, drop bool) (duckDBARTIndexOwner, *Session, tableedit.Target) {
	t.Helper()
	var owner duckDBARTIndexOwner
	var peer *Session
	if drop {
		owner, peer, _ = artDropFixture(t, false)
	} else {
		var actor *Session
		actor, peer, _ = artIndexFixture(t)
		owner = duckDBARTIndexOwner{actor}
	}
	artFixtureSQL(t, peer, `CREATE TABLE ordered_items(id BIGINT,shard INTEGER,"part""no" VARCHAR,amount DECIMAL(38,9),
		payload BLOB,active BOOLEAN,PRIMARY KEY(shard,id))`)
	artFixtureSQL(t, peer, `INSERT INTO ordered_items VALUES
		(1,1,'alpha',1.25,from_hex('00ff'),true),
		(2,1,'alpha',1.75,from_hex(''),true),
		(1,2,NULL,1.25,NULL,false),
		(2,2,NULL,1.25,NULL,NULL)`)
	artFixtureSQL(t, peer, `CREATE INDEX by_blob ON ordered_items(payload,active)`)
	artFixtureSQL(t, peer, `CREATE INDEX z_last ON ordered_items(shard)`)
	if drop {
		artFixtureSQL(t, peer, `CREATE UNIQUE INDEX "By""Value" ON ordered_items(amount,"part""no")`)
	}
	return owner, peer, tableedit.Target{Schema: "main", Table: "ordered_items"}
}

func TestDuckDBTypedARTIndexKeepsOtherIndexesAndExactOrder(t *testing.T) {
	for _, scenario := range []string{"create", "unique", "drop unique", "drop regular", "stale index", "stale rows", "lost create", "lost drop", "late index"} {
		t.Run(scenario, func(t *testing.T) {
			drop := scenario == "drop unique" || scenario == "drop regular" || scenario == "lost drop"
			actor, peer, target := orderedARTFixture(t, drop)
			ctx := t.Context()
			replace := func() {
				artFixtureSQL(t, peer, "DROP INDEX z_last")
				artFixtureSQL(t, peer, "CREATE INDEX z_last ON ordered_items(shard)")
			}
			owner := artIndexReceiptProbe{actor, func(command reviewedTxCommand) bool {
				if command == reviewedCommitCommand && scenario == "late index" {
					replace()
				}
				return command == reviewedCommitCommand && (scenario == "lost create" || scenario == "lost drop")
			}}
			var store tableedit.Store
			load, err := store.Load(ctx, owner, target)
			if err != nil || load.Baseline == nil {
				t.Fatal("typed table was not reviewable", err)
			}
			base := *load.Baseline
			if !slices.Equal(base.Keys[0].Columns, []string{"shard", "id"}) || len(base.Columns) != 6 || len(base.Indexes) < 2 {
				t.Fatal("typed table lost its ordered primary key or index inventory")
			}
			before, err := actor.readDuckDBARTIndexObservation(ctx, target)
			if err != nil || before.typed == nil {
				t.Fatal("missing native index evidence", err)
			}
			add := func(name string, unique bool, columns ...string) tableedit.IndexEdit {
				return tableedit.IndexEdit{Action: "add", Name: name, Columns: columns, Unique: unique}
			}
			for _, denied := range []tableedit.IndexEdit{
				add("bad", true, `part"no`, "active"), add("bad", false, "missing"),
				add("bad", false, "amount", "amount"), add("BY_BLOB", false, "amount"),
				{Action: "drop", Name: "missing"},
			} {
				if _, err := store.PreviewContext(ctx, owner, base.ID, tableedit.Draft{Indexes: []tableedit.IndexEdit{denied}, AllowDestructive: drop}); err == nil {
					t.Fatal("invalid index or duplicate non-NULL UNIQUE tuple reached preview")
				}
			}
			edit := add(`By"Value`, true, "amount", `part"no`)
			sql := `CREATE UNIQUE INDEX "By""Value" ON "reviewed structure"."main"."ordered_items" USING ART ("amount", "part""no");`
			risks := []string{tableedit.DuckDBTypedARTCreate, tableedit.DuckDBTypedARTUnique}
			switch scenario {
			case "create":
				edit = add("by_label", false, `part"no`, "amount", "active")
				sql = `CREATE INDEX "by_label" ON "reviewed structure"."main"."ordered_items" USING ART ("part""no", "amount", "active");`
				risks = risks[:1]
			case "drop regular":
				edit = tableedit.IndexEdit{Action: "drop", Name: "by_blob"}
				sql = `DROP INDEX "reviewed structure"."main"."by_blob";`
				risks = []string{tableedit.DuckDBTypedARTDrop}
			case "drop unique", "lost drop":
				edit = tableedit.IndexEdit{Action: "drop", Name: `By"Value`}
				sql = `DROP INDEX "reviewed structure"."main"."By""Value";`
				risks = []string{tableedit.DuckDBTypedARTDrop, tableedit.DuckDBTypedARTUniqueDrop}
			}
			draft := tableedit.Draft{Indexes: []tableedit.IndexEdit{edit}, AllowDestructive: drop}
			preview, err := store.PreviewContext(ctx, owner, base.ID, draft)
			if err != nil || preview.Plan == nil || !slices.Equal(preview.Plan.SQL, []string{sql}) || !slices.Equal(preview.Plan.Risks, risks) || preview.Plan.Destructive != drop {
				t.Fatal("preview was not bound to exact ordered ART columns or drop warning", err)
			}
			if scenario == "stale index" {
				replace()
			}
			if scenario == "stale rows" {
				artFixtureSQL(t, peer, `UPDATE ordered_items SET active=true WHERE id=2 AND shard=2`)
			}
			apply := tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "ordered-index"}
			reply, err := store.Apply(ctx, owner, apply)
			outcome := reply.Outcome
			if err != nil || outcome == nil || len(outcome.Steps) != 1 {
				t.Fatal("missing ART receipt", err)
			}
			switch scenario {
			case "stale index", "stale rows":
				if outcome.State != "failed" || outcome.Steps[0].State != "notStarted" || outcome.Observed != nil {
					t.Fatal("drift reached dispatch")
				}
			case "lost create", "lost drop":
				if outcome.State != "outcomeUnknown" || outcome.Steps[0].State != "unknown" || outcome.Observed != nil || actor.TransactionStatus() != "unknown" {
					t.Fatal("lost COMMIT gained a known outcome")
				}
			case "late index":
				if outcome.State != "applied" || outcome.Observed != nil || outcome.RefreshError == "" {
					t.Fatal("late replacement inherited original identity")
				}
			default:
				expected, err := tableedit.DuckDBTypedARTIndexResult(base, edit)
				if err != nil || outcome.State != "applied" || outcome.Observed == nil || outcome.Observed.NativeTargetID != base.NativeTargetID ||
					!reflect.DeepEqual(expected, outcome.Observed.Indexes) {
					t.Fatal("exact reviewed index inventory was lost", err, outcome.State)
				}
				after, err := actor.readDuckDBARTIndexObservation(ctx, target)
				if err != nil || after.typed == nil || !before.matchesResult(after, base, edit) {
					t.Fatal("unchanged table, rows or retained indexes not observed", err)
				}
			}
			if _, err := store.Apply(ctx, owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
				t.Fatal("reviewed ART intent replayed", err)
			}
		})
	}
}

func TestDuckDBTypedARTIndexRejectsUnknownInventoryAndDependencies(t *testing.T) {
	for _, statement := range []string{
		`CREATE INDEX expr ON ordered_items((amount+1))`,
		`COMMENT ON INDEX z_last IS 'preserve this'`,
		`CREATE TABLE child(shard INTEGER,id BIGINT,FOREIGN KEY(shard,id) REFERENCES ordered_items(shard,id))`,
		`INSERT INTO ordered_items SELECT i+10,1,'many',12,NULL,true FROM system.main.range(997) t(i)`,
	} {
		owner, peer, target := orderedARTFixture(t, false)
		artFixtureSQL(t, peer, statement)
		if _, err := owner.StructureLoad(t.Context(), target); err == nil {
			t.Fatal("unsafe inventory or dependency admitted")
		}
		owner.Close()
		peer.Close()
	}
}
