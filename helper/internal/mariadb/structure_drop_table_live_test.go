package mariadb

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBReviewedDropTableStoreLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	if os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER") == "" {
		t.Skip("native InnoDB dictionary fixture is required")
	}
	settings.User = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER")
	settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	ctx := context.Background()
	open := func() *Session {
		t.Helper()
		adapter, err := Open(ctx, settings)
		if err != nil {
			t.Fatal(err)
		}
		owner := adapter.(*Session)
		t.Cleanup(owner.Close)
		return owner
	}
	s, peer := open(), open()
	target := tableedit.Target{Schema: settings.Database, Table: "reviewed_table_removal"}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	view := QuoteIdentifier(target.Schema) + ".`reviewed_table_removal_view`"
	create := "CREATE TABLE " + name + " (id INT PRIMARY KEY,n BIGINT NULL) ENGINE=InnoDB"
	dataRun(t, peer, create)
	t.Cleanup(func() {
		dataRun(t, peer, "DROP VIEW IF EXISTS "+view)
		dataRun(t, peer, "DROP TABLE IF EXISTS "+name)
	})
	var store tableedit.Store
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, DropTable: true}
	preview := func() (tableedit.Reply, error) {
		t.Helper()
		loaded, err := store.Load(ctx, s, target)
		if err != nil || loaded.Baseline == nil {
			t.Fatalf("could not load the original target: %v", err)
		}
		return store.PreviewContext(ctx, s, loaded.Baseline.ID, draft)
	}
	dataRun(t, peer, "CREATE VIEW "+view+" AS SELECT id FROM "+name)
	if reply, err := preview(); reply.Plan != nil || err == nil || !strings.Contains(err.Error(), "blocked by dependents") {
		t.Fatalf("dependent view did not block preview: %v", err)
	}
	dataRun(t, peer, "DROP VIEW "+view)
	loaded, err := store.Load(ctx, s, target)
	if err != nil || loaded.Baseline == nil || loaded.Baseline.NativeTargetID == "" {
		t.Fatalf("load did not retain the original table identity: %v", err)
	}
	dataRun(t, peer, "DROP TABLE "+name)
	dataRun(t, peer, create)
	if replacement, err := store.PreviewContext(ctx, s, loaded.Baseline.ID, draft); replacement.Plan != nil || err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("Preview adopted a same-name native replacement: %v", err)
	}
	plan := func() *tableedit.Plan {
		t.Helper()
		result, err := preview()
		if err != nil || result.Plan == nil || len(result.Plan.SQL) != 1 || result.Plan.SQL[0] != mariaDBDropTableSQL(target) ||
			!result.Plan.Destructive || !result.Plan.DroppedTarget || len(result.Plan.Consequences) != 1 || len(result.Plan.Conditions) != 1 || result.Plan.Conditions[0].NativeTargetID == "" {
			t.Fatalf("exact reviewed DROP was not prepared: %v", err)
		}
		return result.Plan
	}
	apply := func(p *tableedit.Plan) (tableedit.Reply, error) {
		return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	retained := plan()
	dataRun(t, peer, "DROP TABLE "+name)
	dataRun(t, peer, create)
	dataRun(t, peer, "INSERT INTO "+name+" VALUES (1,9223372036854775807)")
	stale, err := apply(retained)
	if err != nil || stale.Outcome == nil || stale.Outcome.State != "failed" || stale.Outcome.Steps[0].State != "notStarted" || stale.Outcome.DroppedTarget {
		t.Fatalf("review was replayed onto an identically shaped replacement: %v", err)
	}
	dataRun(t, peer, "SELECT id,n FROM "+name)
	retained = plan()
	applied, err := apply(retained)
	if err != nil || applied.Outcome == nil || applied.Outcome.State != "applied" || !applied.Outcome.DroppedTarget || len(applied.Outcome.Steps) != 1 || applied.Outcome.Steps[0].Message != "" {
		t.Fatalf("native guarded DROP did not finish: %v, %+v", err, applied.Outcome)
	}
	if _, err := apply(retained); err == nil {
		t.Fatal("a consumed destructive plan replayed")
	}

	dataRun(t, peer, create)
	retained = plan()
	s.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		return &wire.MyError{Code: 1598, State: "HY000", Message: "synthetic post-deletion binlog error"}
	}
	uncertain, err := apply(retained)
	s.structureExecuteOverride = nil
	if err != nil || uncertain.Outcome == nil || uncertain.Outcome.State != "outcomeUnknown" || uncertain.Outcome.DroppedTarget || uncertain.Outcome.Observed != nil || uncertain.Outcome.RefreshError == "" {
		t.Fatalf("post-deletion error did not retain an uncertain original-scope receipt: %v, %+v", err, uncertain.Outcome)
	}
	dataRun(t, peer, create)
	if status := store.Status().Outcome; status == nil || status.ExecutionID != uncertain.Outcome.ExecutionID || status.Observed != nil {
		t.Fatal("retained status reapplied or substituted a same-name table")
	}

	retained = plan()
	var recreated, waited bool
	s.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		result, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR " + create)
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		recreated = err == nil
		waited = errors.As(err, &native) && native.Code == 1205
		return nil
	}
	applied, err = apply(retained)
	s.structureExecuteOverride = nil
	if err != nil || applied.Outcome == nil || applied.Outcome.State != "applied" || !applied.Outcome.DroppedTarget || applied.Outcome.Observed != nil || !recreated && !waited {
		t.Fatalf("same-name recreation made the acknowledged receipt unsafe: %v, %+v", err, applied.Outcome)
	}
	if recreated && applied.Outcome.RefreshError == "" {
		t.Fatal("a same-name recreation hid uncertainty about the current name")
	}
	if waited {
		dataRun(t, peer, create)
	}
	dataRun(t, peer, "SELECT id,n FROM "+name)
}
