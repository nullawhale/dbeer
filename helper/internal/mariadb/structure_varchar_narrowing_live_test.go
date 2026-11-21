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

func TestMariaDBReviewedVarcharNarrowingStoreLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_narrow_store_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, label VARCHAR(63) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, payload VARBINARY(8), KEY keep_bytes(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='retained'"
	insert := "INSERT INTO " + q + " VALUES (1,REPEAT(_utf8mb4 0xF09F8C8D,32),X'00FF'),(2,NULL,NULL),(3,'',X''),(4,_utf8mb4 0x65CC810020,X'20'),(5,'',X'')"
	recreate := func(ddl string) {
		t.Helper()
		dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
		dataRun(t, peer, ddl)
		dataRun(t, peer, insert)
	}
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	var store tableedit.Store
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, MariaDBVarcharNarrowing: true,
		Changes: []tableedit.ColumnChange{{Name: "label", Type: &tableedit.DataType{Kind: "varchar", Length: 32}}}}
	load := func() *tableedit.Baseline {
		t.Helper()
		reply, err := store.Load(ctx, owner, target)
		if err != nil || reply.Baseline == nil || reply.Baseline.NativeTargetID == "" {
			t.Fatalf("native VARCHAR baseline lacks a stable original identity: %v", err)
		}
		return reply.Baseline
	}
	preview := func(b *tableedit.Baseline) *tableedit.Plan {
		t.Helper()
		reply, err := store.PreviewContext(ctx, owner, b.ID, draft)
		if err != nil || reply.Plan == nil || len(reply.Plan.SQL) != 1 || !reply.Plan.Destructive ||
			!reply.Plan.IsMariaDBVarcharNarrowing() || reply.Plan.Conditions[0].NativeTargetID != b.NativeTargetID ||
			len(reply.Plan.ValidationChecks) != 1 {
			t.Fatalf("missing one isolated VARCHAR shrink plan and length check: %v", err)
		}
		p := reply.Plan
		exact := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN `label` varchar(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
		check := p.ValidationChecks[0]
		wantCheck := "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM " + q + " WHERE CHAR_LENGTH(`label`) > 32;"
		if p.SQL[0] != exact || check.SQL == nil || *check.SQL != wantCheck || check.ID != mariaDBVarcharNarrowingCheck {
			t.Fatal("the exact declaration and bounded read-only character length count were not retained")
		}
		return p
	}
	invocation := func(p *tableedit.Plan) tableedit.Apply {
		return tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	}
	validate := func(p *tableedit.Plan, count, state string) {
		t.Helper()
		reply, err := store.Validate(ctx, owner, invocation(p))
		if err != nil || reply.Validation == nil || len(reply.Validation.Checks) != 1 {
			t.Fatalf("exact separately requested validation missing: %v", err)
		}
		check := reply.Validation.Checks[0]
		if check.State != state || check.InvalidRows == nil || *check.InvalidRows != count {
			t.Fatal("native character length count disagreed with exact source values")
		}
	}
	apply := func(p *tableedit.Plan, step string) *tableedit.Outcome {
		t.Helper()
		request := invocation(p)
		reply, err := store.Apply(ctx, mariaDBIntegerNarrowApplyOwner{owner, t}, request)
		if err != nil || reply.Outcome == nil || len(reply.Outcome.Steps) != 1 || reply.Outcome.Steps[0].State != step {
			t.Fatalf("expected one original %s narrowing receipt: %v", step, err)
		}
		if retained := store.Status().Outcome; retained == nil || retained.PlanID != p.ID || retained.ExecutionID != request.ExecutionID ||
			!reflect.DeepEqual(retained, reply.Outcome) {
			t.Fatal("status lost the original owner receipt")
		}
		if _, err := store.Apply(ctx, owner, invocation(p)); err == nil {
			t.Fatal("consumed shrink authority replayed")
		}
		return reply.Outcome
	}
	for _, ddl := range []string{
		strings.Replace(create, "ROW_FORMAT=DYNAMIC", "ROW_FORMAT=COMPACT", 1),
		strings.Replace(create, "utf8mb4_bin", "utf8mb4_unicode_ci", 1),
		strings.Replace(create, "keep_bytes(payload)", "keep_bytes(label)", 1),
		strings.Replace(create, "VARCHAR(63)", "VARCHAR(64)", 1),
	} {
		recreate(ddl)
		if reply, err := store.PreviewContext(ctx, owner, load().ID, draft); err == nil || reply.Plan != nil {
			t.Fatal("unreviewed format, collation, dependency or byte class was admitted")
		}
	}
	recreate(create)
	b := load()
	legacy := draft
	legacy.MariaDBVarcharNarrowing = false
	if reply, err := store.PreviewContext(ctx, owner, b.ID, legacy); err == nil || reply.Plan != nil {
		t.Fatal("the old V4 route inherited the new narrowing scope")
	}
	p := preview(b)
	validate(p, "0", "passed")
	owner.structureExecuteOverride = func(execute func() error) error {
		dataRun(t, peer, "INSERT INTO "+q+" VALUES (6,REPEAT(' ',33),NULL),(7,REPEAT(_utf8mb4 0xF09F8C8D,33),NULL)")
		return execute()
	}
	stopped := apply(p, "notStarted")
	owner.structureExecuteOverride = nil
	if stopped.Observed != nil || stopped.RefreshError == "" || !strings.Contains(stopped.Steps[0].Message, "character length") {
		t.Fatal("a late over-length value was not stopped before COPY")
	}
	afterStop := load()
	if afterStop.NativeTargetID != b.NativeTargetID || afterStop.Fingerprint != b.Fingerprint {
		t.Fatal("validation changed the original native dictionary or definition")
	}
	validate(preview(afterStop), "2", "failed")

	recreate(create)
	b = load()
	p = preview(b)
	owner.structureExecuteOverride = func(execute func() error) error {
		recreate(create)
		return execute()
	}
	stale := apply(p, "notStarted")
	owner.structureExecuteOverride = nil
	old := load()
	if stale.Observed != nil || old.NativeTargetID == b.NativeTargetID || old.Fingerprint != b.Fingerprint {
		t.Fatal("late same-name replacement inherited or exposed a different physical source")
	}

	p = preview(old)
	exact := "SELECT id,HEX(label),HEX(payload) FROM " + q + " ORDER BY id"
	rows := dataRun(t, peer, exact).Rows
	dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
	blockedWrite := false
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		blocked, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET label='blocked' WHERE id=1")
		if blocked != nil {
			blocked.Close()
		}
		var native *wire.MyError
		blockedWrite = errors.As(err, &native) && native.Code == 1205
		return nil
	}
	applied := apply(p, "applied")
	owner.structureExecuteOverride = nil
	if applied.State != "applied" || applied.Observed == nil || applied.Observed.NativeTargetID == old.NativeTargetID ||
		applied.Observed.NativeDefinition != strings.Replace(old.NativeDefinition, "varchar(63)", "varchar(32)", 1) ||
		applied.Steps[0].Message != "" || applied.RefreshError != "" || !blockedWrite ||
		!reflect.DeepEqual(rows, dataRun(t, peer, exact).Rows) {
		t.Fatal("native COPY lacked new identity, exact definition, value or owner lock proof")
	}

	recreate(create)
	p = preview(load())
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("synthetic native acknowledgement loss")
	}
	unknown := apply(p, "unknown")
	owner.structureExecuteOverride = nil
	if unknown.State != "outcomeUnknown" || unknown.Observed != nil || unknown.RefreshError == "" {
		t.Fatal("uncertain COPY received an automatic name-based observation or a known acknowledgement")
	}
}
