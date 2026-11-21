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

func TestMariaDBReviewedCharsetConversionLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: "g1_charset_review"}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	create := "CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, label VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, payload VARBINARY(12), KEY retained(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci"
	insert := "INSERT INTO " + q + " VALUES (1,NULL,NULL),(2,'',X''),(3,CONVERT(X'C3A9E282ACE2809A002020' USING utf8mb4),X'00FF'),(9007199254740993,'?',X'0030')"
	dataRun(t, owner, "SET SESSION sql_mode='STRICT_ALL_TABLES,NO_ENGINE_SUBSTITUTION,ANSI_QUOTES,NO_BACKSLASH_ESCAPES'")
	dataRun(t, owner, create)
	dataRun(t, owner, insert)
	dataRun(t, owner, "SELECT LAST_INSERT_ID(97)")
	required := func(charset string) tableedit.Draft {
		return tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{
			{Name: "label", Charset: &charset, Collation: &tableedit.TypeReference{Name: charset + "_bin"}},
		}}
	}
	var store tableedit.Store
	review := func(charset string) (*tableedit.Baseline, *tableedit.Plan) {
		t.Helper()
		r, err := store.Load(ctx, owner, target)
		if err != nil || r.Baseline == nil || r.Baseline.NativeTargetID == "" {
			t.Fatal("the reviewed table lacks a native dictionary witness")
		}
		p, err := store.PreviewContext(ctx, owner, r.Baseline.ID, required(charset))
		if err != nil || p.Plan == nil || !p.Plan.IsMariaDBCharsetConversion() || !p.Plan.Destructive ||
			len(p.Plan.SQL) != 1 || len(p.Plan.ValidationChecks) != 1 || p.Plan.ValidationChecks[0].ID != mariaDBCharsetCheck ||
			len(p.Plan.Consequences) != 1 || p.Plan.Consequences[0].Kind != "typeConversion" {
			t.Fatalf("missing scoped charset COPY and separate validation: %v", err)
		}
		want := mariaDBDDLPrefix + "ALTER TABLE " + q + " MODIFY COLUMN `label` varchar(40) CHARACTER SET " + charset + " COLLATE " + charset + "_bin DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
		if p.Plan.SQL[0] != want {
			t.Fatal("the prepared unit changed the native declaration beyond the reviewed slots")
		}
		return r.Baseline, p.Plan
	}
	validate := func(p *tableedit.Plan, state, count string) {
		t.Helper()
		report, err := store.Validate(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
		if err != nil || report.Validation == nil || len(report.Validation.Checks) != 1 || report.Validation.Checks[0].State != state ||
			report.Validation.Checks[0].InvalidRows == nil || *report.Validation.Checks[0].InvalidRows != count {
			t.Fatalf("the read-only check lost exact representability evidence: %v, %+v", err, report.Validation)
		}
	}
	apply := func(p *tableedit.Plan, a tableedit.Adapter) *tableedit.Outcome {
		t.Helper()
		invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		r, err := store.Apply(ctx, a, invocation)
		if err != nil || r.Outcome == nil || r.Outcome.ExecutionID != invocation.ExecutionID || r.Outcome.PlanID != p.ID ||
			!reflect.DeepEqual(r.Outcome, store.Status().Outcome) {
			t.Fatalf("original status lost the reviewed execution: %v", err)
		}
		if _, err := store.Apply(ctx, a, invocation); !errors.Is(err, tableedit.ErrStale) {
			t.Fatal("the consumed charset COPY was replayed")
		}
		return r.Outcome
	}
	original := dataRun(t, peer, "SELECT id,HEX(label),HEX(payload) FROM "+q+" ORDER BY id").Rows
	for _, invalid := range []string{"F09F8C8D", "65CC81", "E4B8AD"} {
		b, p := review("latin1")
		validate(p, "passed", "0")
		dataRun(t, peer, "UPDATE "+q+" SET label=CONVERT(X'"+invalid+"' USING utf8mb4) WHERE id=3")
		validate(p, "failed", "1")
		noDDL := apply(p, owner)
		id, err := owner.readMariaDBTableIdentity(target)
		if noDDL.State != "failed" || noDDL.Observed != nil || noDDL.RefreshError == "" || noDDL.Steps[0].State != "notStarted" ||
			!strings.Contains(noDDL.Steps[0].Message, "round-trip") || err != nil || id != b.NativeTargetID {
			t.Fatal("an unrepresentable late value reached native DDL or attached name-only observation")
		}
		dataRun(t, peer, "UPDATE "+q+" SET label=CONVERT(X'C3A9E282ACE2809A002020' USING utf8mb4) WHERE id=3")
	}
	before, stalePlan := review("latin1")
	dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, owner, create)
	dataRun(t, owner, insert)
	stale := apply(stalePlan, owner)
	if stale.Steps[0].State != "notStarted" || stale.Observed != nil {
		t.Fatal("a replacement entered the reviewed charset DDL")
	}
	for _, direction := range []struct{ charset, encoded string }{{"latin1", "E98082002020"}, {"utf8mb4", "C3A9E282ACE2809A002020"}} {
		b, p := review(direction.charset)
		validate(p, "passed", "0")
		if b.NativeTargetID == before.NativeTargetID {
			t.Fatal("the changed dictionary identity was not observed")
		}
		phases := 0
		executionOwner := mariaDBIdentityRemovalObservedOwner{Session: owner, onPhase: func(phase string) {
			if phase != "running" && phase != "acknowledged" {
				return
			}
			phases++
			result, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET payload=X'FE' WHERE id=3")
			if result != nil {
				result.Close()
			}
			var e *wire.MyError
			if !errors.As(err, &e) || e.Code != 1205 {
				t.Fatal("another owner wrote during the exact charset operation")
			}
		}}
		applied := apply(p, mariaDBIdentityEnableNoRefresh{mariaDBIdentityRemovalObservedOwner: executionOwner, t: t})
		if applied.State != "applied" || applied.Steps[0].Message != "" || applied.Observed == nil || applied.Observed.NativeTargetID == b.NativeTargetID ||
			applied.Observed.NativeTargetID == "" || phases != 2 || !reflect.DeepEqual(b.Indexes, applied.Observed.Indexes) ||
			!reflect.DeepEqual(b.Keys, applied.Observed.Keys) {
			t.Fatalf("charset COPY lacked a verified replacement and retained metadata: %+v", applied)
		}
		original[2][1] = &direction.encoded
		if !reflect.DeepEqual(original, dataRun(t, peer, "SELECT id,HEX(label),HEX(payload) FROM "+q+" ORDER BY id").Rows) {
			t.Fatal("charset COPY changed NULL, returned wrong encoded bytes, or changed another retained value")
		}
		id := dataRun(t, owner, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows
		if id[0][0] == nil || *id[0][0] != "97" {
			t.Fatal("owner LAST_INSERT_ID changed during charset COPY")
		}
	}
	_, p := review("latin1")
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated loss of the native COPY result")
	}
	unknown := apply(p, owner)
	owner.structureExecuteOverride = nil
	confirmed := dataRun(t, peer, "SELECT CHARSET(label),HEX(label),HEX(payload) FROM "+q+" WHERE id=3").Rows
	if unknown.State != "outcomeUnknown" || unknown.Observed != nil || unknown.RefreshError == "" ||
		len(confirmed) != 1 || len(confirmed[0]) != 3 || confirmed[0][0] == nil || *confirmed[0][0] != "latin1" ||
		confirmed[0][1] == nil || *confirmed[0][1] != "E98082002020" || confirmed[0][2] == nil || *confirmed[0][2] != "00FF" {
		t.Fatal("a lost acknowledgement acquired a name-only result or lost the native change")
	}
}

func TestMariaDBCharsetRefusesUnreviewedColumnScopesLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: "g1_charset_refuse"}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	charset := "latin1"
	for _, declaration := range []string{
		"VARCHAR(256) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL",
		"VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT 'a'",
		"VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL COMMENT 'custom'",
		"VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, KEY forbidden(label)",
		"VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL",
	} {
		dataRun(t, owner, "CREATE TABLE "+q+" (id BIGINT PRIMARY KEY, label "+declaration+") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
		var store tableedit.Store
		b, err := store.Load(ctx, owner, target)
		if err != nil || b.Baseline == nil {
			t.Fatal("negative fixture could not load its observed shape")
		}
		draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{
			{Name: "label", Charset: &charset, Collation: &tableedit.TypeReference{Name: "latin1_bin"}},
		}}
		if p, err := store.PreviewContext(ctx, owner, b.Baseline.ID, draft); err == nil || p.Plan != nil {
			t.Fatal("an unsupported column width, default, comment, dependency or source collation reached Preview")
		}
		dataRun(t, owner, "DROP TABLE "+q)
	}
}
