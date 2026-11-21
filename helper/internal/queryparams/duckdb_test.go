package queryparams

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBParametersPreserveExactPositionsAndMaskOnlyDeclaredNames(t *testing.T) {
	parameters := []protocol.QueryParameter{
		binding("value", "text", "quote ' :not_sql"),
		binding("id", "integer", "9223372036854775807"),
		binding("amount", "decimal", "-0123456789012345.1234567890123456789012"),
		{Name: "missing", Type: "boolean"},
	}
	const tail = ", ':untouched', E'quote\\' :untouched', \"id:untouched\", $tag$:untouched$tag$ /* outer /* :untouched */ :untouched */ --:untouched\n"
	source := "SELECT :id, :value, :id, :amount, :missing" + tail
	bound, err := Bind("duckdb", source, parameters)
	want := "SELECT CAST($1 AS BIGINT), CAST($2 AS VARCHAR), CAST($1 AS BIGINT), CAST($3 AS DECIMAL(38,22)), CAST($4 AS BOOLEAN)" + tail
	mask := "SELECT 000, 000000, 000, 0000000, 00000000" + tail
	if err != nil || bound.SQL != want || bound.AssessmentSQL != mask || len(bound.Parameters) != 4 ||
		bound.Parameters[0].Name != "id" || bound.Parameters[1].Name != "value" || bound.Parameters[2].Name != "amount" ||
		bound.Parameters[3].Value != nil || len(bound.AssessmentSQL) != len(source) || strings.Contains(bound.SQL, *parameters[0].Value) {
		t.Fatal("DuckDB binding changed source offsets, slot order, type or literal boundaries", err)
	}
	for _, sql := range []string{"SELECT :id, ?", "SELECT :id, $1", "SELECT :id, $other", "SELECT :id, name$x", "SELECT :unknown", "SELECT :id, ':ambiguous\\' :value'"} {
		if _, err := Bind("duckdb", sql, parameters); err == nil {
			t.Fatalf("DuckDB accepted unsupported native slot or ambiguous source %q", sql)
		}
	}
	parameters[2] = binding("amount", "decimal", strings.Repeat("9", 39))
	if _, err := Bind("duckdb", "SELECT :id", parameters); err == nil {
		t.Fatal("unrepresentable unused definition received approval")
	}
}

func TestDuckDBPreparedQueryUsesSharedTypedParameters(t *testing.T) {
	var fixture struct {
		Execute           protocol.Command
		DuckDBPreparedSQL string
	}
	data, err := os.ReadFile("../../../protocol/fixtures/query-parameters-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	bound, err := Bind("duckdb", fixture.Execute.SQL, fixture.Execute.Parameters)
	if err != nil || bound.SQL != fixture.DuckDBPreparedSQL || len(bound.Parameters) != 7 {
		t.Fatal("the shared query did not produce the exact DuckDB native SQL", err)
	}
}
