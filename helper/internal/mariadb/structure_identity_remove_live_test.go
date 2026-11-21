package mariadb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBNativeAutoIncrementRemovalRequiresBothNativeSlotsAbsent(t *testing.T) {
	before := tableedit.Baseline{
		Target:           tableedit.Target{Schema: "demo", Table: "id_values"},
		NativeDefinition: "CREATE TABLE " + QuoteIdentifier("id_values") + " (" + QuoteIdentifier("id") + " bigint(20) NOT NULL AUTO_INCREMENT) ENGINE=InnoDB AUTO_INCREMENT=99",
	}
	c := tableedit.Condition{Operation: tableedit.Operation{Kind: "changeColumn", Change: &tableedit.ColumnChange{Name: "id", Identity: &tableedit.Identity{Kind: "none"}}}}
	for _, unremoved := range []string{"", "column", "table"} {
		after := before
		if unremoved != "column" {
			after.NativeDefinition = strings.Replace(after.NativeDefinition, "NULL AUTO_INCREMENT", "NULL", 1)
		}
		if unremoved != "table" {
			after.NativeDefinition = strings.TrimSuffix(after.NativeDefinition, " AUTO_INCREMENT=99")
		}
		if mariaDBNativeStructurePreserved(before, after, c) != (unremoved == "") {
			t.Fatal("the native column and table-level identity slots must both disappear")
		}
	}
}

type mariaDBIdentityRemovalObservedOwner struct {
	*Session
	onPhase func(string)
}

func (s mariaDBIdentityRemovalObservedOwner) StructureApplySteps(ctx context.Context, b tableedit.Baseline, p tableedit.Plan) []tableedit.Execution {
	return s.applyMariaDBStructureSteps(ctx, b, p, func(_ int, phase string) { s.onPhase(phase) })
}

func TestMariaDBNativeAutoIncrementRemovalReviewedOwnerLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires a disposable admin fixture")
	}
	ctx := context.Background()
	observer := dataIntegrationSession(t)
	for _, tc := range []struct {
		typ, width, large, next string
		ansi                    bool
	}{
		{"BIGINT", "bigint(20)", "9007199254740993", "9007199254741017", false},
		{"INT", "int(11)", "2147483611", "2147483623", true},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			opened, err := Open(ctx, settings)
			if err != nil {
				t.Fatal("cannot open disposable admin fixture")
			}
			s := opened.(*Session)
			defer s.Close()
			dataRun(t, s, "SET SESSION sql_mode=CONCAT(@@SESSION.sql_mode, ',NO_AUTO_VALUE_ON_ZERO')")
			if tc.ansi {
				dataRun(t, s, "SET SESSION sql_mode=CONCAT(@@SESSION.sql_mode, ',ANSI_QUOTES')")
			}
			target := tableedit.Target{Schema: settings.Database, Table: "dbeer_auto_remove_review_" + tc.typ}
			name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			create := "CREATE TABLE " + name + " (id " + tc.typ + " NOT NULL AUTO_INCREMENT COMMENT 'keep AUTO_INCREMENT literally', amount DECIMAL(40,12) DEFAULT NULL, payload VARBINARY(8) INVISIBLE, PRIMARY KEY(id), KEY retained(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC AUTO_INCREMENT=" + tc.next + " COMMENT='retain table'"
			insert := "INSERT INTO " + name + " (id,amount,payload) VALUES (-5,1.012345678901,X'6300'),(0,NULL,NULL),(" + tc.large + ",-12345678901234567890.123456789012,X'')"
			dataRun(t, s, create)
			defer dataRun(t, observer, "DROP TABLE "+name)
			dataRun(t, s, insert)
			dataRun(t, s, "SELECT LAST_INSERT_ID(9007199254741097)")
			lastID := dataRun(t, s, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows
			selectRows := "SELECT id,amount,payload FROM " + name + " ORDER BY id"
			saved := dataRun(t, observer, selectRows).Rows
			var store tableedit.Store
			load := func() *tableedit.Baseline {
				t.Helper()
				r, err := store.Load(ctx, s, target)
				if err != nil || r.Baseline == nil {
					t.Fatalf("cannot load the native review fixture: %v", err)
				}
				return r.Baseline
			}
			draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: &tableedit.Identity{Kind: "none"}}}}
			preview := func(b *tableedit.Baseline) *tableedit.Plan {
				t.Helper()
				r, err := store.PreviewContext(ctx, s, b.ID, draft)
				if err != nil || r.Plan == nil {
					t.Fatalf("native removal was not prepared: %v", err)
				}
				p := r.Plan
				want := mariaDBDDLPrefix + "ALTER TABLE " + name + " MODIFY COLUMN " + QuoteIdentifier("id") + " " + tc.width + " NOT NULL COMMENT 'keep AUTO_INCREMENT literally'" + mariaDBIdentityRemovalSuffix
				if !p.Destructive || len(p.SQL) != 1 || p.SQL[0] != want || len(p.Consequences) != 1 ||
					p.Consequences[0].Kind != "valueGeneration" || !strings.Contains(p.Consequences[0].Message, "Future inserts must supply an ID") {
					t.Fatal("review lost the exact native declaration, algorithm or allocation consequence")
				}
				return p
			}
			apply := func(p *tableedit.Plan) (tableedit.Reply, error) {
				return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
			}
			before := load()
			for _, bad := range []tableedit.Draft{
				{AuthoringVersion: 4, Changes: draft.Changes},
				{AuthoringVersion: 2, AllowDestructive: true, Changes: draft.Changes},
				{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "amount", Identity: draft.Changes[0].Identity}}},
				{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: &tableedit.Identity{Kind: "autoIncrement"}}}},
				{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: draft.Changes[0].Identity, Default: &tableedit.Default{Kind: "none"}}}},
			} {
				if reply, err := store.PreviewContext(ctx, s, before.ID, bad); err == nil || reply.Plan != nil {
					t.Fatal("out-of-scope draft generated SQL")
				}
			}
			p := preview(before)
			if !reflect.DeepEqual(lastID, dataRun(t, s, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows) ||
				!reflect.DeepEqual(saved, dataRun(t, observer, selectRows).Rows) {
				t.Fatal("preview changed data or the owner's LAST_INSERT_ID")
			}
			dataRun(t, s, "DROP TABLE "+name)
			dataRun(t, s, create)
			dataRun(t, s, insert)
			stale, err := apply(p)
			if err != nil || stale.Outcome == nil || stale.Outcome.Steps[0].State != "notStarted" {
				t.Fatalf("same-name table recreation accepted the old removal proof: %v, %+v", err, stale.Outcome)
			}
			before = load()
			dataRun(t, s, "DROP TABLE "+name)
			dataRun(t, s, create)
			dataRun(t, s, insert)
			if p, err := store.PreviewContext(ctx, s, before.ID, draft); err == nil || p.Plan != nil {
				t.Fatal("a same-name replacement after Load accepted the old baseline during Preview")
			}
			p = preview(load())
			s.structureExecuteOverride = func(execute func() error) error {
				return &adapter.ConnectionError{Category: "validation", Message: "simulated failure before native dispatch"}
			}
			blocked, err := apply(p)
			if err != nil || blocked.Outcome == nil || blocked.Outcome.Steps[0].State != "notStarted" {
				t.Fatalf("known pre-dispatch failure became an uncertain outcome: %v, %+v", err, blocked.Outcome)
			}
			s.structureExecuteOverride = nil
			p = preview(load())
			dataRun(t, s, "SELECT LAST_INSERT_ID(9007199254741097)")
			phases := 0
			owned := mariaDBIdentityRemovalObservedOwner{Session: s, onPhase: func(phase string) {
				if phase != "running" && phase != "acknowledged" {
					return
				}
				phases++
				res, err := observer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + name + " SET payload=X'FF' WHERE id=0")
				if res != nil {
					res.Close()
				}
				var native *wire.MyError
				if !errors.As(err, &native) || native.Code != 1205 {
					t.Fatal("the actual Apply owner did not exclude a concurrent writer")
				}
			}}
			r, err := store.Apply(ctx, owned, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
			if err != nil || r.Outcome == nil || r.Outcome.State != "applied" || r.Outcome.Observed == nil || r.Outcome.Steps[0].Message != "" {
				t.Fatalf("normal store Apply failed exact locked proof: %v, %+v", err, r.Outcome)
			}
			selected, ok := tableedit.FindColumn(*r.Outcome.Observed, "id")
			if phases != 2 || !ok || selected.Identity.Value == nil || selected.Identity.Value.Kind != "none" ||
				!reflect.DeepEqual(saved, dataRun(t, observer, selectRows).Rows) ||
				!reflect.DeepEqual(lastID, dataRun(t, s, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows) {
				t.Fatal("known native allocation removal, retained values or session value changed unexpectedly")
			}
			res, insertErr := s.work.client.Execute("INSERT INTO " + name + " (amount) VALUES (1)")
			if res != nil {
				res.Close()
			}
			var rejection *wire.MyError
			if !errors.As(insertErr, &rejection) || rejection.Code != 1364 {
				t.Fatal("strict native INSERT without a supplied key did not fail")
			}
			dataRun(t, s, "INSERT INTO "+name+" (id,amount) VALUES (44,1)")
			if _, err := apply(p); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("acknowledged native removal permitted replay")
			}
		})
	}
}

func TestMariaDBNativeAutoIncrementRemovalRefusalsAndLostReplyLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires a disposable admin fixture")
	}
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open disposable admin fixture")
	}
	s := opened.(*Session)
	defer s.Close()
	observer := dataIntegrationSession(t)
	target := tableedit.Target{Schema: settings.Database, Table: "dbeer_auto_remove_refusals"}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := func(t *testing.T, def string) {
		t.Helper()
		dataRun(t, s, "CREATE TABLE "+name+" ("+def+") ENGINE=InnoDB")
	}
	var store tableedit.Store
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: &tableedit.Identity{Kind: "none"}}}}
	for i, def := range []string{
		"id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY",
		"id INT NOT NULL AUTO_INCREMENT, seq INT NOT NULL, PRIMARY KEY(id,seq)",
		"id SMALLINT NOT NULL AUTO_INCREMENT PRIMARY KEY",
		"id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, qty INT DEFAULT (RAND())",
		"id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, calc INT GENERATED ALWAYS AS (id+1) VIRTUAL",
		"id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, aux INT, CONSTRAINT positive CHECK (aux > 0)",
	} {
		t.Run(fmt.Sprintf("unsupported_%d", i), func(t *testing.T) {
			create(t, def)
			defer dataRun(t, observer, "DROP TABLE "+name)
			b, err := store.Load(ctx, s, target)
			if err != nil || b.Baseline == nil {
				t.Fatalf("cannot load refusal fixture: %v", err)
			}
			if p, err := store.PreviewContext(ctx, s, b.Baseline.ID, draft); err == nil || p.Plan != nil {
				t.Fatal("unsupported native dependency or identity shape generated SQL")
			}
		})
	}
	create(t, "id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, aux INT")
	defer dataRun(t, observer, "DROP TABLE "+name)
	unproven, err := store.Load(ctx, observer, target)
	if err != nil || unproven.Baseline == nil {
		t.Fatalf("cannot open the limited-visibility fixture: %v", err)
	}
	if p, err := store.PreviewContext(ctx, observer, unproven.Baseline.ID, draft); err == nil || p.Plan != nil {
		t.Fatal("a normal user with incomplete dependency or dictionary visibility generated removal SQL")
	}
	for _, fixture := range []struct{ create, drop string }{
		{"CREATE TRIGGER keep_auto_remove BEFORE INSERT ON " + name + " FOR EACH ROW SET NEW.aux=1", "DROP TRIGGER keep_auto_remove"},
		{"CREATE TABLE auto_remove_child (id BIGINT, CONSTRAINT fk_auto_remove FOREIGN KEY(id) REFERENCES " + name + " (id)) ENGINE=InnoDB", "DROP TABLE auto_remove_child"},
	} {
		t.Run("dependent", func(t *testing.T) {
			dataRun(t, s, fixture.create)
			defer dataRun(t, s, fixture.drop)
			b, err := store.Load(ctx, s, target)
			if err != nil || b.Baseline == nil {
				t.Fatalf("cannot load dependency fixture: %v", err)
			}
			if p, err := store.PreviewContext(ctx, s, b.Baseline.ID, draft); err == nil || p.Plan != nil {
				t.Fatal("an owned trigger or incoming foreign key generated removal SQL")
			}
		})
	}
	b, err := store.Load(ctx, s, target)
	if err != nil || b.Baseline == nil {
		t.Fatalf("cannot load uncertain fixture: %v", err)
	}
	if _, err = s.prepareMariaDBStructure(ctx, *b.Baseline, draft, nil, true); err == nil {
		t.Fatal("migration authoring accepted isolated identity removal")
	}
	p, err := store.PreviewContext(ctx, s, b.Baseline.ID, draft)
	if err != nil || p.Plan == nil {
		t.Fatalf("cannot preview uncertain fixture: %v", err)
	}
	s.structureExecuteOverride = func(execute func() error) error {
		if e := execute(); e != nil {
			return e
		}
		return errors.New("simulated lost native acknowledgement")
	}
	r, err := store.Apply(ctx, s, tableedit.Apply{PlanID: p.Plan.ID, Digest: p.Plan.Digest, ExecutionID: tableedit.Token()})
	if err != nil || r.Outcome == nil || r.Outcome.State != "outcomeUnknown" {
		t.Fatalf("lost reply improved to a definite outcome: %v, %+v", err, r.Outcome)
	}
	if _, err := store.Apply(ctx, s, tableedit.Apply{PlanID: p.Plan.ID, Digest: p.Plan.Digest, ExecutionID: tableedit.Token()}); !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("uncertain native removal permitted replay")
	}
}
