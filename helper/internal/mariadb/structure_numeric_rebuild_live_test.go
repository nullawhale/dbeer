package mariadb

import (
	"context"
	"reflect"
	"strconv"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

type mariaDBRebuildApplyOwner struct {
	*Session
	t *testing.T
}

func (owner mariaDBRebuildApplyOwner) StructureLoad(context.Context, tableedit.Target) (tableedit.Baseline, error) {
	owner.t.Error("native rebuild attempted a name-only observation after releasing the owner lock")
	return tableedit.Baseline{}, tableedit.ErrStale
}

func TestMariaDBNumericRebuildPreservesPhysicalValuesAndDefinitionLive(t *testing.T) {
	s := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	settings := dataIntegrationSettings(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: settings.Database, Table: "numeric_rebuild_" + strconv.FormatInt(time.Now().UnixNano(), 10)}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + name + " (id BIGINT UNSIGNED PRIMARY KEY, amount DECIMAL(50,20) DEFAULT NULL, n INT DEFAULT 8 COMMENT 'retained', KEY kept(amount)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC COMMENT='retained table'"
	insert := "INSERT INTO " + name + " VALUES (1,1.12345678901234567890,NULL),(9007199254740993,1.12345678901234567890,-7),(18446744073709551615,NULL,8)"
	dataRun(t, peer, create)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+name)
	dataRun(t, peer, insert)
	var store tableedit.Store
	draft := tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true}
	load := func() *tableedit.Baseline {
		t.Helper()
		loaded, err := store.Load(ctx, s, target)
		if err != nil || loaded.Baseline == nil || loaded.Baseline.NativeTargetID == "" || !loaded.Baseline.CandidateMariaDBNumericRebuild {
			t.Fatalf("native identity unavailable: %v", err)
		}
		return loaded.Baseline
	}
	preview := func(b *tableedit.Baseline) *tableedit.Plan {
		t.Helper()
		p, err := store.PreviewContext(ctx, s, b.ID, draft)
		if err != nil || p.Plan == nil || len(p.Plan.SQL) != 1 || p.Plan.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+name+" FORCE, ALGORITHM=INPLACE, LOCK=NONE;" || !p.Plan.Destructive {
			t.Fatalf("could not preview exact no-shape-change rebuild: %v", err)
		}
		return p.Plan
	}
	apply := func(p *tableedit.Plan) (tableedit.Reply, error) {
		return store.Apply(ctx, mariaDBRebuildApplyOwner{s, t}, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	old := load()
	dataRun(t, peer, "DROP TABLE "+name)
	dataRun(t, peer, create)
	dataRun(t, peer, insert)
	if stale, err := store.PreviewContext(ctx, s, old.ID, draft); err == nil || stale.Plan != nil {
		t.Fatal("an identically shaped replacement inherited the original rebuild authority")
	}
	old = load()
	for _, unsupported := range []tableedit.Draft{
		{AuthoringVersion: 5, Reconstruct: true},
		{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true, ColumnOrder: []string{}},
		{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true, ColumnOrder: []string{"amount", "id", "n"}},
	} {
		if reply, err := store.PreviewContext(ctx, s, old.ID, unsupported); err == nil || reply.Plan != nil {
			t.Fatal("mixed, explicitly reordered, or unconfirmed rebuild generated SQL")
		}
	}
	reviewed := preview(old)
	dataRun(t, peer, "DROP TABLE "+name)
	dataRun(t, peer, create)
	dataRun(t, peer, insert)
	stale, err := apply(reviewed)
	if err != nil || stale.Outcome == nil || stale.Outcome.Steps[0].State != "notStarted" || stale.Outcome.Observed != nil || stale.Outcome.RefreshError == "" {
		t.Fatalf("same-name replacement after Preview did not refuse without observation: %v, %+v", err, stale.Outcome)
	}
	old = load()
	reviewed = preview(old)
	projection := "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),n FROM " + name + " ORDER BY id"
	exact := dataRun(t, peer, projection).Rows
	out, err := apply(reviewed)
	if err != nil || out.Outcome == nil || out.Outcome.State != "applied" || out.Outcome.Steps[0].Message != "" || out.Outcome.Observed == nil {
		t.Fatalf("the exact native rebuild did not complete: %v, %+v", err, out.Outcome)
	}
	observed := out.Outcome.Observed
	if observed.NativeTargetID == "" || observed.NativeTargetID == old.NativeTargetID || old.NativeDefinition != observed.NativeDefinition ||
		!reflect.DeepEqual(exact, dataRun(t, peer, projection).Rows) {
		t.Fatal("expected a new physical table ID with the same exact row values and logical definition")
	}
	if _, err := apply(reviewed); err == nil {
		t.Fatal("consumed rebuild plan was replayed")
	}
}
