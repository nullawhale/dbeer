package mariadb

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func mariaDBVirtualDraft(name, expression string) tableedit.Draft {
	return tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{
		{Name: name, Generated: &tableedit.Generation{Storage: "virtual", Expression: expression}},
	}}
}

func TestMariaDBVirtualExpressionNativeLive(t *testing.T) {
	s := schemaNativeAdmin(t)
	observer := dataIntegrationSession(t)
	ctx := context.Background()
	settings := dataIntegrationSettings(t)
	name := "virtual_review_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	q := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name)
	target := tableedit.Target{Schema: settings.Database, Table: name}
	create := "CREATE TABLE " + q + " (n INT, g BIGINT GENERATED ALWAYS AS (n+1) VIRTUAL, payload VARBINARY(8)) ENGINE=InnoDB"
	insert := "INSERT INTO " + q + " (n,payload) VALUES(4,X'00FF'),(4,X'00FF'),(NULL,X''),(NULL,NULL)"
	dataRun(t, s, create)
	defer dataRun(t, observer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, observer, insert)
	projection := "SELECT n, HEX(payload) FROM " + q + " ORDER BY n, HEX(payload)"
	originalRows := dataRun(t, observer, projection).Rows

	var store tableedit.Store
	preview := func(expression string) *tableedit.Plan {
		t.Helper()
		loaded, err := store.Load(ctx, s, target)
		if err != nil || loaded.Baseline == nil {
			t.Fatalf("cannot load scoped native target: %v", err)
		}
		prepared, err := store.PreviewContext(ctx, s, loaded.Baseline.ID, mariaDBVirtualDraft("g", expression))
		if err != nil || prepared.Plan == nil || len(prepared.Plan.SQL) != 1 || !prepared.Plan.Destructive {
			t.Fatalf("cannot review existing VIRTUAL expression: %v", err)
		}
		exact := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN `g` BIGINT(20) GENERATED ALWAYS AS ((" + expression + ")) VIRTUAL" + mariaDBVirtualExpressionSuffix
		if prepared.Plan.SQL[0] != exact {
			t.Fatalf("native Preview did not retain the exact paired declaration: %q", prepared.Plan.SQL[0])
		}
		if loaded.Baseline.Columns[1].CandidateMariaDBVirtualExpression == nil || loaded.Baseline.Columns[0].CandidateMariaDBVirtualExpression != nil {
			t.Fatal("load did not offer the scoped edit only on the reviewed VIRTUAL column")
		}
		return prepared.Plan
	}
	apply := func(p *tableedit.Plan) (tableedit.Reply, error) {
		t.Helper()
		return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	if b, err := s.StructureLoad(ctx, target); err != nil {
		t.Fatal(err)
	} else {
		for _, expression := range []string{"`g`+1", "`n`+RAND()", "`n` + 1", "`payload`"} {
			if p, err := s.StructurePrepare(ctx, b, mariaDBVirtualDraft("g", expression)); err == nil || len(p.SQL) != 0 {
				t.Fatalf("unsupported or unchanged expression reached native Preview: %q", expression)
			}
		}
	}
	p := preview("`n`+2")
	dataRun(t, observer, "DROP TABLE "+q)
	dataRun(t, observer, create)
	dataRun(t, observer, insert)
	r, err := apply(p)
	if err != nil || r.Outcome == nil || r.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("a same-name native replacement did not stop expression change: %v", err)
	}

	p = preview("9223372036854775808")
	r, err = apply(p)
	if err != nil || r.Outcome == nil || r.Outcome.Steps[0].State != "notStarted" || !strings.Contains(r.Outcome.Steps[0].Message, "fit") {
		t.Fatalf("out-of-range expression did not stop before execution: %v %+v", err, r.Outcome)
	}
	if v := dataRun(t, observer, "SELECT g FROM "+q+" WHERE n=4").Rows; len(v) != 2 || *v[0][0] != "5" {
		t.Fatal("rejected expression changed native values")
	}

	// This native metadata dependency appears after the usual pre-dispatch refresh.
	p = preview("`n`+2")
	s.structureExecuteOverride = func(execute func() error) error {
		dataRun(t, observer, "CREATE INDEX late_key ON "+q+" (g)")
		return execute()
	}
	r, err = apply(p)
	s.structureExecuteOverride = nil
	if err != nil || r.Outcome == nil || r.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("a new index did not invalidate the locked proof: %v %+v", err, r.Outcome)
	}
	dataRun(t, observer, "DROP INDEX late_key ON "+q)

	identity := "SELECT TABLE_ID FROM information_schema.INNODB_SYS_TABLES WHERE BINARY NAME=BINARY '" + settings.Database + "/" + name + "'"
	beforeIdentity := dataRun(t, s, identity).Rows
	if len(beforeIdentity) != 1 || beforeIdentity[0][0] == nil {
		t.Fatal("cannot observe the original native InnoDB dictionary identity")
	}
	p = preview("`n` * 3")
	s.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		// The exclusive wrapper must still exclude another writer after SQL OK.
		write := observer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET n=9 WHERE n=4"})
		if write.Type != "error" || !write.Connected {
			t.Fatal("the native ALTER released the owning write lock before preservation verification")
		}
		return nil
	}
	r, err = apply(p)
	s.structureExecuteOverride = nil
	if err != nil || r.Outcome == nil || r.Outcome.State != "applied" || r.Outcome.Steps[0].Message != "" {
		t.Fatalf("native expression change was not acknowledged and proven: %v %+v", err, r.Outcome)
	}
	if r.Outcome.Observed == nil || !reflect.DeepEqual(beforeIdentity, dataRun(t, s, identity).Rows) {
		t.Fatal("the explicit INSTANT change lost its observation or rebuilt the native table")
	}
	observed, ok := tableedit.FindColumn(*r.Outcome.Observed, "g")
	if !ok || observed.Generated.Value == nil || observed.Generated.Value.Kind != "virtual" || observed.Type.Value.Ref.Name != "bigint" {
		t.Fatal("acknowledged expression change lost the native type or VIRTUAL storage")
	}
	if rows := dataRun(t, observer, projection).Rows; !reflect.DeepEqual(originalRows, rows) {
		t.Fatal("unselected stored values or duplicate/missing rows changed")
	}
	if values := dataRun(t, observer, "SELECT g FROM "+q+" WHERE n=4").Rows; len(values) != 2 || *values[0][0] != "12" || *values[1][0] != "12" {
		t.Fatal("selected VIRTUAL projection did not use the exact reviewed expression")
	}

	p = preview("`n`+4")
	s.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated native acknowledgement loss")
	}
	r, err = apply(p)
	s.structureExecuteOverride = nil
	if err != nil || r.Outcome == nil || r.Outcome.State != "outcomeUnknown" || r.Outcome.Steps[0].State != "unknown" {
		t.Fatalf("lost acknowledgement was represented as a definite outcome: %v %+v", err, r.Outcome)
	}
	if retained := store.Status().Outcome; retained == nil || retained.ExecutionID != r.Outcome.ExecutionID || retained.Steps[0].State != "unknown" {
		t.Fatal("the original owner lost the retained uncertainty")
	}
	if _, err := apply(p); err == nil {
		t.Fatal("the uncertain ALTER retained replay authority")
	}
	if values := dataRun(t, observer, "SELECT g FROM "+q+" WHERE n=4").Rows; len(values) != 2 || *values[0][0] != "8" ||
		!reflect.DeepEqual(originalRows, dataRun(t, observer, projection).Rows) {
		t.Fatal("reconciliation did not retain the actual reviewed expression and exact original rows")
	}
}

func TestMariaDBVirtualExpressionNativeRejectionLive(t *testing.T) {
	admin := schemaNativeAdmin(t)
	settings := dataIntegrationSettings(t)
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	settings.User, settings.Password = "virtual_denied_"+stamp, "test_fixture_"+stamp
	account := "'" + settings.User + "'@'%'"
	dataRun(t, admin, "CREATE USER "+account+" IDENTIFIED BY '"+settings.Password+"'")
	defer dataRun(t, admin, "DROP USER IF EXISTS "+account)
	dataRun(t, admin, "GRANT ALL PRIVILEGES ON *.* TO "+account)
	dataRun(t, admin, "REVOKE ALTER ON *.* FROM "+account)
	name := "virtual_denied_table_" + stamp
	q := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name)
	dataRun(t, admin, "CREATE TABLE "+q+" (n INT, g INT GENERATED ALWAYS AS (n+1) VIRTUAL) ENGINE=InnoDB")
	defer dataRun(t, admin, "DROP TABLE IF EXISTS "+q)
	dataRun(t, admin, "INSERT INTO "+q+" (n) VALUES (4)")
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open native SQL rejection fixture")
	}
	owner := opened.(*Session)
	defer owner.Close()
	var store tableedit.Store
	loaded, err := store.Load(ctx, owner, tableedit.Target{Schema: settings.Database, Table: name})
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, mariaDBVirtualDraft("g", "`n`+2"))
	if err != nil || p.Plan == nil {
		t.Fatalf("could not preview for the native authorization fixture: %v", err)
	}
	out, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.Plan.ID, Digest: p.Plan.Digest, ExecutionID: tableedit.Token()})
	if err != nil || out.Outcome == nil || out.Outcome.State != "failed" || out.Outcome.Steps[0].State != "failed" {
		t.Fatalf("native ALTER rejection did not remain definitively failed: %v %+v", err, out.Outcome)
	}
	if v := dataRun(t, admin, "SELECT g FROM "+q).Rows; len(v) != 1 || *v[0][0] != "5" {
		t.Fatal("rejected native ALTER changed generated values")
	}
	dataRun(t, admin, "ALTER TABLE "+q+" MODIFY COLUMN `g` INT GENERATED ALWAYS AS (n+1) VIRTUAL COMMENT 'retained comment'")
	loaded, err = store.Load(ctx, owner, tableedit.Target{Schema: settings.Database, Table: name})
	if err != nil || loaded.Baseline.Columns[1].CandidateMariaDBVirtualExpression != nil {
		t.Fatalf("commented VIRTUAL column was offered by the paired scope: %v", err)
	}
	if _, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, mariaDBVirtualDraft("g", "`n`+2")); err == nil {
		t.Fatal("commented VIRTUAL column admitted a paired review")
	}
}
