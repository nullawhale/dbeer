//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReconstructionPreservesOtherKeys(t *testing.T) {
	owner, peer := openReconstructionOwners(t)
	ctx := t.Context()
	managedFixtureSQL(t, peer.conn, `
		CREATE TABLE "FirstParent"(id BIGINT PRIMARY KEY);
		CREATE TABLE "SecondParent"(id BIGINT PRIMARY KEY, code VARCHAR, "Group" INTEGER, UNIQUE("Group", code));
		CREATE TABLE items(id INTEGER PRIMARY KEY, parent_id BIGINT, code VARCHAR, group_id INTEGER, marker VARCHAR,
			FOREIGN KEY(parent_id) REFERENCES firstparent(id), UNIQUE(code, id),
			FOREIGN KEY(group_id, code) REFERENCES secondparent("group", code));
		INSERT INTO "FirstParent" VALUES (5), (9);
		INSERT INTO "SecondParent" VALUES (5,'alpha',2), (9,'beta',3);
		INSERT INTO items VALUES (1,5,'alpha',2,'x'), (2,9,'beta',3,'x'), (3,NULL,NULL,NULL,NULL);`)
	target := tableedit.Target{Schema: "main", Table: "items"}
	read := func() tableedit.Baseline {
		t.Helper()
		base, err := owner.StructureLoad(ctx, target)
		if err != nil {
			t.Fatal("could not observe all keys", err)
		}
		return base
	}
	base := read()
	if len(base.Keys) != 4 || base.Keys[1].Name != "FOREIGN" || base.Keys[1].Reference.Table != "FirstParent" ||
		base.Keys[2].Name != "UNIQUE" || base.Keys[3].Name != "FOREIGN 2" ||
		!slices.Equal(base.Keys[3].ReferenceColumns, []string{"Group", "code"}) {
		t.Fatal("lost ordered secondary constraint facts")
	}
	apply := func(draft tableedit.Draft, expected string) tableedit.Baseline {
		t.Helper()
		var store tableedit.Store
		load, err := store.Load(ctx, owner, target)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := store.PreviewContext(ctx, owner, load.Baseline.ID, draft)
		if expected == "refused" {
			if err == nil {
				t.Fatal("accepted ambiguous or stale key edit")
			}
			return read()
		}
		if err != nil || preview.Plan == nil || !preview.Plan.Destructive || len(preview.Plan.SQL) != 1 {
			t.Fatal("missing aggregate preview", err)
		}
		plan := preview.Plan
		if !strings.Contains(plan.SQL[0], `REFERENCES "FirstParent" ("id")`) {
			t.Fatal("preview silently removed an untouched relationship")
		}
		result, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: plan.ID})
		if err != nil || result.Outcome == nil || result.Outcome.Steps[0].State != expected {
			if result.Outcome != nil {
				t.Log("terminal", result.Outcome.State, result.Outcome.Steps[0].State)
			}
			t.Fatal("unexpected key receipt", err)
		}
		now := read()
		if expected == "applied" {
			observed := result.Outcome.Observed
			if observed == nil || !reflect.DeepEqual(observed.Keys, now.Keys) || observed.Fingerprint != now.Fingerprint ||
				observed.NativeTargetID == load.Baseline.NativeTargetID {
				t.Fatal("committed keys or row evidence did not match a fresh observation")
			}
		} else if now.Fingerprint != load.Baseline.Fingerprint || result.Outcome.Observed != nil {
			t.Fatal("failed constraint lost original table or claimed an observation")
		}
		return now
	}
	edit := func(k tableedit.KeyEdit) tableedit.Draft {
		return tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{k}}
	}
	order := []string{"marker", "code", "parent_id", "id", "group_id"}
	reordered := apply(tableedit.Draft{Reconstruct: true, AllowDestructive: true, AuthoringVersion: 5, ColumnOrder: order}, "applied")
	if !reflect.DeepEqual(reordered.Keys, base.Keys) || reordered.Columns[0].Name != "marker" {
		t.Fatal("reordering changed a key")
	}
	for _, k := range []tableedit.KeyEdit{
		{Action: "drop", Kind: "foreign", Name: "FOREIGN 3"},
		{Action: "drop", Kind: "foreign", Name: "FOREIGN 02"},
		{Action: "add", Kind: "unique", Name: "UNIQUE", Columns: []string{"code", "id"}},
		{Action: "replace", Kind: "unique", Name: "UNIQUE", Columns: []string{"id"}},
		{Action: "replace", Kind: "unique", Name: "UNIQUE", Columns: []string{"missing"}},
	} {
		apply(edit(k), "refused")
	}
	apply(edit(tableedit.KeyEdit{Action: "add", Kind: "unique", Name: "UNIQUE", Columns: []string{"marker"}}), "rolledBack")
	second := tableedit.KeyEdit{Action: "replace", Kind: "foreign", Name: "FOREIGN 2", Columns: []string{"parent_id"},
		Reference: &tableedit.Target{Schema: "main", Table: "SecondParent"}, ReferenceColumns: []string{"id"},
		OnUpdate: "NO ACTION", OnDelete: "NO ACTION"}
	replaced := apply(edit(second), "applied")
	if !reflect.DeepEqual(replaced.Keys[:3], base.Keys[:3]) || !slices.Equal(replaced.Keys[3].Columns, second.Columns) {
		t.Fatal("replacing the second foreign key changed the first or the unique constraint")
	}
	dropped := apply(edit(tableedit.KeyEdit{Action: "drop", Kind: "foreign", Name: "FOREIGN 2"}), "applied")
	if !reflect.DeepEqual(dropped.Keys, base.Keys[:3]) {
		t.Fatal("dropping the second key touched other constraints")
	}
	second.Action, second.Name = "add", "FOREIGN"
	second.Columns, second.ReferenceColumns = []string{"group_id", "code"}, []string{"Group", "code"}
	withForeign := apply(edit(second), "applied")
	if !reflect.DeepEqual(withForeign.Keys, base.Keys) {
		t.Fatal("adding a reference to a composite unique key changed its order")
	}
	withUnique := apply(edit(tableedit.KeyEdit{Action: "add", Kind: "unique", Name: "UNIQUE", Columns: []string{"group_id", "marker"}}), "applied")
	if len(withUnique.Keys) != 5 || withUnique.Keys[4].Name != "UNIQUE 2" {
		t.Fatal("missing second unique key")
	}
	apply(edit(tableedit.KeyEdit{Action: "replace", Kind: "unique", Name: "UNIQUE 2", Columns: []string{"group_id"}}), "applied")
	removed := apply(edit(tableedit.KeyEdit{Action: "drop", Kind: "unique", Name: "UNIQUE"}), "applied")
	if len(removed.Keys) != 4 || removed.Keys[3].Name != "UNIQUE" || !slices.Equal(removed.Keys[3].Columns, []string{"group_id"}) {
		t.Fatal("failed to retain and renumber a later unique key")
	}
	for _, statement := range []string{
		"INSERT INTO items (id, parent_id) VALUES (10,6)",
		"INSERT INTO items (id, group_id, code) VALUES (11,8,'missing')",
		"INSERT INTO items (id, group_id) VALUES (12,2)",
	} {
		requireDuckDBConstraintViolation(t, peer, statement)
	}
}
