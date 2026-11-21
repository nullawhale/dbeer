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

func TestMariaDBIntegerNarrowingNativeCOPYLockLive(t *testing.T) {
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_integer_probe_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (n BIGINT) ENGINE=InnoDB")
	defer dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(-2147483648),(2147483647),(NULL),(2147483648)")
	dataRun(t, owner, "SET SESSION sql_mode='STRICT_ALL_TABLES,NO_ENGINE_SUBSTITUTION'")
	before, err := owner.StructureLoad(ctx, target)
	if err != nil || before.NativeTargetID == "" {
		t.Fatal("native probe did not capture original table identity")
	}
	sql := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN n INT DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
	rejected := owner.Execute(ctx, protocol.Command{Type: "execute", SQL: sql})
	if rejected.Type != "error" || !rejected.Connected || rejected.SQLState != "22003" {
		t.Fatal("native strict COPY did not reject an out-of-range source value")
	}
	dataRun(t, peer, "DELETE FROM "+q+" WHERE n=2147483648")
	response := owner.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if err := owner.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		if err := owner.acquireMariaDBStructureLock(before, false); err != nil {
			return err
		}
		defer owner.releaseMariaDBStructureLock()
		identity, err := owner.readMariaDBTableIdentity(target)
		if err != nil || identity != before.NativeTargetID {
			return errors.New("native strict rejection changed original identity")
		}
		result, err := owner.work.client.Execute(sql)
		if result != nil {
			defer result.Close()
		}
		if err != nil || result == nil || result.Warnings != 0 {
			return errors.New("locked native COPY did not succeed without warnings")
		}
		identity, err = owner.readMariaDBTableIdentity(target)
		if err != nil || identity == before.NativeTargetID {
			return errors.New("locked native COPY did not publish its rebuilt identity")
		}
		for _, statement := range []string{"ALTER TABLE " + q + " NOWAIT ADD COLUMN late INT", "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(31)"} {
			r := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: statement})
			if r.Type != "error" || !r.Connected || r.SQLState != "HY000" {
				return errors.New("peer operation escaped the retained lock during native COPY proof")
			}
		}
		return nil
	})
	if response.Type != "query.result" {
		t.Fatalf("native COPY lock probe failed: %s %s", response.Category, response.Message)
	}
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(31)")
}

type mariaDBIntegerNarrowApplyOwner struct {
	*Session
	t *testing.T
}

func (owner mariaDBIntegerNarrowApplyOwner) StructureLoad(context.Context, tableedit.Target) (tableedit.Baseline, error) {
	owner.t.Error("narrowing attempted a name-only observation after releasing the WRITE lock")
	return tableedit.Baseline{}, tableedit.ErrStale
}

func TestMariaDBIntegerNarrowingStoreLive(t *testing.T) {
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_integer_narrow_%d", time.Now().UnixNano())}
	prefix := QuoteIdentifier(target.Schema) + "."
	q, clone, hold := prefix+QuoteIdentifier(target.Table), prefix+QuoteIdentifier(target.Table+"_copy"), prefix+QuoteIdentifier(target.Table+"_hold")
	dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY, n BIGINT NULL COMMENT 'retain exact comment', b VARBINARY(8), u BIGINT UNSIGNED, d BIGINT DEFAULT 5, k BIGINT, INDEX keep_k(k)) ENGINE=InnoDB COMMENT='retain table comment'")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q+", "+clone+", "+hold)
	dataRun(t, peer, "INSERT INTO "+q+"(id,n,b) VALUES(1,-2147483648,X'FF00'),(2,2147483647,''),(3,NULL,NULL),(4,2147483647,'')")
	dataRun(t, peer, "CREATE TABLE "+clone+" LIKE "+q)
	dataRun(t, peer, "INSERT INTO "+clone+" SELECT * FROM "+q)
	dataRun(t, owner, "SELECT LAST_INSERT_ID(713)")

	rows := func() [][]*string {
		t.Helper()
		return dataRun(t, owner, "SELECT id,CAST(n AS CHAR),HEX(b),CAST(d AS CHAR),LAST_INSERT_ID() FROM "+q+" ORDER BY id").Rows
	}
	wantRows := rows()
	var store tableedit.Store
	intType := tableedit.DataType{Kind: "integer"}
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "n", Type: &intType}}}
	load := func() *tableedit.Baseline {
		t.Helper()
		r, err := store.Load(ctx, owner, target)
		if err != nil || r.Baseline == nil || r.Baseline.NativeTargetID == "" {
			t.Fatalf("could not load unchanged native InnoDB identity: %v", err)
		}
		return r.Baseline
	}
	baseline := load()
	noApproval, older := draft, draft
	noApproval.AllowDestructive, older.AuthoringVersion = false, 2
	for _, proposed := range []tableedit.Draft{
		noApproval,
		older,
		{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "u", Type: &intType}}},
		{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "d", Type: &intType}}},
		{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "k", Type: &intType}}},
		{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "n", Type: &intType}, {Name: "u", Type: &intType}}},
	} {
		if p, err := owner.StructurePrepare(ctx, *baseline, proposed); err == nil || len(p.SQL) != 0 {
			t.Fatal("an unsupported, dependent or unreviewed integer change reached Preview")
		}
	}
	preview := func(b *tableedit.Baseline) *tableedit.Plan {
		t.Helper()
		r, err := store.PreviewContext(ctx, owner, b.ID, draft)
		if err != nil || r.Plan == nil || !r.Plan.Destructive || len(r.Plan.SQL) != 1 || len(r.Plan.Conditions) != 1 || len(r.Plan.ValidationChecks) != 1 {
			t.Fatalf("could not review exact narrowing and range check: %v", err)
		}
		p := r.Plan
		validSQL := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN `n` INT DEFAULT NULL COMMENT 'retain exact comment', ALGORITHM=COPY, LOCK=EXCLUSIVE;"
		check := p.ValidationChecks[0]
		if p.SQL[0] != validSQL || p.Conditions[0].NativeTargetID != b.NativeTargetID || !p.Conditions[0].MariaDBIntegerNarrowing ||
			check.ID != mariaDBIntegerNarrowingCheck || check.SQL == nil || !strings.HasSuffix(*check.SQL, "WHERE CAST(`n` AS DECIMAL(20,0)) NOT BETWEEN -2147483648 AND 2147483647;") {
			t.Fatal("the exact DDL, original identity, or both range bounds were lost")
		}
		return p
	}
	request := func(p *tableedit.Plan) tableedit.Apply {
		return tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	}
	validate := func(p *tableedit.Plan, count, state string) {
		t.Helper()
		r, err := store.Validate(ctx, owner, request(p))
		if err != nil || r.Validation == nil || len(r.Validation.Checks) != 1 {
			t.Fatalf("missing retained exact validation: %v", err)
		}
		check := r.Validation.Checks[0]
		if check.State != state || check.InvalidRows == nil || *check.InvalidRows != count {
			t.Fatalf("wrong exact invalid-row count: %+v", check)
		}
	}
	apply := func(p *tableedit.Plan, step string) *tableedit.Outcome {
		t.Helper()
		r, err := store.Apply(ctx, mariaDBIntegerNarrowApplyOwner{owner, t}, request(p))
		if err != nil || r.Outcome == nil || len(r.Outcome.Steps) != 1 || r.Outcome.Steps[0].State != step {
			t.Fatalf("expected narrowing step %s: %v %+v", step, err, r.Outcome)
		}
		if retained := store.Status().Outcome; !reflect.DeepEqual(retained, r.Outcome) {
			t.Fatal("the original owner lost the narrowing receipt")
		}
		if _, err := store.Apply(ctx, owner, request(p)); err == nil {
			t.Fatal("the consumed narrowing plan replayed")
		}
		return r.Outcome
	}

	p := preview(baseline)
	validate(p, "0", "passed")
	owner.structureExecuteOverride = func(execute func() error) error {
		dataRun(t, peer, "INSERT INTO "+q+"(id,n) VALUES(5,-2147483649),(6,2147483648),(7,-9223372036854775808),(8,9223372036854775807)")
		return execute()
	}
	stopped := apply(p, "notStarted")
	owner.structureExecuteOverride = nil
	if stopped.Observed != nil || stopped.RefreshError == "" || !strings.Contains(stopped.Steps[0].Message, "signed INT range") {
		t.Fatal("a late unrepresentable value did not stop DDL before dispatch")
	}
	afterStop := load()
	if afterStop.NativeTargetID != baseline.NativeTargetID || afterStop.Columns[1].NativeType != "bigint(20)" {
		t.Fatal("the failed range proof mutated the original table")
	}
	validate(preview(afterStop), "4", "failed")
	dataRun(t, peer, "DELETE FROM "+q+" WHERE id >= 5")

	baseline = load()
	p = preview(baseline)
	owner.structureExecuteOverride = func(execute func() error) error {
		dataRun(t, peer, "RENAME TABLE "+q+" TO "+hold+", "+clone+" TO "+q+", "+hold+" TO "+clone)
		return execute()
	}
	apply(p, "notStarted")
	owner.structureExecuteOverride = nil
	current := load()
	if current.NativeTargetID == baseline.NativeTargetID || current.Fingerprint != baseline.Fingerprint || current.Columns[1].NativeType != "bigint(20)" {
		t.Fatal("the replacement was not an identical native shape with a different physical identity")
	}

	p = preview(current)
	validate(p, "0", "passed")
	out := apply(p, "applied")
	observed := out.Observed
	if out.State != "applied" || out.RefreshError != "" || out.Steps[0].Message != "" || observed == nil ||
		observed.NativeTargetID == current.NativeTargetID || observed.Columns[1].NativeType != "int(11)" ||
		!strings.Contains(observed.NativeDefinition, "DEFAULT NULL COMMENT 'retain exact comment'") || !reflect.DeepEqual(rows(), wantRows) {
		t.Fatalf("exact narrowed native transition or retained rows were not verified: %+v", out.Steps)
	}
}
