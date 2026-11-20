package mariadb

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBRangePartitionAppendPreservesRowsAndBoundsLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires disposable full native metadata fixture")
	}
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open complete metadata fixture")
	}
	s := opened.(*Session)
	defer s.Close()
	observer := dataIntegrationSession(t)
	target := tableedit.Target{Schema: settings.Database, Table: "g1_range_append"}
	qualified := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, observer, "CREATE TABLE "+qualified+" (id INT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_small VALUES LESS THAN(10), PARTITION p_big VALUES LESS THAN(MAXVALUE))")
	defer dataRun(t, observer, "DROP TABLE "+qualified)
	dataRun(t, observer, "INSERT INTO "+qualified+" VALUES(1,X'00FF'),(10,X''),(11,NULL)")
	var store tableedit.Store
	loaded, err := store.Load(ctx, s, target)
	if err != nil || loaded.Baseline == nil {
		t.Fatalf("cannot observe native RANGE layout: %v", err)
	}
	layout, ok := retainedMariaDBRangeLayout(*loaded.Baseline)
	if !ok || layout.Column != "id" || len(layout.Partitions) != 2 ||
		layout.Partitions[0].Name != "p_small" || layout.Partitions[0].UpperBound != "10" || layout.Partitions[1].UpperBound != "MAXVALUE" {
		t.Fatal("native RANGE witnesses are incomplete")
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{{Name: "added", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "none"}}}}
	preview, err := store.PreviewContext(ctx, s, loaded.Baseline.ID, draft)
	if err != nil || preview.Plan == nil || len(preview.Plan.SQL) != 1 || !strings.HasSuffix(preview.Plan.SQL[0], mariaDBPartitionAppendTail) {
		t.Fatalf("native reviewed append failed: %v", err)
	}
	if _, err := s.StructurePrepare(ctx, *loaded.Baseline, tableedit.Draft{Columns: []tableedit.Column{{Name: "required", Type: tableedit.DataType{Kind: "integer"}, Default: tableedit.Default{Kind: "none"}}}}); err == nil {
		t.Fatal("required append bypassed the nullable scope")
	}
	plan := preview.Plan
	result, err := store.Apply(ctx, s, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "append"})
	if err != nil || result.Outcome == nil || result.Outcome.State != "applied" {
		t.Fatalf("native append failed: %v, outcome %+v", err, result.Outcome)
	}
	if len(result.Outcome.Steps) != 1 || result.Outcome.Steps[0].Message != "" {
		t.Fatalf("native preservation incomplete: %+v", result.Outcome.Steps)
	}
	after, err := s.StructureLoad(ctx, target)
	afterLayout, ok := retainedMariaDBRangeLayout(after)
	if err != nil || !ok || !reflect.DeepEqual(afterLayout, layout) || !reflect.DeepEqual(loaded.Baseline.Indexes, after.Indexes) {
		t.Fatal("partition layout or retained index changed")
	}
	small := dataRun(t, observer, "SELECT id,HEX(payload),added FROM "+qualified+" PARTITION (p_small) ORDER BY id")
	big := dataRun(t, observer, "SELECT id,HEX(payload),added FROM "+qualified+" PARTITION (p_big) ORDER BY id")
	value := func(s string) *string { return &s }
	if !reflect.DeepEqual(small.Rows, [][]*string{{value("1"), value("00FF"), nil}}) ||
		!reflect.DeepEqual(big.Rows, [][]*string{{value("10"), value(""), nil}, {value("11"), nil, nil}}) {
		t.Fatal("append changed per-partition retained rows or initial NULL values")
	}
}
