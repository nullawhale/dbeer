//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"context"
	"slices"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReconstructionChecksRequireExactReadOnlyProof(t *testing.T) {
	owner, peer := openReconstructionOwners(t)
	ctx := t.Context()
	managedFixtureSQL(t, peer.conn, "CREATE TABLE parents (number INTEGER PRIMARY KEY); INSERT INTO parents VALUES (1);"+
		"CREATE TABLE entries (id INTEGER PRIMARY KEY, \"q\"\"ty\" DECIMAL(12,3), code INTEGER, old VARCHAR);"+
		"INSERT INTO entries VALUES (1, 1.234, 1, ''), (2, NULL, 1, NULL), (3, 999999.000, 2, 'NULL'), (4, 2.000, NULL, NULL)")
	var store tableedit.Store
	target := tableedit.Target{Schema: "main", Table: "entries"}
	loaded, err := store.Load(ctx, owner, target)
	if err != nil {
		t.Fatal(err)
	}
	base := *loaded.Baseline
	required := false
	changes := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{
		{Name: "q\"ty", Type: &tableedit.DataType{Kind: "numeric", Precision: 4, Scale: 2}, Nullable: &required},
		{Name: "old", Drop: true}, {Name: "code", Type: &tableedit.DataType{Kind: "bigint"}},
	}}
	original, err := store.PreviewContext(ctx, owner, base.ID, changes)
	if err != nil || len(original.Plan.ValidationChecks) != 0 {
		t.Fatal("ordinary preview acquired validation", err)
	}
	request := func(p *tableedit.Plan) tableedit.Apply {
		return tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	}
	if _, err := store.Validate(ctx, owner, request(original.Plan)); err == nil {
		t.Fatal("unreviewed checks ran")
	}
	run := func(d tableedit.Draft, counts ...string) *tableedit.Plan {
		t.Helper()
		reply, err := store.CheckedDuckDBPreview(ctx, owner, base.ID, d)
		if err != nil || len(reply.Plan.ValidationChecks) != len(counts) {
			t.Fatal("checked preview unavailable", err)
		}
		plan := reply.Plan
		op := request(plan)
		observed, err := store.Validate(ctx, owner, op)
		if err != nil || observed.Validation == nil || observed.Validation.State != "completed" || len(observed.Validation.Checks) != len(counts) {
			t.Fatal("validation did not finish on the managed owner", err)
		}
		for i, check := range observed.Validation.Checks {
			if check.ID != plan.ValidationChecks[i].ID || check.InvalidRows == nil || *check.InvalidRows != counts[i] ||
				(check.State == "passed") != (counts[i] == "0") {
				t.Fatal("incorrect validation observation", i, check.State)
			}
		}
		if _, err := store.Resolve(op); err != nil {
			t.Fatal("a read consumed the application plan")
		}
		return plan
	}
	run(tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{{Kind: "unique", Name: "UNIQUE", Columns: []string{"code"}, Action: "add"}}}, "2")
	run(tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{{Kind: "foreign", Name: "FOREIGN", Columns: []string{"code"}, Action: "add",
		Reference: &tableedit.Target{Schema: "main", Table: "parents"}, ReferenceColumns: []string{"number"}, OnUpdate: "NO ACTION", OnDelete: "NO ACTION"}}}, "1")
	plan := run(changes, "2", "1", "2", "0")
	forged := *plan
	forged.ValidationChecks = slices.Clone(plan.ValidationChecks)
	altered := "SELECT 0"
	forged.ValidationChecks[0].SQL = &altered
	if got := owner.StructureValidate(ctx, base, forged); len(got) != 1 || got[0].State != "failed" || got[0].InvalidRows != nil {
		t.Fatal("changed SQL admitted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if reply, err := store.Validate(cancelled, owner, request(plan)); err != nil || reply.Validation.State != "cancelled" {
		t.Fatal("cancelled data check ran")
	}
	managedFixtureSQL(t, peer.conn, "UPDATE entries SET code=1 WHERE id=3")
	result, err := store.Validate(ctx, owner, request(plan))
	if err != nil || result.Validation.State != "failed" || result.Validation.Checks[0].InvalidRows != nil {
		t.Fatal("changed rows were treated as reviewed input")
	}
	if current, err := owner.StructureLoad(ctx, target); err != nil || !slices.EqualFunc(current.Columns, base.Columns, func(a, b tableedit.ObservedColumn) bool {
		return a.Name == b.Name && a.NativeType == b.NativeType && a.Nullable == b.Nullable
	}) {
		t.Fatal("validation changed the original table")
	}
}
