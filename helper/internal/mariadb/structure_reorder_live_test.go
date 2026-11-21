package mariadb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBNativeReorderReviewedOwnerLive(t *testing.T) {
	verifyMariaDBNativeReorderOwner(t, false)
}

func TestMariaDBNativeReorderANSIQuotesLive(t *testing.T) {
	verifyMariaDBNativeReorderOwner(t, true)
}

func verifyMariaDBNativeReorderOwner(t *testing.T, ansiQuotes bool) {
	t.Helper()
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires the disposable full native metadata fixture")
	}
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open complete native metadata fixture")
	}
	s := opened.(*Session)
	defer s.Close()
	if ansiQuotes {
		dataRun(t, s, "SET SESSION sql_mode=CONCAT(@@SESSION.sql_mode, ',ANSI_QUOTES')")
	}
	observer := dataIntegrationSession(t)
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("dbeer_reviewed_reorder_%d", time.Now().UnixNano())}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + name + " (id INT PRIMARY KEY, a BIGINT UNSIGNED NOT NULL DEFAULT 18446744073709551615, b INT DEFAULT NULL COMMENT 'keep b', c DECIMAL(40,12) NOT NULL DEFAULT 0, secret SMALLINT DEFAULT -7 INVISIBLE, KEY kept(b,a)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC COMMENT='retained table'"
	dataRun(t, observer, create)
	defer dataRun(t, observer, "DROP TABLE "+name)
	insert := "INSERT INTO " + name + " (id,a,b,c,secret) VALUES (1,18446744073709551615,NULL,12345678901234567890.123456789012,-7),(2,9007199254740993,-2147483648,0,NULL),(3,0,2147483647,-1.230000000000,32767)"
	dataRun(t, observer, insert)
	saved := dataRun(t, observer, "SELECT id,a,b,c,secret FROM "+name+" ORDER BY id").Rows
	var store tableedit.Store
	load := func() *tableedit.Baseline {
		t.Helper()
		r, err := store.Load(ctx, s, target)
		if err != nil || r.Baseline == nil {
			t.Fatalf("complete reorder table observation failed: %v", err)
		}
		return r.Baseline
	}
	draft := func(order ...string) tableedit.Draft {
		return tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, Columns: []tableedit.Column{}, ColumnOrder: order}
	}
	preview := func(b *tableedit.Baseline, order ...string) *tableedit.Plan {
		t.Helper()
		r, err := store.PreviewContext(ctx, s, b.ID, draft(order...))
		if err != nil || r.Plan == nil || len(r.Plan.SQL) != 1 || !r.Plan.Destructive || !strings.HasSuffix(r.Plan.SQL[0], mariaDBNumericReorderSuffix) {
			t.Fatalf("one exact FORCE reorder plan was not retained: %v", err)
		}
		return r.Plan
	}
	apply := func(p *tableedit.Plan) (tableedit.Reply, error) {
		return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	before := load()
	if ansiQuotes && !strings.Contains(before.NativeDefinition, `"b" int(11)`) {
		t.Fatal("native ANSI_QUOTES fixture did not expose the double-quoted declaration")
	}
	for _, order := range [][]string{{"secret", "id", "a", "b", "c"}, {"c", "b", "id", "a", "secret"}, {"id", "a", "b", "c", "secret"}} {
		if p, err := store.PreviewContext(ctx, s, before.ID, draft(order...)); err == nil || p.Plan != nil {
			t.Fatal("unsupported or unchanged order generated native SQL")
		}
	}
	p := preview(before, "id", "b", "a", "c", "secret")
	want := mariaDBDDLPrefix + "ALTER TABLE " + name + " MODIFY COLUMN `b` int(11) DEFAULT NULL COMMENT 'keep b' AFTER `id`" + mariaDBNumericReorderSuffix
	if p.SQL[0] != want {
		t.Fatal("preview lost the exact captured numeric slot")
	}
	dataRun(t, observer, "DROP TABLE "+name)
	dataRun(t, observer, create)
	dataRun(t, observer, insert)
	stale, err := apply(p)
	if err != nil || stale.Outcome == nil || stale.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("recreated table accepted the earlier review: %v, %+v", err, stale.Outcome)
	}
	before = load()
	p = preview(before, "id", "b", "a", "c", "secret")
	r, err := apply(p)
	if err != nil || r.Outcome == nil || r.Outcome.State != "applied" || r.Outcome.Steps[0].Message != "" || r.Outcome.Observed == nil {
		t.Fatalf("forced native reorder did not complete every proof: %v, %+v", err, r.Outcome)
	}
	if !tableedit.VerifyColumnOrder(*before, *r.Outcome.Observed, p.Conditions[0].ColumnOrder, false) ||
		!reflect.DeepEqual(saved, dataRun(t, observer, "SELECT id,a,b,c,secret FROM "+name+" ORDER BY id").Rows) {
		t.Fatal("reorder changed retained catalog facts or exact values")
	}
	if _, err := apply(p); err == nil {
		t.Fatal("acknowledged FORCE plan permitted replay")
	}
	p = preview(load(), "b", "id", "a", "c", "secret")
	s.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated loss after native acknowledgement")
	}
	r, err = apply(p)
	if err != nil || r.Outcome == nil || r.Outcome.State != "outcomeUnknown" {
		t.Fatalf("lost native acknowledgement became a definite outcome: %v, %+v", err, r.Outcome)
	}
	if _, err := apply(p); err == nil {
		t.Fatal("uncertain FORCE plan permitted replay")
	}
}

func TestMariaDBNativeReorderRejectsUnprovenDictionaryNames(t *testing.T) {
	var cold Session
	for _, target := range []tableedit.Target{{Schema: "demo@tenant", Table: "digits"}, {Schema: "demo", Table: "with-hyphen"}, {Schema: "demo", Table: "unicode_é"}} {
		if _, err := cold.mariaDBReorderIdentity(tableedit.Baseline{Target: target}); !errors.Is(err, tableedit.ErrUnsupported) {
			t.Fatal("noncanonical dictionary target reached native identity lookup")
		}
	}
}
