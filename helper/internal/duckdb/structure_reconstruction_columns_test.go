//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReconstructionColumnGroup(t *testing.T) {
	for _, scenario := range []string{"apply", "null", "stale", "unknown", "tampered"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			owner, peer := openReconstructionOwners(t)
			managedFixtureSQL(t, peer.conn, `
                CREATE TABLE parents(code VARCHAR UNIQUE);
                CREATE TABLE entries(id INTEGER PRIMARY KEY, code VARCHAR, qty DECIMAL(10,3),
                    obsolete VARCHAR, digest BLOB NOT NULL, v INTEGER, UNIQUE(code,id),
                    FOREIGN KEY(code) REFERENCES parents(code));
                INSERT INTO parents VALUES ('NULL'),('');
                INSERT INTO entries VALUES (2,'',2.123,'drop',from_hex('00FF'),-3),(1,'NULL',NULL,'',from_hex(''),5)`)
			var store tableedit.Store
			target := tableedit.Target{Schema: "main", Table: "entries"}
			loaded, err := store.Load(ctx, owner, target)
			if err != nil {
				t.Fatal(err)
			}
			id, code, qty := "key", `other"code`, "amount"
			nullable, required := true, false
			draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true,
				Columns: []tableedit.Column{
					{Name: "text", Type: tableedit.DataType{Kind: "text"}, Nullable: true, Default: tableedit.Default{Kind: "none"}},
					{Name: "raw", Type: tableedit.DataType{Kind: "blob"}, Nullable: true, Default: tableedit.Default{Kind: "none"}},
				}, Changes: []tableedit.ColumnChange{
					{Name: "qty", RenameTo: &qty, Type: &tableedit.DataType{Kind: "numeric", Precision: 12, Scale: 2}},
					{Name: "id", RenameTo: &id}, {Name: "code", RenameTo: &code, Nullable: &required},
					{Name: "v", Type: &tableedit.DataType{Kind: "bigint"}},
					{Name: "obsolete", Drop: true}, {Name: "digest", Nullable: &nullable},
				}}
			if scenario == "null" {
				draft.Changes[0].Nullable = &required
			}
			preview, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft)
			if err != nil || preview.Plan == nil {
				t.Fatal("missing grouped preview", err)
			}
			p := preview.Plan
			if !p.Destructive || len(p.SQL) != 1 || !slices.Equal(p.Risks, []string{tableedit.DuckDBReconstructionRisk, tableedit.DuckDBNumericConversionRisk, tableedit.DuckDBDropColumnRisk, tableedit.DuckDBRequireColumnRisk}) ||
				!strings.Contains(p.SQL[0], `FOREIGN KEY ("other""code") REFERENCES "parents" ("code")`) ||
				!strings.Contains(p.SQL[0], `UNIQUE ("other""code", "key")`) ||
				!strings.Contains(p.SQL[0], `SELECT "id", "code", CAST("qty" AS DECIMAL(12,2)), "digest", CAST("v" AS BIGINT), CAST(NULL AS VARCHAR), CAST(NULL AS BLOB)`) {
				t.Fatal("preview lost local key order, source order or risks")
			}
			if scenario == "tampered" {
				altered := *p
				proof := *p.Reconstruction
				edits := *proof.DuckDBEdits
				edits.Changes = slices.Clone(edits.Changes)
				edits.Changes[1].RenameTo = &qty
				proof.DuckDBEdits = &edits
				altered.Reconstruction = &proof
				if owner.applyReconstruction(ctx, *loaded.Baseline, altered, nil).State != "notStarted" {
					t.Fatal("tampered projection ran")
				}
				altered = *p
				altered.Risks = altered.Risks[:1]
				if owner.applyReconstruction(ctx, *loaded.Baseline, altered, nil).State != "notStarted" {
					t.Fatal("missing risks allowed")
				}
				return
			}
			if scenario == "stale" {
				managedFixtureSQL(t, peer.conn, `UPDATE entries SET obsolete='changed' WHERE id=2`)
			}
			probe := reconstructionReceiptProbe{owner, func(command reviewedTxCommand) bool { return scenario == "unknown" && command == reviewedCommitCommand }}
			apply := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID}
			result, err := store.Apply(ctx, probe, apply)
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 || !reflect.DeepEqual(store.Status(), result) {
				t.Fatal("missing receipt", err)
			}
			if scenario == "unknown" {
				if result.Outcome.State != "outcomeUnknown" || result.Outcome.Observed != nil || owner.conn.Ptr != nil {
					t.Fatal("uncertain commit was acknowledged")
				}
				if _, err := store.Apply(ctx, probe, apply); err == nil {
					t.Fatal("uncertain commit allowed replay")
				}
				return
			}
			after, err := owner.StructureLoad(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "apply" {
				expected := "rolledBack"
				if scenario == "stale" {
					expected = "notStarted"
				}
				if result.Outcome.Steps[0].State != expected || after.NativeTargetID != loaded.Baseline.NativeTargetID ||
					result.Outcome.Observed != nil || !reflect.DeepEqual(after.Columns, loaded.Baseline.Columns) || !reflect.DeepEqual(after.Keys, loaded.Baseline.Keys) {
					t.Fatal("failed group left partial changes", result.Outcome.Steps[0].State)
				}
				return
			}
			observed := result.Outcome.Observed
			if result.Outcome.State != "applied" || observed == nil || after.Fingerprint != observed.Fingerprint || len(after.Columns) != 7 ||
				after.Keys[0].Columns[0] != id || !slices.Equal(after.Keys[1].Columns, []string{code, id}) || after.Keys[2].Columns[0] != code ||
				after.Keys[2].ReferenceColumns[0] != "code" || after.Columns[1].Nullable || !after.Columns[3].Nullable {
				t.Fatal("fresh observation did not match projected keys or columns", result.Outcome.State, result.Outcome.Steps[0].State)
			}
			_, rows, err := peer.catalogQuery(ctx, `SELECT "other""code", CAST(amount AS VARCHAR), system.main.hex(digest), v, "text", raw FROM entries ORDER BY "key"`)
			if err != nil || !reflect.DeepEqual(rows, [][]any{{"NULL", nil, "", int64(5), nil, nil}, {"", "2.12", "00FF", int64(-3), nil, nil}}) {
				t.Fatal("projected values did not round trip", err)
			}
		})
	}
}

func TestDuckDBReconstructionKeylessAndOrderedPrimary(t *testing.T) {
	owner, peer := openReconstructionOwners(t)
	ctx := t.Context()
	managedFixtureSQL(t, peer.conn, `
        CREATE TABLE catalog_parent(id BIGINT UNIQUE);
        CREATE TABLE logs(tag VARCHAR NOT NULL, seq INTEGER NOT NULL, parent_id BIGINT, payload BLOB);
        INSERT INTO catalog_parent VALUES (5);
        INSERT INTO logs VALUES ('',1,5,from_hex('00FF')),('',1,5,from_hex('00FF')),('NULL',1,NULL,NULL);`)
	target := tableedit.Target{Schema: "main", Table: "logs"}
	load := func() tableedit.Baseline {
		t.Helper()
		base, err := owner.StructureLoad(ctx, target)
		if err != nil || !tableedit.ValidBaseline(base) {
			t.Fatal("load failed", err)
		}
		return base
	}
	if b := load(); b.Keys == nil || len(b.Keys) != 0 || b.Limitations[0] != tableedit.DuckDBKeylessReconstructionLimitation {
		t.Fatal("keyless evidence fabricated a key")
	}
	if _, err := peer.reviewedTypedChangeTable(ctx, "main", "logs"); err == nil {
		t.Fatal("rebuild weakened row identity")
	}
	change := func(draft tableedit.Draft, expected string) tableedit.Baseline {
		t.Helper()
		var store tableedit.Store
		before, err := store.Load(ctx, owner, target)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := store.PreviewContext(ctx, owner, before.Baseline.ID, draft)
		if expected == "refused" {
			if err == nil {
				t.Fatal("unsafe or redundant key edit was previewed")
			}
			return load()
		}
		if err != nil || preview.Plan == nil {
			t.Fatal("preview was refused", err)
		}
		plan := preview.Plan
		if key := tableedit.DuckDBReconstructionKey(draft); key != nil && key.Action != "add" && !slices.Contains(plan.Risks, tableedit.DuckDBKeyRemovalRisk) {
			t.Fatal("missing removal warning")
		}
		result, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: plan.ID})
		if err != nil || result.Outcome == nil || result.Outcome.Steps[0].State != expected {
			t.Fatal("unexpected key result", err)
		}
		after := load()
		if expected == "applied" {
			observed := result.Outcome.Observed
			if observed == nil || observed.Fingerprint != after.Fingerprint || !reflect.DeepEqual(observed.Keys, after.Keys) || before.Baseline.NativeTargetID == after.NativeTargetID {
				t.Fatal("key observation mismatch")
			}
		} else if before.Baseline.Fingerprint != after.Fingerprint || result.Outcome.Observed != nil {
			t.Fatal("failed copy changed the table")
		}
		return after
	}
	primary := func(action string, names ...string) tableedit.Draft {
		return tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{{Action: action, Kind: "primary", Name: "PRIMARY", Columns: names}}}
	}
	change(primary("drop"), "refused")
	change(primary("add", "parent_id"), "refused")
	change(primary("add", "seq", "tag"), "rolledBack")
	change(tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true, ColumnOrder: []string{"payload", "seq", "parent_id", "tag"}}, "applied")
	_, rows, err := peer.catalogQuery(ctx, `SELECT tag,system.main.hex(payload),system.main.count(*)::BIGINT FROM logs GROUP BY tag,payload ORDER BY tag`)
	if err != nil || !reflect.DeepEqual(rows, [][]any{{"", "00FF", int64(2)}, {"NULL", nil, int64(1)}}) {
		t.Fatal("lost duplicate or NULL in keyless relation", err)
	}
	managedFixtureSQL(t, peer.conn, `DELETE FROM logs WHERE tag=''; INSERT INTO logs VALUES (from_hex('00FF'),1,5,''),(NULL,2,NULL,'')`)
	foreign := tableedit.KeyEdit{Action: "add", Kind: "foreign", Name: "FOREIGN", Columns: []string{"parent_id"}, Reference: &tableedit.Target{Schema: "main", Table: "catalog_parent"}, ReferenceColumns: []string{"id"}, OnUpdate: "NO ACTION", OnDelete: "NO ACTION"}
	b := change(tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{foreign}}, "applied")
	if len(b.Keys) != 1 || b.Keys[0].Kind != "foreign" {
		t.Fatal("lost reference to keyless parent with UNIQUE")
	}
	b = change(primary("add", "seq", "tag"), "applied")
	if len(b.Keys) != 2 || !slices.Equal(b.Keys[0].Columns, []string{"seq", "tag"}) || b.Keys[1].Kind != "foreign" {
		t.Fatal("unordered primary key or lost relationship")
	}
	change(primary("replace", "seq", "tag"), "refused")
	change(primary("replace", "seq"), "rolledBack")
	b = change(primary("replace", "tag", "seq"), "applied")
	if !slices.Equal(b.Keys[0].Columns, []string{"tag", "seq"}) {
		t.Fatal("key order did not change")
	}
	b = change(primary("drop"), "applied")
	if len(b.Keys) != 1 || b.Keys[0].Kind != "foreign" || b.Columns[1].Nullable || b.Columns[3].Nullable {
		t.Fatal("removing primary key lost existing facts")
	}
	b = change(tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{{Kind: "foreign", Name: "FOREIGN", Action: "drop"}}}, "applied")
	if b.Keys == nil || len(b.Keys) != 0 {
		t.Fatal("did not return to keyless table")
	}
}
