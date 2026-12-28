//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"os"
	"testing"

	"dbeer/helper/internal/protocol"
)

const sampleRepresentationDDL = `CREATE TABLE sample_repr(id INTEGER PRIMARY KEY,f FLOAT,d DOUBLE,b BIT,span INTERVAL,
    clock TIMETZ,instant TIMESTAMPTZ,nanos TIMESTAMPTZ_NS)`
const sampleRepresentationData = `INSERT INTO sample_repr VALUES
    (1,'-0'::FLOAT,'-0'::DOUBLE,'00101',INTERVAL '1 month -2 days 3 microseconds',TIMETZ '12:34:56.123456+05:45:39',
        TIMESTAMPTZ '2024-02-29 12:34:56.123456+05:30',TIMESTAMPTZ_NS '1970-01-01 05:44:59.999999999+05:45'),
    (2,0,0,'101',INTERVAL '28 days 3 microseconds',TIMETZ '24:00:00+00',TIMESTAMPTZ 'infinity', TIMESTAMPTZ_NS '-infinity'),
    (3,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`

func TestDuckDBFreshSampleProfileRepresentations(t *testing.T) {
	path := schemaFixture(t, sampleRepresentationDDL, sampleRepresentationData)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	owner := open(t, path)
	c := protocol.Command{Type: "catalog", RequestID: "browse", SessionID: "owner", QueryID: "original", ResultValues: protocol.NativeResultValuesFormat,
		Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "sample_repr", ObjectKind: "table"}}
	if result := owner.Catalog(t.Context(), c); result.Type != "query.result" || len(result.NativeValues) != 3 {
		t.Fatal("missing native browse", result.Message)
	}
	for _, test := range []struct{ name, native, first, second string }{
		{"f", "FLOAT", "80000000", "00000000"}, {"d", "DOUBLE", "8000000000000000", "0000000000000000"},
		{"b", "BIT", "00101", "101"}, {"span", "INTERVAL", "1 months -2 days 3 microseconds", "0 months 28 days 3 microseconds"},
		{"clock", "TIME WITH TIME ZONE", "12:34:56.123456+05:45:39", "24:00:00+00"},
		{"instant", "TIMESTAMP WITH TIME ZONE", "2024-02-29 07:04:56.123456+00", "infinity"},
		{"nanos", "TIMESTAMPTZ_NS", "1969-12-31 23:59:59.999999999+00", "-infinity"},
	} {
		if profileSampleScalar(test.native, false) || !profileSampleScalar(test.native, true) {
			t.Fatal("missing scope", test.name)
		}
		c.QueryID, c.RequestID = "sample-"+test.name, "sample-"+test.name
		c.Catalog.Kind = protocol.DuckDBFreshSampleCatalogKind
		c.Catalog.DuckDBProfileSample = &protocol.DuckDBProfileSampleRequest{SourceQueryID: "original", Column: test.name, RowLimit: 3}
		reply := owner.Catalog(t.Context(), c)
		if reply.Type != "query.result" || reply.Truncated || len(reply.NativeValues) != 3 ||
			len(reply.Columns) != 1 || reply.Columns[0].NativeType != test.native || reply.NativeValues[2][0].Kind != "null" {
			t.Fatal("missing profile column", test.name, reply.Message)
		}
		for i, expected := range []string{test.first, test.second} {
			cell := reply.NativeValues[i][0]
			if cell.Value == nil || *cell.Value != expected || !exactProfileRepresentation(test.native, cell) {
				t.Fatal("profile representation changed", test.name, i)
			}
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("sample wrote the source")
	}
}

func TestDuckDBFreshSampleRejectsAlteredRepresentation(t *testing.T) {
	for _, test := range []struct{ native, value string }{
		{"BIT", "100x"}, {"FLOAT", "-0"}, {"DOUBLE", "80000000"}, {"TIME WITH TIME ZONE", "12:00:00-00"},
		{"TIME WITH TIME ZONE", "12:00:00+00:60"}, {"TIME WITH TIME ZONE", "12:00:00+00:01:00"},
		{"TIME WITH TIME ZONE", "24:00:01+00"}, {"TIME WITH TIME ZONE", "12:34:56+16"},
		{"TIMESTAMP WITH TIME ZONE", "2024-01-01 00:00:00+03"}, {"TIMESTAMPTZ_NS", "2024-02-30 00:00:00+00"},
		{"INTERVAL", "1 months 2 days 0003 microseconds"}, {"INTERVAL", "2147483648 months 2 days 3 microseconds"},
	} {
		cell := protocol.NativeScalar(profileRepresentationKind(test.native), test.value)
		cell.Engine, cell.NativeType = "duckdb", test.native
		if exactProfileRepresentation(test.native, cell) {
			t.Fatal("noncanonical profile key", test.native)
		}
	}
}
