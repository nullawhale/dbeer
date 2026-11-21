package mariadb

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

type mariaDBIdentityEnableNoRefresh struct {
	mariaDBIdentityRemovalObservedOwner
	t *testing.T
}

func (owner mariaDBIdentityEnableNoRefresh) StructureLoad(context.Context, tableedit.Target) (tableedit.Baseline, error) {
	owner.t.Fatal("COPY receipt refreshed a potentially different object by name")
	return tableedit.Baseline{}, tableedit.ErrUnsupported
}

func TestMariaDBNativeAutoIncrementEnableReviewedCopyLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	observer := dataIntegrationSession(t)
	ctx := context.Background()
	settings := dataIntegrationSettings(t)
	target := tableedit.Target{Schema: settings.Database, Table: "dbeer_identity_copy"}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: &tableedit.Identity{Kind: "autoIncrement"}}}}
	for _, tc := range []struct {
		name, typ, display, rows, next string
		zeroMode                       bool
	}{
		{"mixedWithZero", "BIGINT", "bigint(20)", "(-9223372036854775808,NULL,X'6300'),(0,1.012345678901,NULL),(9007199254740993,-12345678901234567890.123456789012,X'')", "9007199254740994", true},
		{"negativeOnly", "BIGINT", "bigint(20)", "(-9223372036854775808,NULL,NULL),(-1,-1.75,X'')", "1", false},
		{"empty", "INT", "int(11)", "", "1", false},
		{"lastINT", "INT", "int(11)", "(2147483646,0,X'0001')", "2147483647", false},
		{"lastBIGINT", "BIGINT", "bigint(20)", "(9223372036854775806,0,X'0A')", "9223372036854775807", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode := "STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION,ANSI_QUOTES"
			if tc.zeroMode {
				mode += ",NO_AUTO_VALUE_ON_ZERO"
			}
			dataRun(t, owner, "SET SESSION sql_mode='"+mode+"'")
			create := func() {
				t.Helper()
				dataRun(t, owner, "CREATE TABLE "+name+" (id "+tc.typ+" PRIMARY KEY COMMENT 'keep AUTO_INCREMENT text', amount DECIMAL(40,12) DEFAULT NULL, payload VARBINARY(8) INVISIBLE, KEY retained(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC COMMENT='keep table'")
				if tc.rows != "" {
					dataRun(t, owner, "INSERT INTO "+name+"(id,amount,payload) VALUES "+tc.rows)
				}
			}
			create()
			defer dataRun(t, observer, "DROP TABLE "+name)
			projection := "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload) FROM " + name + " ORDER BY id"
			values := dataRun(t, observer, projection).Rows
			var store tableedit.Store
			load := func() *tableedit.Baseline {
				t.Helper()
				r, err := store.Load(ctx, owner, target)
				if err != nil || r.Baseline == nil || r.Baseline.NativeTargetID == "" {
					t.Fatal("the original table lacked a dictionary witness")
				}
				return r.Baseline
			}
			preview := func(b *tableedit.Baseline) *tableedit.Plan {
				t.Helper()
				r, err := store.PreviewContext(ctx, owner, b.ID, draft)
				if err != nil || r.Plan == nil {
					t.Fatalf("could not preview narrow existing-key enablement: %v", err)
				}
				expected := mariaDBDDLPrefix + "ALTER TABLE " + name + " MODIFY COLUMN " + QuoteIdentifier("id") + " " + tc.display + " NOT NULL AUTO_INCREMENT COMMENT 'keep AUTO_INCREMENT text'" + mariaDBIdentityEnableSuffix
				if len(r.Plan.SQL) != 1 || r.Plan.SQL[0] != expected || !r.Plan.Destructive ||
					len(r.Plan.Consequences) != 1 || r.Plan.Consequences[0].Kind != "valueGeneration" {
					t.Fatal("review lost the exact native effect, complete definition, or fixed COPY")
				}
				return r.Plan
			}
			apply := func(p *tableedit.Plan, a tableedit.Adapter) (tableedit.Reply, error) {
				return store.Apply(ctx, a, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
			}
			old := load()
			p := preview(old)
			if tc.zeroMode {
				dataRun(t, observer, "DROP TABLE "+name)
				create()
				if stale, err := apply(p, owner); err != nil || stale.Outcome == nil || stale.Outcome.Steps[0].State != "notStarted" {
					t.Fatal("a same-definition replacement inherited the reviewed authority")
				}
				old = load()
				p = preview(old)
			}
			dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254741097)")
			contextSQL := "SELECT CAST(LAST_INSERT_ID() AS CHAR),@@SESSION.sql_mode,@@SESSION.auto_increment_increment,@@SESSION.auto_increment_offset,@@SESSION.insert_id"
			sessionValues := dataRun(t, owner, contextSQL).Rows
			phases := 0
			executionOwner := mariaDBIdentityRemovalObservedOwner{Session: owner, onPhase: func(phase string) {
				if !tc.zeroMode || phase != "running" && phase != "acknowledged" {
					return
				}
				phases++
				r, err := observer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + name + " SET payload=X'FE' WHERE id=0")
				if r != nil {
					r.Close()
				}
				var native *wire.MyError
				if !errors.As(err, &native) || native.Code != 1205 {
					t.Fatal("COPY owner failed to exclude a distinct writer under the actual operation lock")
				}
			}}
			result, err := apply(p, mariaDBIdentityEnableNoRefresh{mariaDBIdentityRemovalObservedOwner: executionOwner, t: t})
			if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || result.Outcome.Steps[0].Message != "" || result.Outcome.Observed == nil {
				t.Fatalf("COPY did not verify its bounded proof: %v, %+v", err, result.Outcome)
			}
			observed := result.Outcome.Observed
			if observed.NativeTargetID == "" || old.NativeTargetID == observed.NativeTargetID ||
				tc.zeroMode && phases != 2 || !reflect.DeepEqual(values, dataRun(t, observer, projection).Rows) ||
				!reflect.DeepEqual(sessionValues, dataRun(t, owner, contextSQL).Rows) {
				t.Fatal("physical replacement, owner-lock continuity, original values or untouched session state was not proved")
			}
			dataRun(t, owner, "INSERT INTO "+name+"(payload) VALUES (X'00')")
			next := dataRun(t, owner, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows
			if len(next) != 1 || len(next[0]) != 1 || next[0][0] == nil || *next[0][0] != tc.next {
				t.Fatal("subsequent generated INSERT did not use the checked successor")
			}
			if _, err := apply(p, owner); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("an acknowledged native plan permitted replay")
			}
		})
	}
}

func TestMariaDBNativeAutoIncrementEnableRefusesUnprovenAllocationLive(t *testing.T) {
	s := schemaNativeAdmin(t)
	observer := dataIntegrationSession(t)
	settings := dataIntegrationSettings(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: settings.Database, Table: "dbeer_identity_refusal"}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, s, "SET SESSION sql_mode='STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION'")
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: &tableedit.Identity{Kind: "autoIncrement"}}}}
	for _, fixture := range []struct {
		name, declaration, values, effect string
	}{
		{"zeroRemap", "id BIGINT PRIMARY KEY", "(0)", "stored zero"},
		{"zeroCollision", "id BIGINT PRIMARY KEY", "(0),(1)", "stored zero"},
		{"exhaustedINT", "id INT PRIMARY KEY", "(2147483647)", "representable next"},
		{"exhaustedBIGINT", "id BIGINT PRIMARY KEY", "(9223372036854775807)", "representable next"},
		{"composite", "id INT NOT NULL, extra INT NOT NULL, PRIMARY KEY(id,extra)", "", ""},
		{"unsigned", "id BIGINT UNSIGNED PRIMARY KEY", "", ""},
		{"nonPrimary", "id BIGINT UNIQUE NOT NULL, other INT PRIMARY KEY", "", ""},
		{"generated", "id BIGINT PRIMARY KEY, derived BIGINT GENERATED ALWAYS AS (id + 1) VIRTUAL", "", ""},
		{"alreadyEnabled", "id BIGINT AUTO_INCREMENT PRIMARY KEY", "", ""},
		{"otherIdentity", "id BIGINT PRIMARY KEY, other BIGINT NOT NULL AUTO_INCREMENT UNIQUE", "", ""},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			dataRun(t, s, "CREATE TABLE "+name+" ("+fixture.declaration+") ENGINE=InnoDB")
			defer dataRun(t, observer, "DROP TABLE "+name)
			if fixture.values != "" {
				dataRun(t, s, "INSERT INTO "+name+"(id) VALUES "+fixture.values)
			}
			var store tableedit.Store
			b, err := store.Load(ctx, s, target)
			if err != nil || b.Baseline == nil {
				t.Fatal("could not load refusal fixture")
			}
			p, err := store.PreviewContext(ctx, s, b.Baseline.ID, draft)
			if fixture.effect == "" {
				if err == nil || p.Plan != nil {
					t.Fatal("an incompatible key or expression shape generated native SQL")
				}
				return
			}
			if err != nil || p.Plan == nil {
				t.Fatal("metadata alone should leave zero and saturation checks to Apply under lock")
			}
			project := "SELECT CAST(id AS CHAR) FROM " + name + " ORDER BY id"
			original := dataRun(t, observer, project).Rows
			originalDefinition := dataRun(t, observer, "SHOW CREATE TABLE "+name).Rows
			r, err := store.Apply(ctx, s, tableedit.Apply{PlanID: p.Plan.ID, Digest: p.Plan.Digest, ExecutionID: tableedit.Token()})
			if err != nil || r.Outcome == nil || r.Outcome.Observed != nil || r.Outcome.RefreshError == "" ||
				r.Outcome.Steps[0].State != "notStarted" || !strings.Contains(r.Outcome.Steps[0].Message, fixture.effect) {
				t.Fatalf("an ambiguous or saturated value was incorrectly allowed through: %v, %+v", err, r.Outcome)
			}
			if !reflect.DeepEqual(original, dataRun(t, observer, project).Rows) ||
				!reflect.DeepEqual(originalDefinition, dataRun(t, observer, "SHOW CREATE TABLE "+name).Rows) {
				t.Fatal("pre-dispatch refusal changed original rows or exact definition")
			}
		})
	}
	dataRun(t, s, "CREATE TABLE "+name+" (id BIGINT PRIMARY KEY, payload INT) ENGINE=InnoDB")
	defer dataRun(t, observer, "DROP TABLE "+name)
	var store tableedit.Store
	b, err := store.Load(ctx, s, target)
	if err != nil || b.Baseline == nil {
		t.Fatal("could not load controlled fixture")
	}
	for _, controls := range []struct{ incompatible, restore string }{
		{"SET SESSION auto_increment_increment=2", "SET SESSION auto_increment_increment=1"},
		{"SET SESSION auto_increment_offset=2", "SET SESSION auto_increment_offset=1"},
		{"SET SESSION insert_id=991", "SET SESSION insert_id=0"},
	} {
		dataRun(t, s, controls.incompatible)
		if p, err := store.PreviewContext(ctx, s, b.Baseline.ID, draft); err == nil || p.Plan != nil {
			t.Fatal("preview accepted non-unit allocation or a pending forced ID")
		}
		dataRun(t, s, controls.restore)
	}
	unconfirmed := draft
	unconfirmed.AllowDestructive = false
	if p, err := store.PreviewContext(ctx, s, b.Baseline.ID, unconfirmed); err == nil || p.Plan != nil {
		t.Fatal("preview accepted an unconfirmed effect")
	}
	if p, err := s.prepareMariaDBStructure(ctx, *b.Baseline, draft, nil, true); err == nil || len(p.SQL) != 0 {
		t.Fatal("migration composition accepted the isolated native allocation effect")
	}

	p, err := store.PreviewContext(ctx, s, b.Baseline.ID, draft)
	if err != nil || p.Plan == nil {
		t.Fatalf("could not prepare reviewed unit allocation: %v", err)
	}
	s.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated lost native acknowledgement")
	}
	invocation := tableedit.Apply{PlanID: p.Plan.ID, Digest: p.Plan.Digest, ExecutionID: tableedit.Token()}
	r, err := store.Apply(ctx, s, invocation)
	if err != nil || r.Outcome == nil || r.Outcome.State != "outcomeUnknown" || r.Outcome.Observed != nil || r.Outcome.RefreshError == "" {
		t.Fatalf("lost native reply became a definite effect: %v, %+v", err, r.Outcome)
	}
	if _, err := store.Apply(ctx, s, invocation); !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("uncertain native COPY permitted replay")
	}
}
