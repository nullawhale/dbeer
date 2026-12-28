package queryparams

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBBinaryParametersKeepExactEngineAndCanonicalBytes(t *testing.T) {
	value := "AID/"
	parameters := []protocol.QueryParameter{{Name: "payload", Type: "binary", Value: &value}}
	bound, err := Bind("duckdb", "SELECT :payload, :payload", parameters)
	if err != nil || bound.SQL != "SELECT CAST($1 AS BLOB), CAST($1 AS BLOB)" || len(bound.Parameters) != 1 {
		t.Fatalf("BLOB did not keep its native cast and slot: %v", err)
	}
	for _, engine := range []string{"postgresql", "mysql", "mariadb", "sqlite"} {
		if _, err := Bind(engine, "SELECT 1", parameters); err == nil {
			t.Fatalf("%s admitted a DuckDB BLOB definition", engine)
		}
	}
	for _, invalid := range []string{"AID", "AB==", "AID/\n", "AI D/"} {
		value = invalid
		if _, err := Bind("duckdb", "SELECT :payload", parameters); err == nil {
			t.Fatalf("DuckDB admitted noncanonical Base64 %q", invalid)
		}
	}
}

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

func TestDuckDBUUIDParametersKeepTypesAndStayEngineScoped(t *testing.T) {
	var fixture struct {
		Execute       json.RawMessage
		PreparedSQL   string
		InvalidValues []string
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-uuid-parameters-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	command, err := protocol.ParseCommand(fixture.Execute)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := Bind("duckdb", command.SQL, command.Parameters)
	if err != nil || bound.SQL != fixture.PreparedSQL || len(bound.Parameters) != 3 ||
		bound.Parameters[0].Name != "high" || bound.Parameters[1].Name != "low" || bound.Parameters[2].Value != nil {
		t.Fatal("UUID metadata, parameter order or typed NULL changed", err)
	}
	for _, engine := range []string{"postgresql", "mysql", "mariadb", "sqlite"} {
		if _, err := Bind(engine, "SELECT 1", command.Parameters); err == nil {
			t.Fatal("an unsupported engine admitted a DuckDB UUID parameter", engine)
		}
	}
	for _, invalid := range fixture.InvalidValues {
		if _, err := Bind("duckdb", "SELECT :id", []protocol.QueryParameter{binding("id", "uuid", invalid)}); err == nil {
			t.Fatal("invalid UUID parameter syntax was accepted")
		}
	}
}

func TestDuckDBExactParametersUseFixedCastsAndRejectLossyValues(t *testing.T) {
	testDuckDBParameterFixture(t, "duckdb-exact-parameters-v1.json")
}

func TestDuckDBScalarParametersUseFixedCastsAndRejectLossyValues(t *testing.T) {
	testDuckDBParameterFixture(t, "duckdb-scalar-parameters-v1.json")
	for _, invalid := range []string{"1." + strings.Repeat("9", 38), "0." + strings.Repeat("0", 39)} {
		if _, err := Bind("duckdb", "SELECT :n", []protocol.QueryParameter{binding("n", "decimal", invalid)}); err == nil {
			t.Fatal("bound an unrepresentable scale or coefficient")
		}
	}
}

func testDuckDBParameterFixture(t *testing.T, name string) {
	t.Helper()
	var fixture struct {
		Execute       json.RawMessage
		PreparedSQL   string
		InvalidValues map[string][]string
	}
	data, err := os.ReadFile("../../../protocol/fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	command, err := protocol.ParseCommand(fixture.Execute)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := Bind("duckdb", command.SQL, command.Parameters)
	if err != nil || bound.SQL != fixture.PreparedSQL || len(bound.Parameters) != len(command.Parameters) {
		t.Fatal("exact parameter positions, types or repeated slots changed", err)
	}
	for kind, values := range fixture.InvalidValues {
		for _, invalid := range values {
			if _, err := Bind("duckdb", "SELECT :n", []protocol.QueryParameter{binding("n", kind, invalid)}); err == nil {
				t.Fatalf("lossy %s operand accepted", kind)
			}
		}
		null := []protocol.QueryParameter{{Name: "n", Type: kind}}
		if _, err := Bind("duckdb", "SELECT :n", null); err != nil {
			t.Fatalf("typed %s NULL rejected", kind)
		}
		for _, engine := range []string{"postgresql", "mysql", "mariadb", "sqlite"} {
			if _, err := Bind(engine, "SELECT :n", null); err == nil {
				t.Fatalf("%s admitted a DuckDB %s definition", engine, kind)
			}
		}
	}
	for _, kind := range []string{"UINT", "UHUGEINT", "time_ns)", "timestamp_ms ", "hugeint) FROM t --"} {
		if _, err := Bind("duckdb", "SELECT :n", []protocol.QueryParameter{{Name: "n", Type: kind}}); err == nil {
			t.Fatal("unrecognized parameter type accepted")
		}
	}
}
