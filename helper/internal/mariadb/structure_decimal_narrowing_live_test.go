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
)

func TestMariaDBReviewedDecimalNarrowingStoreLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	settings := dataIntegrationSettings(t)
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_decimal_narrow_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, amount DECIMAL(50,20) DEFAULT NULL, payload VARBINARY(8), KEY kept(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC"
	insert := "INSERT INTO " + q + " VALUES (1,9999999999999999999999.99999999999999999900,X'00FF'),(2,-9999999999999999999999.99999999999999999900,X''),(3,NULL,NULL),(4,0.12345678901234567800,X'0020')"
	amounts := "SELECT id,CAST(CAST(amount AS DECIMAL(50,20)) AS CHAR),HEX(payload) FROM " + q + " ORDER BY id"
	reset := func(ddl string) {
		t.Helper()
		dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
		dataRun(t, peer, ddl)
		if ddl == create {
			dataRun(t, peer, insert)
		}
	}
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	var store tableedit.Store
	typ := tableedit.DataType{Kind: "numeric", Precision: 40, Scale: 18}
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, MariaDBDecimalNarrowing: true,
		Changes: []tableedit.ColumnChange{{Name: "amount", Type: &typ}}}
	load := func() *tableedit.Baseline {
		t.Helper()
		reply, err := store.Load(ctx, owner, target)
		if err != nil || reply.Baseline == nil || reply.Baseline.NativeTargetID == "" {
			t.Fatalf("exact native identity was unavailable: %v", err)
		}
		return reply.Baseline
	}
	review := func(b *tableedit.Baseline) *tableedit.Plan {
		t.Helper()
		reply, err := store.PreviewContext(ctx, owner, b.ID, draft)
		if err != nil || reply.Plan == nil || !reply.Plan.IsMariaDBDecimalNarrowing() ||
			len(reply.Plan.SQL) != 1 || len(reply.Plan.ValidationChecks) != 1 || reply.Plan.Conditions[0].NativeTargetID != b.NativeTargetID {
			t.Fatalf("missing isolated native DECIMAL review: %v", err)
		}
		plan := reply.Plan
		expected := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN `amount` decimal(40,18) DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
		expectedCheck := "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM " + q + " WHERE `amount` <= -10000000000000000000000 OR `amount` >= 10000000000000000000000 OR `amount` <> TRUNCATE(`amount`,18);"
		check := plan.ValidationChecks[0]
		if plan.SQL[0] != expected || check.SQL == nil || *check.SQL != expectedCheck || check.ID != mariaDBDecimalNarrowingCheck {
			t.Fatal("preview did not bind the exact native COPY and loss predicate")
		}
		return plan
	}
	invoke := func(p *tableedit.Plan) tableedit.Apply {
		return tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	}
	validate := func(p *tableedit.Plan, count string) {
		t.Helper()
		result, err := store.Validate(ctx, owner, invoke(p))
		if err != nil || result.Validation == nil || len(result.Validation.Checks) != 1 {
			t.Fatalf("reviewed DECIMAL check could not read its exact count: %v", err)
		}
		check := result.Validation.Checks[0]
		if check.InvalidRows == nil || *check.InvalidRows != count || (check.State == "passed") != (count == "0") {
			t.Fatal("reviewed DECIMAL check misclassified representability")
		}
	}
	apply := func(p *tableedit.Plan, step string) *tableedit.Outcome {
		t.Helper()
		reply, err := store.Apply(ctx, mariaDBIntegerNarrowApplyOwner{owner, t}, invoke(p))
		if err != nil || reply.Outcome == nil || len(reply.Outcome.Steps) != 1 || reply.Outcome.Steps[0].State != step {
			t.Fatalf("expected original outcome step %s: %v", step, err)
		}
		if !reflect.DeepEqual(store.Status().Outcome, reply.Outcome) {
			t.Fatal("retained Status changed original execution")
		}
		if _, err := store.Apply(ctx, owner, invoke(p)); err == nil {
			t.Fatal("consumed native plan could be replayed")
		}
		return reply.Outcome
	}
	for _, ddl := range []string{
		strings.Replace(create, "ROW_FORMAT=DYNAMIC", "ROW_FORMAT=COMPACT", 1),
		strings.Replace(create, "kept(payload)", "kept(amount)", 1),
		strings.Replace(create, "KEY kept(payload)", "KEY kept(payload), CHECK (amount IS NULL OR amount >= 0)", 1),
		strings.Replace(create, "DECIMAL(50,20) DEFAULT NULL", "DECIMAL(50,20) UNSIGNED DEFAULT NULL", 1),
		strings.Replace(create, "KEY kept(payload)", "CONSTRAINT keeps_amount CHECK (amount >= 0), KEY kept(payload)", 1),
	} {
		reset(ddl)
		if reply, err := store.PreviewContext(ctx, owner, load().ID, draft); err == nil || reply.Plan != nil {
			t.Fatal("invalid storage, index, signedness or dependency got native execution intent")
		}
	}
	reset(create)
	b := load()
	markerless := draft
	markerless.MariaDBDecimalNarrowing = false
	if reply, err := store.PreviewContext(ctx, owner, b.ID, markerless); err == nil || reply.Plan != nil {
		t.Fatal("old unscoped conversion acquired decimal authority")
	}
	widerIntegral := draft
	shape := tableedit.DataType{Kind: "numeric", Precision: 40, Scale: 4}
	widerIntegral.Changes = []tableedit.ColumnChange{{Name: "amount", Type: &shape}}
	if reply, err := store.PreviewContext(ctx, owner, b.ID, widerIntegral); err == nil || reply.Plan != nil {
		t.Fatal("a conversion widening the integral range was reviewed as narrowing")
	}
	p := review(b)
	validate(p, "0")
	dataRun(t, peer, "INSERT INTO "+q+" VALUES (5,10000000000000000000000.00000000000000000000,X'AA'),(6,1.12345678901234567891,X'BB')")
	invalid := dataRun(t, peer, amounts).Rows
	validate(p, "2")
	refused := apply(p, "notStarted")
	if refused.Observed != nil || !reflect.DeepEqual(invalid, dataRun(t, peer, amounts).Rows) ||
		!strings.Contains(refused.Steps[0].Message, "rounding") || load().NativeTargetID != b.NativeTargetID {
		t.Fatal("late out-of-range or fractional values were not refused before native COPY")
	}

	dataRun(t, peer, "DELETE FROM "+q+" WHERE id IN (5,6)")
	p = review(load())
	dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
	original := dataRun(t, peer, amounts).Rows
	ack := apply(p, "applied")
	if ack.Observed == nil || ack.Observed.NativeTargetID == b.NativeTargetID || ack.RefreshError != "" ||
		!reflect.DeepEqual(original, dataRun(t, peer, amounts).Rows) {
		t.Fatal("native scale change lacked complete exact-value or identity evidence")
	}
	reset(create)
	p = review(load())
	owner.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		return errors.New("fixture withheld native decimal acknowledgement")
	}
	lost := apply(p, "unknown")
	owner.structureExecuteOverride = nil
	if lost.State != "outcomeUnknown" || lost.Observed != nil || lost.RefreshError == "" {
		t.Fatal("unknown original decimal result acquired a known observation")
	}
}
