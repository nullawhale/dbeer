//go:build cgo && darwin && arm64

package duckdb

import (
	db "github.com/duckdb/duckdb-go-bindings"
	"testing"
)

func TestNativeEnumDictionaryLengthBearingCast(t *testing.T) {
	path := fixedFixture(t, `CREATE TYPE exact_probe_enum AS ENUM (
        SELECT * FROM (VALUES (''), ('a'), ('a' || chr(0) || 'b'), ('hé' || chr(0) || chr(92) || 'x41')) v);
        CREATE TABLE probe AS SELECT ('a' || chr(0) || 'b')::exact_probe_enum AS label`)
	owner := openFixedFixture(t, path)
	var original db.PreparedStatement
	defer db.DestroyPrepare(&original)
	if db.Prepare(owner, "SELECT label FROM probe", &original) != db.StateSuccess {
		t.Fatal("original native SELECT preparation failed")
	}
	typ := db.PreparedStatementColumnLogicalType(original, 0)
	defer db.DestroyLogicalType(&typ)
	size := db.EnumDictionarySize(typ)
	if db.GetTypeId(typ) != db.TypeEnum || size != 4 {
		t.Fatalf("unexpected enum dictionary kind/size: %v/%d", db.GetTypeId(typ), size)
	}
	expected := []string{"", "a", "a\x00b", "hé\x00\\x41"}
	values := make([]db.Value, size)
	for i := range values {
		values[i] = db.CreateEnumValue(typ, uint64(i))
		defer db.DestroyValue(&values[i])
		if values[i].Ptr == nil {
			t.Fatal("native enum value creation failed")
		}
	}
	list := db.CreateListValue(typ, values)
	defer db.DestroyValue(&list)
	if list.Ptr == nil {
		t.Fatal("native enum list creation failed")
	}
	const castSQL = `SELECT CASE WHEN system.main.bit_length(CAST(label AS VARCHAR)) <= 4096
	    THEN CAST(label AS VARCHAR) END AS label
		FROM system.main.unnest(?) WITH ORDINALITY AS dictionary(label, ordinal) ORDER BY ordinal`
	var pending db.PendingResult
	defer db.DestroyPending(&pending)
	if err := startRawPending(t.Context(), original, &pending); err != nil {
		t.Fatal(err)
	}
	var originalResult db.Result
	defer db.DestroyResult(&originalResult)
	if db.ExecutePending(pending, &originalResult) != db.StateSuccess || !db.ResultIsStreaming(originalResult) {
		t.Fatal("original streaming query did not dispatch")
	}
	materialized := db.ColumnLogicalType(&originalResult, 0)
	defer db.DestroyLogicalType(&materialized)
	if db.GetTypeId(materialized) != db.TypeEnum || db.EnumDictionarySize(materialized) != size ||
		db.EnumInternalType(materialized) != db.TypeUTinyInt || db.LogicalTypeGetAlias(materialized) != db.LogicalTypeGetAlias(typ) {
		t.Fatal("original query has different enum type metadata")
	}
	for i := range values {
		db.DestroyValue(&values[i])
		values[i] = db.CreateEnumValue(materialized, uint64(i))
	}
	db.DestroyValue(&list)
	list = db.CreateListValue(materialized, values)
	conversionDB, err := openNativeFile("", "READ_WRITE")
	if err != nil {
		t.Fatal("private volatile conversion owner was unavailable", err)
	}
	defer db.Close(&conversionDB)
	var converter db.Connection
	defer db.Disconnect(&converter)
	if db.Connect(conversionDB, &converter) != db.StateSuccess || !proveRawAccessMode(converter, "read_write") {
		t.Fatal("private volatile conversion owner did not retain native bounds")
	}
	var conversion db.PreparedStatement
	defer db.DestroyPrepare(&conversion)
	if db.Prepare(converter, castSQL, &conversion) != db.StateSuccess ||
		db.PreparedStatementType(conversion) != db.StatementTypeSelect || db.NParams(conversion) != 1 ||
		db.BindValue(conversion, 1, list) != db.StateSuccess {
		t.Fatalf("fixed prepared cast failed: %s", db.PrepareError(conversion))
	}
	var result db.Result
	defer db.DestroyResult(&result)
	if db.ExecutePrepared(conversion, &result) != db.StateSuccess {
		t.Fatalf("fixed materialized conversion failed: %s", db.ResultError(&result))
	}
	if db.ResultIsStreaming(result) || db.ColumnCount(&result) != 1 {
		t.Fatal("materialized conversion did not resolve one column")
	}
	var rows []string
	for {
		chunk := db.FetchChunk(result)
		if chunk.Ptr == nil {
			break
		}
		vec := db.DataChunkGetVector(chunk, 0)
		extent := uint64(db.DataChunkGetSize(chunk))
		for row := uint64(0); row < extent; row++ {
			value, err := rawString(vec, row, extent, 512, &rawValueBudget{})
			if err != nil {
				db.DestroyDataChunk(&chunk)
				t.Fatal(err)
			}
			rows = append(rows, value)
		}
		db.DestroyDataChunk(&chunk)
	}
	if len(rows) != len(expected) {
		t.Fatalf("conversion returned the wrong number of labels: %#v", rows)
	}
	for i := range rows {
		if rows[i] != expected[i] {
			t.Fatalf("lost bytes at enum ordinal %d: %q != %q", i, rows[i], expected[i])
		}
	}
	chunk := db.FetchChunk(originalResult)
	defer db.DestroyDataChunk(&chunk)
	if chunk.Ptr == nil || db.DataChunkGetSize(chunk) != 1 {
		t.Fatal("original result represented the wrong execution")
	}
	raw, err := rawAt[uint8](db.DataChunkGetVector(chunk, 0), 0, 1)
	if err != nil || *raw != 2 {
		t.Fatalf("original native position changed after safe conversion: %d %v", *raw, err)
	}
}
