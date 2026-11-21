package mariadb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBMixedRebuildFixture(t *testing.T) (tableedit.Target, string, string, string) {
	t.Helper()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_mixed_rebuild_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id INT NOT NULL, short_text VARCHAR(63) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL COMMENT 'varchar', long_text TEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT 'text', bytes VARBINARY(32) DEFAULT NULL COMMENT 'bytes', amount DECIMAL(60,30) DEFAULT NULL, PRIMARY KEY(id), KEY kept(amount)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='exact mixed rebuild'"
	insert := "INSERT INTO " + q + " VALUES (1,_utf8mb4 0xF09F8C8D002020,REPEAT(_utf8mb4 0xF09F8C8D2020,2400),X'00FF002020',123456789012345678901234567890.123456789012345678901234567890),(2,_utf8mb4 0x65CC812020,_utf8mb4 0xC3A9002020,X'FFFE0000',-999999999999999999999999999999.999999999999999999999999999999),(3,NULL,NULL,NULL,NULL),(4,'','',X'',0),(5,'','',X'',0)"
	return target, q, create, insert
}

func TestMariaDBNativeMixedRebuildProbeLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	target, q, create, insert := mariaDBMixedRebuildFixture(t)
	dataRun(t, peer, strings.Replace(create, "KEY kept(amount)", "KEY kept(amount) COMMENT 'decimal key'", 1))
	defer dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, peer, insert)
	dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
	dataRun(t, owner, "LOCK TABLES "+q+" WRITE WAIT 5")
	defer dataRun(t, owner, "UNLOCK TABLES")
	identity := func() [][]*string {
		t.Helper()
		r := dataRun(t, owner, "SELECT t.TABLE_ID,t.SPACE,i.INDEX_ID,i.NAME FROM information_schema.INNODB_SYS_TABLES t JOIN information_schema.INNODB_SYS_INDEXES i ON i.TABLE_ID=t.TABLE_ID WHERE BINARY t.NAME=BINARY '"+target.Schema+"/"+target.Table+"' ORDER BY BINARY i.NAME").Rows
		if len(r) != 2 || len(r[0]) != 4 || len(r[1]) != 4 {
			t.Fatal("native dictionary identities unavailable")
		}
		return r
	}
	assertPeerBlocked := func() {
		t.Helper()
		r, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET amount=amount+1 WHERE id=1")
		if r != nil {
			r.Close()
		}
		var native *wire.MyError
		if !errors.As(err, &native) || native.Code != 1205 {
			t.Fatal("the native table lock did not exclude a competing writer")
		}
	}
	projection := "SELECT id,HEX(short_text),HEX(long_text),HEX(bytes),CAST(amount AS CHAR) FROM " + q + " ORDER BY id"
	beforeRows := dataRun(t, owner, projection).Rows
	originalDDL := dataRun(t, owner, "SHOW CREATE TABLE "+q).Rows
	originalIdentity := identity()
	ctx := context.Background()
	before, err := owner.StructureLoad(ctx, target)
	if err != nil || !tableedit.ValidBaseline(before) {
		t.Fatalf("native baseline is unavailable: %v", err)
	}
	retained, err := owner.captureMariaDBStructureRows(before)
	if err != nil || retained.lastID == nil || *retained.lastID != "9007199254740993" || retained.counter != nil {
		t.Fatal("the original exact row or session proof could not be read")
	}
	assertPeerBlocked()
	res, err := owner.work.client.Execute(mariaDBDDLPrefix + "ALTER TABLE " + q + " FORCE, ALGORITHM=INPLACE, LOCK=NONE")
	if err != nil || res == nil || res.Warnings != 0 {
		t.Fatal("native FORCE INPLACE did not complete without warnings")
	}
	res.Close()
	assertPeerBlocked()
	newID := identity()
	if *originalIdentity[0][0] == *newID[0][0] || *originalIdentity[0][1] == *newID[0][1] ||
		*originalIdentity[0][2] == *newID[0][2] || *originalIdentity[1][2] == *newID[1][2] {
		t.Fatal("FORCE did not rebuild native table, tablespace and both indexes")
	}
	after, err := owner.StructureLoad(ctx, target)
	if err != nil || !tableedit.VerifyColumnOrder(before, after, []string{"id", "short_text", "long_text", "bytes", "amount"}, false) ||
		!reflect.DeepEqual(originalDDL, dataRun(t, owner, "SHOW CREATE TABLE "+q).Rows) {
		t.Fatalf("native FORCE changed an unselected schema slot: %v", err)
	}
	if rows, err := owner.captureMariaDBStructureRows(after); err != nil || !retained.preserved(rows) ||
		!reflect.DeepEqual(beforeRows, dataRun(t, owner, projection).Rows) {
		t.Fatal("native FORCE changed an exact retained row value or session state")
	}
	if result := dataRun(t, owner, "CHECK TABLE "+q).Rows; len(result) != 1 || len(result[0]) != 4 || *result[0][2] != "status" || *result[0][3] != "OK" {
		t.Fatal("the rebuilt table did not pass native CHECK TABLE")
	}
}

func TestMariaDBReviewedMixedRebuildLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	ctx := context.Background()
	target, q, create, insert := mariaDBMixedRebuildFixture(t)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	recreate := func(ddl string) {
		t.Helper()
		dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
		dataRun(t, peer, ddl)
		dataRun(t, peer, insert)
	}
	var store tableedit.Store
	draft := tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true, MariaDBMixedRebuild: true}
	load := func() *tableedit.Baseline {
		t.Helper()
		reply, err := store.Load(ctx, owner, target)
		if err != nil || reply.Baseline == nil || reply.Baseline.NativeTargetID == "" || reply.Baseline.CandidateMariaDBNumericRebuild {
			t.Fatalf("expected complete original identity and isolated mixed scope: %v", err)
		}
		return reply.Baseline
	}
	review := func(b *tableedit.Baseline) *tableedit.Plan {
		t.Helper()
		reply, err := store.PreviewContext(ctx, owner, b.ID, draft)
		if err != nil || reply.Plan == nil || reply.Plan.Reconstruction == nil ||
			reply.Plan.Reconstruction.Method != mariaDBMixedRebuildMethod || !reply.Plan.Destructive ||
			len(reply.Plan.Conditions) != 1 || !reply.Plan.Conditions[0].MariaDBMixedRebuild ||
			len(reply.Plan.SQL) != 1 || reply.Plan.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+q+" FORCE, ALGORITHM=INPLACE, LOCK=NONE;" {
			t.Fatalf("could not retain one exact mixed rebuild plan: %v", err)
		}
		return reply.Plan
	}
	apply := func(p *tableedit.Plan, execution string) *tableedit.Outcome {
		t.Helper()
		reply, err := store.Apply(ctx, mariaDBRebuildApplyOwner{owner, t}, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: execution})
		if err != nil || reply.Outcome == nil || len(reply.Outcome.Steps) != 1 {
			t.Fatalf("original owner did not retain one mixed rebuild receipt: %v", err)
		}
		return reply.Outcome
	}
	for _, ddl := range []string{
		strings.Replace(create, "ROW_FORMAT=DYNAMIC", "ROW_FORMAT=COMPACT", 1),
		strings.Replace(create, "CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci ", "", 1),
		strings.Replace(create, "KEY kept(amount)", "KEY kept(short_text)", 1),
		strings.Replace(create, "DEFAULT NULL COMMENT 'text'", "DEFAULT 'literal' COMMENT 'text'", 1),
	} {
		recreate(ddl)
		b := load()
		if reply, err := store.PreviewContext(ctx, owner, b.ID, draft); err == nil || reply.Plan != nil {
			t.Fatal("an unsupported row format, inherited encoding, payload index, or default generated reviewed SQL")
		}
	}
	recreate(create)
	b := load()
	legacy := draft
	legacy.MariaDBMixedRebuild = false
	if reply, err := store.PreviewContext(ctx, owner, b.ID, legacy); err == nil || reply.Plan != nil {
		t.Fatal("the markerless numeric path admitted mixed payload")
	}
	combined := draft
	combined.ColumnOrder = []string{"id", "short_text", "long_text", "bytes", "amount"}
	if reply, err := store.PreviewContext(ctx, owner, b.ID, combined); err == nil || reply.Plan != nil {
		t.Fatal("rebuild accepted an independent order request")
	}
	plan := review(b)
	tampered := *plan
	wrongMethod := *plan.Reconstruction
	wrongMethod.Method = mariaDBNumericRebuildMethod
	tampered.Reconstruction = &wrongMethod
	if stopped := owner.StructureApplySteps(ctx, *b, tampered); len(stopped) != 1 || stopped[0].State != "notStarted" {
		t.Fatal("the private mixed scope could be represented as numeric authority")
	}
	owner.structureExecuteOverride = func(execute func() error) error {
		recreate(create)
		return execute()
	}
	stale := apply(plan, tableedit.Token())
	owner.structureExecuteOverride = nil
	if stale.Steps[0].State != "notStarted" || stale.Observed != nil || stale.RefreshError == "" {
		t.Fatal("late same-name replacement inherited rebuild authority")
	}
	current := load()
	if current.Fingerprint != b.Fingerprint || current.NativeTargetID == b.NativeTargetID {
		t.Fatal("the replacement did not recreate the same schema with another physical identity")
	}
	plan = review(current)
	projection := "SELECT id,HEX(short_text),HEX(long_text),HEX(bytes),CAST(amount AS CHAR) FROM " + q + " ORDER BY id"
	rows := dataRun(t, peer, projection).Rows
	dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
	blocked := false
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		result, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET amount=0 WHERE id=1")
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		blocked = errors.As(err, &native) && native.Code == 1205
		return nil
	}
	applied := apply(plan, tableedit.Token())
	owner.structureExecuteOverride = nil
	if applied.State != "applied" || applied.Observed == nil || applied.Observed.NativeTargetID == current.NativeTargetID ||
		applied.Observed.NativeDefinition != current.NativeDefinition || applied.Steps[0].Message != "" || applied.RefreshError != "" || !blocked ||
		!reflect.DeepEqual(rows, dataRun(t, peer, projection).Rows) {
		t.Fatal("mixed rebuild lacked original lock, complete definition or exact retained row proof")
	}
	if last := dataRun(t, owner, "SELECT LAST_INSERT_ID()").Rows; len(last) != 1 || len(last[0]) != 1 || last[0][0] == nil || *last[0][0] != "9007199254740993" {
		t.Fatal("mixed rebuild changed the owner's LAST_INSERT_ID")
	}

	plan = review(load())
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("synthetic native acknowledgement loss")
	}
	execution := tableedit.Token()
	unknown := apply(plan, execution)
	owner.structureExecuteOverride = nil
	status := store.Status().Outcome
	if unknown.State != "outcomeUnknown" || unknown.Steps[0].State != "unknown" || unknown.Observed != nil || unknown.RefreshError == "" ||
		status == nil || status.ExecutionID != execution || status.PlanID != plan.ID || status.State != "outcomeUnknown" {
		t.Fatal("unacknowledged rebuild did not retain the original uncertain receipt")
	}
	if _, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}); err == nil {
		t.Fatal("unknown mixed rebuild retained replay authority")
	}
}
