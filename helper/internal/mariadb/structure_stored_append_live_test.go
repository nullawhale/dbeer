package mariadb

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBReviewedStoredAppendLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: "stored_append_" + strconv.FormatInt(time.Now().UnixNano(), 10)}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + name + " (id INT PRIMARY KEY, extra BIGINT, payload VARBINARY(8), KEY retained(payload)) ENGINE=InnoDB"
	insert := "INSERT INTO " + name + " VALUES(1,9007199254740993,X'00FF'),(2,NULL,''),(3,-7,NULL)"
	dataRun(t, peer, create)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+name)
	dataRun(t, peer, insert)
	dataRun(t, owner, "SELECT LAST_INSERT_ID(37)")
	var store tableedit.Store
	load := func() *tableedit.Baseline {
		t.Helper()
		reply, err := store.Load(ctx, owner, target)
		if err != nil || reply.Baseline == nil || reply.Baseline.NativeTargetID == "" {
			t.Fatalf("original stored-column source unavailable: %v", err)
		}
		return reply.Baseline
	}
	draft := func(kind string) tableedit.Draft {
		return tableedit.Draft{AuthoringVersion: 2, MariaDBStoredAppend: true, Columns: []tableedit.Column{{
			Name: "computed", Type: tableedit.DataType{Kind: kind}, Nullable: true, Default: tableedit.Default{Kind: "none"},
			Generated: &tableedit.Generation{Storage: "stored", Expression: "(`id` * 2) + `extra`"},
		}}}
	}
	preview := func(b *tableedit.Baseline, edit tableedit.Draft) *tableedit.Plan {
		t.Helper()
		reply, err := store.PreviewContext(ctx, owner, b.ID, edit)
		if err != nil || reply.Plan == nil || !reply.Plan.Destructive || len(reply.Plan.SQL) != 1 ||
			!strings.HasSuffix(reply.Plan.SQL[0], " STORED, ALGORITHM=COPY, LOCK=EXCLUSIVE;") ||
			len(reply.Plan.Consequences) != 1 || reply.Plan.Consequences[0].Kind != "valueGeneration" {
			t.Fatalf("exact stored-column review unavailable: %v", err)
		}
		return reply.Plan
	}
	apply := func(p *tableedit.Plan) *tableedit.Outcome {
		t.Helper()
		applying := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		result, err := store.Apply(ctx, owner, applying)
		if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 {
			t.Fatalf("stored-column COPY outcome unavailable: %v", err)
		}
		if status := store.Status().Outcome; status == nil || status.ExecutionID != applying.ExecutionID {
			t.Fatal("original stored-column receipt was unavailable")
		}
		if _, err := store.Apply(ctx, owner, applying); err == nil {
			t.Fatal("the stored-column COPY plan could be replayed")
		}
		return result.Outcome
	}
	initial := load()
	legacy := draft("bigint")
	legacy.MariaDBStoredAppend = false
	if p, err := store.PreviewContext(ctx, owner, initial.ID, legacy); err == nil || p.Plan != nil {
		t.Fatal("an older unscoped preview acquired the stored-column COPY path")
	}
	bad := draft("bigint")
	bad.Columns[0].Generated.Expression = "ABS(`extra`)"
	if p, err := store.PreviewContext(ctx, owner, initial.ID, bad); err == nil || p.Plan != nil {
		t.Fatal("a general native function was admitted in the bounded integer workflow")
	}
	refused := apply(preview(initial, draft("integer")))
	if refused.Steps[0].State != "notStarted" || !strings.Contains(refused.Steps[0].Message, "target range") || refused.Observed != nil {
		t.Fatalf("unrepresentable values reached native COPY: %+v", refused.Steps)
	}
	p := preview(load(), draft("bigint"))
	owner.structureExecuteOverride = func(execute func() error) error {
		dataRun(t, peer, "DROP TABLE "+name)
		dataRun(t, peer, create)
		dataRun(t, peer, insert)
		return execute()
	}
	stale := apply(p)
	owner.structureExecuteOverride = nil
	if stale.Steps[0].State != "notStarted" || stale.Observed != nil {
		t.Fatal("a same-definition replacement inherited the original review")
	}
	original := load()
	query := " FROM " + name + " ORDER BY id"
	projection := "SELECT id,CAST(extra AS CHAR),HEX(payload),CAST(LAST_INSERT_ID() AS CHAR)"
	rows := dataRun(t, owner, projection+query).Rows
	p = preview(original, draft("bigint"))
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		writer := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + name + " (id,extra) VALUES(4,9)"})
		if writer.Type != "error" || !writer.Connected || writer.SQLState != "HY000" {
			return fmt.Errorf("competing writer escaped the original owner's native COPY lock: %s %s", writer.Type, writer.SQLState)
		}
		return nil
	}
	applied := apply(p)
	owner.structureExecuteOverride = nil
	if applied.State != "applied" || applied.Steps[0].Message != "" || applied.Observed == nil ||
		applied.Observed.NativeTargetID == "" || applied.Observed.NativeTargetID == original.NativeTargetID {
		t.Fatalf("stored-column COPY could not prove its native result: %+v", applied.Steps)
	}
	high, negative := "9007199254740995", "-1"
	rows[0], rows[1], rows[2] = append(rows[0], &high), append(rows[1], nil), append(rows[2], &negative)
	if got := dataRun(t, owner, projection+",CAST(computed AS CHAR)"+query).Rows; !reflect.DeepEqual(got, rows) {
		t.Fatal("stored values, original bytes or owner insert state changed")
	}
	dataRun(t, peer, "UPDATE "+name+" SET extra=9 WHERE id=3")
	recomputed := dataRun(t, peer, "SELECT CAST(computed AS CHAR) FROM "+name+" WHERE id=3").Rows
	if len(recomputed) != 1 || recomputed[0][0] == nil || *recomputed[0][0] != "15" {
		t.Fatal("native stored value was not recomputed on an independent future write")
	}
}
