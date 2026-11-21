package mariadb

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBReviewedVarcharWidenLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: "g1_varchar_widen_" + strconv.FormatInt(time.Now().UnixNano(), 10)}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	ddl := "CREATE TABLE " + q + " (kept INT DEFAULT NULL, label VARCHAR(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, payload VARBINARY(8), KEY keep_index(kept) COMMENT 'index comment') ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='table comment'"
	insert := "INSERT INTO " + q + " VALUES (NULL,NULL,NULL),(NULL,NULL,NULL),(1,'',X''),(1,'a  ',X'00FF'),(2,_utf8mb4 0xF09F8C8D,X'20')"
	recreate := func(sql string) {
		t.Helper()
		dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
		dataRun(t, peer, sql)
		dataRun(t, peer, insert)
	}
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	var store tableedit.Store
	load := func() *tableedit.Baseline {
		t.Helper()
		r, err := store.Load(ctx, owner, target)
		if err != nil || r.Baseline == nil || r.Baseline.NativeTargetID == "" {
			t.Fatal("native baseline lacks a stable InnoDB identity")
		}
		return r.Baseline
	}
	draft := func(length int) tableedit.Draft {
		return tableedit.Draft{MariaDBVarcharWiden: true, AuthoringVersion: 2, Columns: []tableedit.Column{},
			Changes: []tableedit.ColumnChange{{Name: "label", Type: &tableedit.DataType{Kind: "varchar", Length: length}}}}
	}
	preview := func(b *tableedit.Baseline, length int) *tableedit.Plan {
		t.Helper()
		p, err := store.PreviewContext(ctx, owner, b.ID, draft(length))
		if err != nil || p.Plan == nil || len(p.Plan.SQL) != 1 || len(p.Plan.Conditions) != 1 || p.Plan.Destructive ||
			!p.Plan.Conditions[0].MariaDBVarcharWiden || p.Plan.Conditions[0].NativeTargetID != b.NativeTargetID {
			t.Fatalf("cannot produce one identity-bound VARCHAR review: %v", err)
		}
		want := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN `label` varchar(" + strconv.Itoa(length) + ") CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
		if p.Plan.SQL[0] != want {
			t.Fatal("reviewed DDL differs from the original native declaration around its length")
		}
		return p.Plan
	}
	apply := func(p *tableedit.Plan, execution string) *tableedit.Outcome {
		t.Helper()
		r, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: execution})
		if err != nil || r.Outcome == nil || len(r.Outcome.Steps) != 1 {
			t.Fatalf("missing one native VARCHAR receipt: %v", err)
		}
		return r.Outcome
	}

	for _, sql := range []string{
		strings.Replace(ddl, "ROW_FORMAT=DYNAMIC", "ROW_FORMAT=COMPACT", 1),
		strings.Replace(ddl, "DEFAULT NULL, payload", "DEFAULT 'retained', payload", 1),
		strings.Replace(ddl, "keep_index(kept)", "keep_index(label(8))", 1),
	} {
		recreate(sql)
		b := load()
		if _, err := store.PreviewContext(ctx, owner, b.ID, draft(34)); err == nil {
			t.Fatal("out-of-scope row format, default or dependent index entered the reviewed plan")
		}
	}

	recreate(ddl)
	dataRun(t, owner, "SET SESSION sql_mode=''")
	unstrict := load()
	if _, err := store.PreviewContext(ctx, owner, unstrict.ID, draft(40)); err == nil {
		t.Fatal("a non-strict session entered the reviewed widening plan")
	}
	dataRun(t, owner, "SET SESSION sql_mode=DEFAULT")
	before := load()
	for _, invalid := range []tableedit.Draft{draft(31), draft(32), draft(64)} {
		if _, err := store.PreviewContext(ctx, owner, before.ID, invalid); err == nil {
			t.Fatal("shrink, no-op or cross-class length entered the reviewed plan")
		}
	}
	mixed := draft(35)
	mixed.Changes[0].Default = &tableedit.Default{Kind: "null"}
	if _, err := store.PreviewContext(ctx, owner, before.ID, mixed); err == nil {
		t.Fatal("combined column edits entered the reviewed plan")
	}
	legacy := draft(40)
	legacy.MariaDBVarcharWiden = false
	legacyPlan, err := store.PreviewContext(ctx, owner, before.ID, legacy)
	if err != nil || legacyPlan.Plan == nil || len(legacyPlan.Plan.SQL) != 1 || strings.Contains(legacyPlan.Plan.SQL[0], "ALGORITHM=") {
		t.Fatal("markerless V2 widening changed its existing review behavior")
	}

	stale := preview(before, 40)
	owner.structureExecuteOverride = func(execute func() error) error {
		recreate(ddl)
		return execute()
	}
	stopped := apply(stale, tableedit.Token())
	owner.structureExecuteOverride = nil
	if stopped.Steps[0].State != "notStarted" || stopped.Observed != nil || stopped.RefreshError == "" {
		t.Fatal("a late same-name replacement should stop before dispatch and stay outside the receipt")
	}
	current := load()
	if current.Fingerprint != before.Fingerprint || current.NativeTargetID == before.NativeTargetID {
		t.Fatal("the replacement did not reproduce the same definition with a different native identity")
	}
	qualifiedProjection := "SELECT kept,HEX(label),HEX(payload) FROM " + q + " ORDER BY kept,HEX(label),HEX(payload)"
	originalRows := dataRun(t, peer, qualifiedProjection).Rows
	dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
	plan := preview(current, 63)
	writeBlocked := false
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		result, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(3,'blocked',NULL)")
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		writeBlocked = errors.As(err, &native) && native.Code == 1205
		return nil
	}
	applied := apply(plan, tableedit.Token())
	owner.structureExecuteOverride = nil
	if applied.State != "applied" || applied.Observed == nil || applied.Observed.NativeTargetID != current.NativeTargetID ||
		applied.Steps[0].Message != "" || applied.RefreshError != "" || !writeBlocked ||
		!mariaDBTypedStructurePreserved(*current, *applied.Observed, plan.Conditions[0]) ||
		!mariaDBNativeStructurePreserved(*current, *applied.Observed, plan.Conditions[0]) {
		t.Fatalf("native acknowledgement or original lock-held observation was missing: %+v", applied.Steps)
	}
	if !reflect.DeepEqual(originalRows, dataRun(t, peer, qualifiedProjection).Rows) {
		t.Fatal("exact rows, duplicate multiplicity, Unicode or binary bytes changed")
	}
	lastID := dataRun(t, owner, "SELECT LAST_INSERT_ID()").Rows
	if len(lastID) != 1 || len(lastID[0]) != 1 || lastID[0][0] == nil || *lastID[0][0] != "9007199254740993" {
		t.Fatal("the reviewed change altered the original session LAST_INSERT_ID")
	}
	dataRun(t, peer, "INSERT INTO "+q+"(kept) VALUES(10)")
	future := dataRun(t, peer, "SELECT label FROM "+q+" WHERE kept=10").Rows
	if len(future) != 1 || len(future[0]) != 1 || future[0][0] != nil {
		t.Fatal("future inserts did not preserve the SQL NULL default")
	}
	dataRun(t, peer, "INSERT INTO "+q+"(kept,label) VALUES(11,REPEAT('a',63))")

	largeDDL := strings.Replace(ddl, "VARCHAR(32)", "VARCHAR(64)", 1)
	recreate(largeDDL)
	large := load()
	next := preview(large, 100)
	owner.afterStructureStep = func(int) { recreate(largeDDL) }
	replaced := apply(next, tableedit.Token())
	owner.afterStructureStep = nil
	if replaced.State != "applied" || replaced.Observed == nil || replaced.Observed.NativeTargetID != large.NativeTargetID ||
		!mariaDBTypedStructurePreserved(*large, *replaced.Observed, next.Conditions[0]) || load().NativeTargetID == large.NativeTargetID {
		t.Fatal("refresh observed a same-name replacement instead of returning original lock-held evidence")
	}

	next = preview(load(), 100)
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated loss of the native acknowledgement")
	}
	execution := tableedit.Token()
	unknown := apply(next, execution)
	owner.structureExecuteOverride = nil
	outcome := store.Status().Outcome
	if unknown.State != "outcomeUnknown" || unknown.Steps[0].State != "unknown" || unknown.Observed != nil || unknown.RefreshError == "" ||
		outcome == nil || outcome.ExecutionID != execution || outcome.PlanID != next.ID || outcome.State != "outcomeUnknown" {
		t.Fatal("the lost acknowledgement did not retain its original uncertain receipt")
	}
	if _, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: next.ID, Digest: next.Digest, ExecutionID: tableedit.Token()}); err == nil {
		t.Fatal("an uncertain review retained replay authority")
	}
}
