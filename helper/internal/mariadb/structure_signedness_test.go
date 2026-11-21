package mariadb

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBSignednessMaintainsExactNativeSlot(t *testing.T) {
	b := mariaDBPartialStructureBaseline(t)
	b.NativeDefinition = "CREATE TABLE `t` (`n` int(7) DEFAULT NULL COMMENT 'UNSIGNED') ENGINE=InnoDB"
	unsigned := true
	condition := tableedit.Condition{Operation: tableedit.Operation{Kind: "changeColumn", Change: &tableedit.ColumnChange{Name: "n", Unsigned: &unsigned}}}
	after := b
	after.NativeDefinition = strings.Replace(b.NativeDefinition, "int(7)", "int(7) unsigned", 1)
	if !mariaDBNativeStructurePreserved(b, after, condition) {
		t.Fatal("the independent native UNSIGNED slot could not be verified")
	}
	for _, drift := range []string{"bigint(7) unsigned DEFAULT NULL COMMENT 'UNSIGNED'", "int(8) unsigned DEFAULT NULL COMMENT 'UNSIGNED'", "int(7) unsigned DEFAULT NULL COMMENT 'changed'", "int(7) unsigned zerofill DEFAULT NULL COMMENT 'UNSIGNED'", "int(7) unsigned NOT NULL COMMENT 'UNSIGNED'"} {
		after.NativeDefinition = "CREATE TABLE `t` (`n` " + drift + ") ENGINE=InnoDB"
		if mariaDBNativeStructurePreserved(b, after, condition) {
			t.Fatal("a conversion also changed untouched native metadata")
		}
	}
}

func TestMariaDBSignednessStoreLive(t *testing.T) {
	s, other := schemaNativeAdmin(t), schemaNativeAdmin(t)
	ctx := context.Background()
	for _, pair := range []struct {
		kind, width, max, overflow, unsignedMax string
	}{{"INT", "7", "2147483647", "2147483648", "4294967295"}, {"BIGINT", "20", "9223372036854775807", "9223372036854775808", "18446744073709551615"}} {
		t.Run(pair.kind, func(t *testing.T) {
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_signedness_%d", time.Now().UnixNano())}
			q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			view := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table+"_view")
			columnType := pair.kind + "(" + pair.width + ")"
			dataRun(t, s, "CREATE TABLE "+q+" (id INT PRIMARY KEY, `n` "+columnType+" NULL COMMENT 'exact retained comment', amount DECIMAL(65,38), bytes VARBINARY(10), INDEX amount_key(amount)) ENGINE=InnoDB COMMENT='retained table'")
			defer dataRun(t, other, "DROP TABLE "+q)
			defer dataRun(t, other, "DROP VIEW IF EXISTS "+view)
			dataRun(t, s, "INSERT INTO "+q+" VALUES(1,0,0.12345678901234567890123456789012345678,X'00FF'),(2,"+pair.max+",NULL,''),(3,NULL,NULL,NULL),(4,0,0.12345678901234567890123456789012345678,X'00FF')")
			dataRun(t, s, "SELECT LAST_INSERT_ID(713)")
			rows := func() [][]*string {
				return dataRun(t, s, "SELECT id,CAST(n AS CHAR),CAST(amount AS CHAR),HEX(bytes),LAST_INSERT_ID() FROM "+q+" ORDER BY id").Rows
			}
			baselineRows := rows()
			var store tableedit.Store
			load := func() *tableedit.Baseline {
				t.Helper()
				loaded, err := store.Load(ctx, s, target)
				if err != nil || loaded.Baseline == nil || !loaded.Baseline.DependencyProof {
					t.Fatalf("signedness fixture requires complete metadata: %v", err)
				}
				return loaded.Baseline
			}
			preview := func(unsigned bool) *tableedit.Plan {
				t.Helper()
				b := load()
				draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "n", Unsigned: &unsigned}}}
				p, err := store.PreviewContext(ctx, s, b.ID, draft)
				if err != nil || p.Plan == nil || !p.Plan.Destructive || len(p.Plan.SQL) != 1 || len(p.Plan.ValidationChecks) != 1 || p.Plan.ValidationChecks[0].SQL == nil {
					t.Fatalf("signedness preview did not retain one reviewed conversion and range check: %v", err)
				}
				return p.Plan
			}
			request := func(p *tableedit.Plan) tableedit.Apply {
				return tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
			}
			validate := func(p *tableedit.Plan, want, state string) {
				t.Helper()
				r, err := store.Validate(ctx, s, request(p))
				if err != nil || r.Validation == nil || len(r.Validation.Checks) != 1 || r.Validation.Checks[0].State != state || r.Validation.Checks[0].InvalidRows == nil || *r.Validation.Checks[0].InvalidRows != want {
					t.Fatalf("read-only validation did not report the exact row count: %v %+v", err, r.Validation)
				}
			}
			apply := func(p *tableedit.Plan, state string) *tableedit.Outcome {
				t.Helper()
				r, err := store.Apply(ctx, s, request(p))
				if err != nil || r.Outcome == nil || len(r.Outcome.Steps) != 1 || r.Outcome.Steps[0].State != state {
					t.Fatalf("signedness Apply did not report %s: %v %+v", state, err, r.Outcome)
				}
				return r.Outcome
			}
			p := preview(true)
			if !strings.Contains(p.SQL[0], "MODIFY COLUMN `n` "+strings.ToLower(columnType)+" UNSIGNED DEFAULT NULL COMMENT 'exact retained comment', ALGORITHM=COPY, LOCK=EXCLUSIVE;") {
				t.Fatalf("preview did not preserve the complete native column definition: %s", p.SQL[0])
			}
			validate(p, "0", "passed")
			s.structureExecuteOverride = func(execute func() error) error {
				dataRun(t, other, "INSERT INTO "+q+" VALUES(5,-1,NULL,NULL)")
				return execute()
			}
			stopped := apply(p, "notStarted")
			s.structureExecuteOverride = nil
			if !strings.Contains(stopped.Steps[0].Message, "target signedness range") || strings.Contains(load().Columns[1].NativeType, "unsigned") {
				t.Fatal("a negative value inserted after validation reached native DDL")
			}
			p = preview(true)
			validate(p, "1", "failed")
			dataRun(t, other, "DELETE FROM "+q+" WHERE id=5")
			p = preview(true)
			s.structureExecuteOverride = func(execute func() error) error {
				if err := execute(); err != nil {
					return err
				}
				for _, statement := range []string{"ALTER TABLE " + q + " NOWAIT ADD COLUMN late INT", "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(5,0,NULL,NULL)", "SET STATEMENT lock_wait_timeout=1 FOR CREATE VIEW " + view + " AS SELECT n FROM " + q} {
					r := other.Execute(ctx, protocol.Command{Type: "execute", SQL: statement})
					if r.Type != "error" || !r.Connected || r.SQLState != "HY000" {
						t.Errorf("independent operation escaped the lock after native COPY: %s %s", r.Type, r.SQLState)
					}
				}
				return nil
			}
			out := apply(p, "applied")
			s.structureExecuteOverride = nil
			if out.State != "applied" || out.Steps[0].Message != "" || out.Observed == nil || !strings.Contains(out.Observed.Columns[1].NativeType, "unsigned") || !reflect.DeepEqual(baselineRows, rows()) {
				t.Fatalf("native COPY did not verify signed-to-unsigned data and metadata: %+v", out.Steps)
			}
			dataRun(t, other, "INSERT INTO "+q+" VALUES(5,"+pair.overflow+",NULL,NULL),(6,"+pair.unsignedMax+",NULL,NULL)")
			p = preview(false)
			validate(p, "2", "failed")
			stopped = apply(p, "notStarted")
			if !strings.Contains(stopped.Steps[0].Message, "target signedness range") || !strings.Contains(load().Columns[1].NativeType, "unsigned") {
				t.Fatal("unsigned values beyond the particular signed width reached native DDL")
			}
			dataRun(t, other, "DELETE FROM "+q+" WHERE id IN(5,6)")
			p = preview(false)
			validate(p, "0", "passed")
			out = apply(p, "applied")
			if out.State != "applied" || out.Steps[0].Message != "" || out.Observed == nil || strings.Contains(out.Observed.Columns[1].NativeType, "unsigned") || !reflect.DeepEqual(baselineRows, rows()) {
				t.Fatalf("native COPY did not verify unsigned-to-signed data and metadata: %+v", out.Steps)
			}
			if _, err := store.Apply(ctx, s, request(p)); err == nil {
				t.Fatal("a consumed signedness preview replayed")
			}
		})
	}
}
