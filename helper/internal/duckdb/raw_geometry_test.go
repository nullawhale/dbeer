//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBNativeGeometryPreservesBytesAndCRS(t *testing.T) {
	var fixture struct {
		Execute json.RawMessage
		Bytes   string
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-native-geometry-v1.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.Bytes == "" {
		t.Fatal("invalid geometry fixture")
	}
	command, err := protocol.ParseCommand(fixture.Execute)
	if err != nil {
		t.Fatal(err)
	}
	command.Authorization = "reviewed"
	owner := open(t, fixedFixture(t, `CREATE TABLE points (a GEOMETRY, b GEOMETRY('OGC:CRS84'));
		INSERT INTO points VALUES ('POINT(1 1)', 'POINT(1 1)');
		CREATE MACRO typeof(val) AS 'incorrect';`))
	r := owner.Execute(t.Context(), command)
	if r.Type != "query.result" || len(r.Columns) != 2 || len(r.NativeValues) != 1 || len(r.NativeValues[0]) != 2 ||
		r.Columns[0].NativeType != "GEOMETRY" || r.Columns[1].NativeType != "GEOMETRY[]" {
		t.Fatalf("bound binary geometry read failed: %s %s", r.Category, r.Message)
	}
	point, points := r.NativeValues[0][0], r.NativeValues[0][1]
	if point.Kind != "binary" || point.Value == nil || *point.Value != fixture.Bytes || point.NativeType != "GEOMETRY" ||
		points.Kind != "list" || len(points.Items) != 2 || !reflect.DeepEqual(point, points.Items[0]) ||
		points.Items[1].Kind != "null" || points.Items[1].NativeType != "GEOMETRY" || points.Items[1].Value != nil {
		t.Fatal("geometry bytes or typed nested NULL changed")
	}
	command.SQL = "SELECT a,b FROM points"
	command.Parameters = nil
	r = owner.Execute(t.Context(), command)
	if r.Type != "query.result" || len(r.Columns) != 2 || len(r.NativeValues) != 1 || len(r.NativeValues[0]) != 2 ||
		r.Columns[0].NativeType != "GEOMETRY" || r.Columns[1].NativeType != "GEOMETRY('OGC:CRS84')" ||
		r.NativeValues[0][1].NativeType != r.Columns[1].NativeType || !reflect.DeepEqual(r.NativeValues[0][1].Value, point.Value) {
		t.Fatalf("geometry CRS was lost or refused: %s %s", r.Category, r.Message)
	}
	command.SQL = "SELECT a,a,a,a,a FROM points"
	if denied := owner.Execute(t.Context(), command); !denied.SQLNotExecuted || !strings.Contains(denied.Message, "4 GEOMETRY") {
		t.Fatal("geometry metadata limit did not guard dispatch")
	}
	command.SQL, command.ResultValues = "SELECT a FROM points", ""
	if denied := owner.Execute(t.Context(), command); denied.Category != "result" || !denied.SQLNotExecuted || !denied.Connected {
		t.Fatal("untyped SQL acquired geometry scope")
	}
}
