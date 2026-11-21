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

func TestMariaDBCollationNativeLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	observer := dataIntegrationSession(t)
	ctx := context.Background()
	schema := dataIntegrationSettings(t).Database
	name := "collation_review_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	q := QuoteIdentifier(schema) + "." + QuoteIdentifier(name)
	target := tableedit.Target{Schema: schema, Table: name}
	create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, label VARCHAR(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, payload VARBINARY(8)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci"
	insert := "INSERT INTO " + q + " VALUES (1,CONVERT(X'C3A9' USING utf8mb4),X'00FF'),(2,CONVERT(X'65CC81' USING utf8mb4),X''),(3,CONVERT(X'612020' USING utf8mb4),NULL),(4,CONVERT(X'F09F8C8D' USING utf8mb4),X'0020'),(5,NULL,NULL),(6,'',X''),(7,'',X'')"
	defer dataRun(t, observer, "DROP TABLE IF EXISTS "+q)

	draft := func(collation string) tableedit.Draft {
		return tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{
			{Name: "label", Collation: &tableedit.TypeReference{Name: collation}},
		}}
	}
	var store tableedit.Store
	load := func() *tableedit.Baseline {
		t.Helper()
		r, err := store.Load(ctx, owner, target)
		if err != nil || r.Baseline == nil || r.Baseline.NativeTargetID == "" {
			t.Fatalf("cannot load the native identity: %v", err)
		}
		return r.Baseline
	}
	preview := func(b *tableedit.Baseline, collation string) *tableedit.Plan {
		t.Helper()
		p, err := store.PreviewContext(ctx, owner, b.ID, draft(collation))
		if err != nil || p.Plan == nil || len(p.Plan.SQL) != 1 || !p.Plan.Destructive || len(p.Plan.Conditions) != 1 ||
			p.Plan.Conditions[0].NativeTargetID != b.NativeTargetID || len(p.Plan.Consequences) != 1 || len(p.Plan.ValidationChecks) != 0 {
			t.Fatalf("cannot produce exactly one identity-bound collation review: %v", err)
		}
		exact := "MODIFY COLUMN `label` varchar(32) CHARACTER SET utf8mb4 COLLATE " + collation + " DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
		if !strings.HasSuffix(p.Plan.SQL[0], exact) {
			t.Fatalf("native declaration was not preserved verbatim around the reviewed slot: %q", p.Plan.SQL[0])
		}
		return p.Plan
	}
	apply := func(p *tableedit.Plan, execution string) tableedit.Reply {
		t.Helper()
		r, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: execution})
		if err != nil || r.Outcome == nil || len(r.Outcome.Steps) != 1 {
			t.Fatalf("missing native collation receipt: %v", err)
		}
		return r
	}

	// SHOW CREATE can lose supplementary code points in literal defaults even
	// when default inserts keep them. Initial pairing declines literal replay.
	for _, definition := range []string{"DEFAULT 'd''é🌍'", "DEFAULT NULL COMMENT 'retained'"} {
		dataRun(t, owner, strings.Replace(create, "DEFAULT NULL", definition, 1))
		outside := load()
		if outside.Columns[1].CandidateMariaDBCollation != "" {
			t.Fatal("unsupported source was advertised")
		}
		if _, err := store.PreviewContext(ctx, owner, outside.ID, draft("utf8mb4_unicode_ci")); err == nil {
			t.Fatal("a literal default or commented column entered the fixed declaration scope")
		}
		dataRun(t, owner, "DROP TABLE "+q)
	}
	dataRun(t, owner, create)
	dataRun(t, observer, insert)
	projection := "SELECT id,HEX(label),HEX(payload) FROM " + q + " ORDER BY id"
	originalRows := dataRun(t, observer, projection).Rows

	old := load()
	if old.Columns[1].CandidateMariaDBCollation != "utf8mb4_bin" || old.Columns[2].CandidateMariaDBCollation != "" {
		t.Fatal("eligible parsed source was not independently identified")
	}
	for _, invalid := range []tableedit.Draft{draft("utf8mb4_bin"), draft("utf8mb4_general_ci"), draft("latin1_bin")} {
		if _, err := store.PreviewContext(ctx, owner, old.ID, invalid); err == nil {
			t.Fatal("unsupported or unchanged collation was admitted")
		}
	}
	mixed := draft("utf8mb4_unicode_ci")
	charset := "utf8mb4"
	mixed.Changes[0].Charset = &charset
	if _, err := store.PreviewContext(ctx, owner, old.ID, mixed); err == nil {
		t.Fatal("mixed charset intent was admitted")
	}
	p := preview(old, "utf8mb4_unicode_ci")
	dataRun(t, observer, "DROP TABLE "+q)
	dataRun(t, observer, create)
	dataRun(t, observer, insert)
	replaced, err := owner.StructureLoad(ctx, target)
	if err != nil || old.Fingerprint != replaced.Fingerprint || old.NativeTargetID == replaced.NativeTargetID {
		t.Fatalf("fixture failed to recreate a same-fingerprint target with another dictionary identity: %v", err)
	}
	if r := apply(p, tableedit.Token()); r.Outcome.Steps[0].State != "notStarted" {
		t.Fatal("a same-name replacement received the original collation DDL")
	}

	old = load()
	p = preview(old, "utf8mb4_unicode_ci")
	sawWriteRejection := false
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		write := observer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET label='outside' WHERE id=1"})
		sawWriteRejection = write.Type == "error" && write.Connected
		return nil
	}
	r := apply(p, tableedit.Token())
	owner.structureExecuteOverride = nil
	if r.Outcome.State != "applied" || r.Outcome.Steps[0].Message != "" || r.Outcome.Observed == nil || !sawWriteRejection {
		t.Fatalf("native collation acknowledgement, retained rows or isolated lock not proved: %+v", r.Outcome)
	}
	if obs, err := owner.StructureLoad(ctx, target); err != nil || obs.NativeTargetID != old.NativeTargetID ||
		!mariaDBTypedStructurePreserved(*old, obs, p.Conditions[0]) || !mariaDBNativeStructurePreserved(*old, obs, p.Conditions[0]) {
		t.Fatalf("collation change did not retain the original definition and identity: %v", err)
	}
	if rows := dataRun(t, observer, projection).Rows; !reflect.DeepEqual(originalRows, rows) {
		t.Fatal("exact Unicode, trailing-space, binary, NULL or empty values changed")
	}
	dataRun(t, observer, "INSERT INTO "+q+"(id) VALUES(8)")
	future := dataRun(t, observer, "SELECT COLLATION(label),CHARSET(label),HEX(label) FROM "+q+" WHERE id=8").Rows
	if len(future) != 1 || *future[0][0] != "utf8mb4_unicode_ci" || *future[0][1] != "utf8mb4" || future[0][2] != nil {
		t.Fatal("the resulting collation, original charset or SQL NULL default did not match")
	}

	old = load()
	p = preview(old, "utf8mb4_bin")
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated native acknowledgement loss")
	}
	execution := tableedit.Token()
	r = apply(p, execution)
	owner.structureExecuteOverride = nil
	if r.Outcome.State != "outcomeUnknown" || r.Outcome.Steps[0].State != "unknown" {
		t.Fatal("losing the native collation acknowledgement did not retain an uncertain result")
	}
	retained := store.Status().Outcome
	if retained == nil || retained.ExecutionID != execution || retained.PlanID != p.ID || retained.State != "outcomeUnknown" {
		t.Fatal("status lost the original uncertain collation receipt")
	}
	if _, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}); err == nil {
		t.Fatal("an uncertain collation review retained replay authority")
	}
}
