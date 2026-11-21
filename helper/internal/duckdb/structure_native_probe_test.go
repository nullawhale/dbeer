//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"reflect"
	"testing"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

func TestDuckDBStructureNativeTransactionalCreateSnapshot(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	ctx := t.Context()
	var store tableedit.Store
	begin := func(name string) *reviewedTransaction {
		t.Helper()
		plan, _ := reviewedCreateFixture(t, &store, actor, name, name)
		tx := &reviewedTransaction{owner: actor.conn, catalog: "reviewed structure",
			plan: []reviewedStatement{{sql: plan.SQL[0], kind: db.StatementTypeCreate}}, receipt: reviewedTxReceipt{State: reviewedTxArmed}}
		if err := tx.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	assertVisible := func(owner *Session, name string, want int64) {
		t.Helper()
		_, rows, err := owner.catalogQuery(ctx, "SELECT count(*) FROM system.main.duckdb_tables() WHERE table_name=? AND schema_name='main'", name)
		if err != nil || !reflect.DeepEqual(rows, [][]any{{want}}) {
			t.Fatalf("transaction visibility disagreed: %v", err)
		}
	}
	known := begin("created")
	if err := known.ApplyNext(ctx); err != nil {
		t.Fatal(err)
	}
	assertVisible(actor, "created", 1)
	assertVisible(peer, "created", 0)
	if err := known.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertVisible(peer, "created", 1)

	stale := begin("race")
	assertVisible(actor, "race", 0)
	for _, sql := range []string{"CREATE TABLE race(winner BIGINT)", "INSERT INTO race VALUES (9223372036854775807)"} {
		var result db.Result
		state := db.Query(peer.conn, sql, &result)
		db.DestroyResult(&result)
		if state != db.StateSuccess {
			t.Fatal("could not stage the concurrent same-name winner")
		}
	}
	assertVisible(actor, "race", 0)
	if err := stale.ApplyNext(ctx); err == nil || stale.Status().State != reviewedTxRollbackOnly || stale.Status().Steps[0].Ack != reviewedRejected {
		t.Fatal("native CREATE failed to detect conflict outside the actor's snapshot", err)
	}
	if err := stale.Rollback(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	_, rows, err := peer.catalogQuery(ctx, "SELECT winner FROM race")
	if err != nil || !reflect.DeepEqual(rows, [][]any{{int64(9223372036854775807)}}) {
		t.Fatal("concurrent same-name winner changed", err)
	}
}
