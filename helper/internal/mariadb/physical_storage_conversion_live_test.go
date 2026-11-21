package mariadb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

type mariaDBStorageConversionApplyOwner struct {
	*Session
	t *testing.T
}

func (owner mariaDBStorageConversionApplyOwner) PhysicalObserve(context.Context, tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	owner.t.Error("Apply attempted name-only observation after releasing WRITE")
	return nil, tableedit.ErrStale
}

func TestMariaDBPhysicalStorageConversionStoreLive(t *testing.T) {
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_storage_change_%d", time.Now().UnixNano())}
	prefix := QuoteIdentifier(target.Schema) + "."
	q, clone, hold := prefix+QuoteIdentifier(target.Table), prefix+QuoteIdentifier(target.Table+"_copy"), prefix+QuoteIdentifier(target.Table+"_hold")
	aria := prefix + QuoteIdentifier(target.Table+"_aria")
	native := "(z INT NOT NULL, a BIGINT DEFAULT NULL) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin "
	dataRun(t, peer, "CREATE TABLE "+q+" "+native+mariaDBExplicitCreateSuffix("InnoDB"))
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q+", "+clone+", "+hold+", "+aria)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(7,NULL),(7,NULL),(7,9007199254740993),(7,-9223372036854775808),(7,9223372036854775807)")
	dataRun(t, peer, "CREATE TABLE "+clone+" LIKE "+q)
	dataRun(t, peer, "INSERT INTO "+clone+" SELECT * FROM "+q)
	dataRun(t, peer, "CREATE TABLE "+aria+" "+native+mariaDBExplicitCreateSuffix("Aria"))
	dataRun(t, owner, "SELECT LAST_INSERT_ID(431)")

	capture := func() tableedit.Baseline {
		t.Helper()
		b, err := owner.StructureLoad(ctx, target)
		if err != nil {
			t.Fatalf("could not read current native table: %v", err)
		}
		return b
	}
	rows := func() [][]*string {
		t.Helper()
		return dataRun(t, owner, "SELECT z,CAST(a AS CHAR),LAST_INSERT_ID() FROM "+q+" ORDER BY z,a").Rows
	}
	wantRows := rows()
	original := capture()
	if original.NativeTargetID == "" {
		t.Fatal("missing original InnoDB dictionary identity")
	}
	inspection, err := owner.PhysicalInspect(ctx, target)
	if err != nil || !reflect.DeepEqual(inspection.Operations, []string{"onlineIndex"}) {
		t.Fatal("existing ordinary inspection opened an unnegotiated storage action")
	}
	draft := func(engine string) tableedit.PhysicalDraft {
		return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
			Kind: "storageEngine", Engine: engine, Algorithm: "COPY", Lock: "EXCLUSIVE",
		}}
	}
	shared, inplace, fromAria := draft("MyISAM"), draft("MyISAM"), draft("InnoDB")
	shared.Intent.Lock, inplace.Intent.Algorithm, fromAria.Target.Table = "SHARED", "INPLACE", target.Table+"_aria"
	for _, invalid := range []tableedit.PhysicalDraft{shared, inplace, draft("InnoDB"), draft("Aria"), fromAria} {
		if p, err := owner.PhysicalPrepare(ctx, invalid); err == nil || len(p.SQL) != 0 {
			t.Fatal("unreviewed algorithm, lock, existing engine or Aria reached a physical plan")
		}
	}

	var store tableedit.PhysicalStore
	preview := func(engine string, baseline tableedit.Baseline) *tableedit.PhysicalPlan {
		t.Helper()
		r, err := store.Preview(ctx, owner, draft(engine))
		if err != nil || r.Plan == nil {
			t.Fatalf("could not prepare exact storage conversion: %v", err)
		}
		p := r.Plan
		want := mariaDBDDLPrefix + "ALTER TABLE " + q + " " + mariaDBExplicitCreateSuffix(engine) + ", ALGORITHM=COPY, LOCK=EXCLUSIVE;"
		evidence, ok := p.Evidence.(mariaDBStorageConversionEvidence)
		if !ok || evidence.TableID != baseline.NativeTargetID || evidence.Baseline.Fingerprint != baseline.Fingerprint ||
			!reflect.DeepEqual(p.SQL, []string{want}) || !p.Destructive || p.TransactionMode != "implicitCommit" ||
			len(p.Consequences) != 1 || p.Consequences[0].Kind != "storageEngine" || p.Consequences[0].Object != engine {
			t.Fatal("preview did not bind the native engine, complete source identity and exact COPY")
		}
		return p
	}
	apply := func(p *tableedit.PhysicalPlan, state, step string) *tableedit.PhysicalOutcome {
		t.Helper()
		r := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		reply, err := store.Apply(ctx, mariaDBStorageConversionApplyOwner{owner, t}, r)
		if err != nil || reply.Outcome == nil || reply.Outcome.ExecutionID != r.ExecutionID || reply.Outcome.PlanID != p.ID ||
			reply.Outcome.State != state || len(reply.Outcome.Steps) != 1 || reply.Outcome.Steps[0].State != step {
			t.Fatalf("physical storage owner did not retain the expected receipt: %v %+v", err, reply.Outcome)
		}
		if status := store.Status(); !reflect.DeepEqual(status.Outcome, reply.Outcome) {
			t.Fatal("original-owner status changed the retained storage receipt")
		}
		if _, err := store.Apply(ctx, owner, r); err == nil {
			t.Fatal("consumed storage conversion replayed")
		}
		return reply.Outcome
	}

	p := preview("MyISAM", original)
	owner.structureExecuteOverride = func(execute func() error) error {
		dataRun(t, peer, "RENAME TABLE "+q+" TO "+hold+", "+clone+" TO "+q+", "+hold+" TO "+clone)
		return execute()
	}
	stopped := apply(p, "failed", "notStarted")
	owner.structureExecuteOverride = nil
	replacement := capture()
	if replacement.NativeTargetID == original.NativeTargetID || replacement.Fingerprint != original.Fingerprint ||
		replacement.NativeDefinition != original.NativeDefinition || stopped.Reconciled || len(stopped.Observed) != 0 || stopped.RefreshError == "" {
		t.Fatal("an identical source replacement was not distinguished by its original InnoDB ID")
	}
	if r, err := store.Reconcile(ctx, owner); err != nil || r.Outcome == nil || !r.Outcome.Reconciled || r.Outcome.State != "failed" {
		t.Fatal("explicit current-name inspection did not preserve the stopped receipt")
	}

	p = preview("MyISAM", replacement)
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		for _, sql := range []string{"ALTER TABLE " + q + " NOWAIT COMMENT='blocked'", "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(8,0)"} {
			reply := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: sql})
			if reply.Type != "error" || !reply.Connected || reply.SQLState != "HY000" {
				return errors.New("peer write or DDL escaped the original lock after native COPY")
			}
		}
		return nil
	}
	forward := apply(p, "applied", "applied")
	owner.structureExecuteOverride = nil
	if !forward.Reconciled || forward.RefreshError != "" || forward.Steps[0].Message != "" || len(forward.Observed) != 1 ||
		forward.Observed[0].Target != target || forward.Observed[0].StorageEngine != "MyISAM" ||
		!strings.Contains(forward.Observed[0].Definition, "ROW_FORMAT=FIXED") || !reflect.DeepEqual(wantRows, rows()) {
		t.Fatal("locked MyISAM result did not retain exact metadata, duplicate/NULL rows, integers and LAST_INSERT_ID")
	}
	myisam := capture()
	if myisam.NativeTargetID != "" || myisam.NativeDefinition != forward.Observed[0].Definition {
		t.Fatal("locked MyISAM definition did not match the verified native result")
	}
	back := apply(preview("InnoDB", myisam), "applied", "applied")
	innodb := capture()
	if !back.Reconciled || len(back.Observed) != 1 || back.Observed[0].StorageEngine != "InnoDB" ||
		back.Observed[0].Definition != original.NativeDefinition || innodb.NativeDefinition != original.NativeDefinition ||
		innodb.NativeTargetID == "" || innodb.NativeTargetID == replacement.NativeTargetID ||
		!reflect.DeepEqual(wantRows, rows()) {
		t.Fatal("the reverse conversion did not preserve source rows and restore the exact InnoDB DYNAMIC definition with a new ID")
	}

	p = preview("MyISAM", innodb)
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return &wire.MyError{Code: 1105, Message: "simulated ERR after native COPY"}
	}
	uncertain := apply(p, "outcomeUnknown", "unknown")
	owner.structureExecuteOverride = nil
	if uncertain.Reconciled || len(uncertain.Observed) != 0 || uncertain.RefreshError == "" ||
		!store.NeedsReconciliation() || store.Close() || !reflect.DeepEqual(wantRows, rows()) {
		t.Fatal("the uncertain native result was replaced by a name lookup, lost exact data, or allowed premature close")
	}
	if _, err := store.Preview(ctx, owner, draft("InnoDB")); err == nil {
		t.Fatal("an unresolved storage receipt allowed another preview")
	}
	resolved, err := store.Reconcile(ctx, owner)
	if err != nil || resolved.Outcome == nil || !resolved.Outcome.Reconciled || resolved.Outcome.State != "outcomeUnknown" ||
		resolved.Outcome.ExecutionID != uncertain.ExecutionID || len(resolved.Outcome.Observed) != 1 ||
		resolved.Outcome.Observed[0].StorageEngine != "MyISAM" {
		t.Fatal("explicit current storage observation erased the original uncertain acknowledgement")
	}

	p = preview("InnoDB", capture())
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated transport loss after native COPY")
	}
	disconnected := apply(p, "outcomeUnknown", "unknown")
	owner.structureExecuteOverride = nil
	if owner.TransactionStatus() != "unknown" || disconnected.Reconciled || len(disconnected.Observed) != 0 ||
		disconnected.RefreshError == "" || !store.NeedsReconciliation() {
		t.Fatal("transport loss did not retain uncertainty on the disconnected owner")
	}
	got := dataRun(t, peer, "SELECT z,CAST(a AS CHAR) FROM "+q+" ORDER BY z,a").Rows
	if len(got) != len(wantRows) {
		t.Fatal("transport loss changed the retained row count")
	}
	for i, row := range got {
		if !reflect.DeepEqual(row, wantRows[i][:2]) {
			t.Fatal("transport loss changed a retained source value")
		}
	}
}
