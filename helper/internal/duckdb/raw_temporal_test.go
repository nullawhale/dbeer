//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDuckDBExactNativeTemporalValues(t *testing.T) {
	physical := open(t, createFixture(t, "temporal"))
	cases := []struct{ sql, kind, want string }{
		{"DATE '2024-02-29'", "DATE", "2024-02-29"},
		{"DATE '0001-01-01 (BC)'", "DATE", "0001-01-01 (BC)"},
		{"DATE '5874897-12-31'", "DATE", "5874897-12-31"},
		{"DATE '-infinity'", "DATE", "-infinity"},
		{"DATE 'infinity'", "DATE", "infinity"},
		{"TIME '24:00:00'", "TIME", "24:00:00"},
		{"TIME '00:00:00.000001'", "TIME", "00:00:00.000001"},
		{"TIME_NS '23:59:59.123456789'", "TIME_NS", "23:59:59.123456789"},
		{"TIMETZ '12:34:56.123456+05:45:39'", "TIME WITH TIME ZONE", "12:34:56.123456+05:45:39"},
		{"TIMETZ '12:34:56-00:00:01'", "TIME WITH TIME ZONE", "12:34:56-00:00:01"},
		{"TIMETZ '24:00:00+00'", "TIME WITH TIME ZONE", "24:00:00+00"},
		{"TIMESTAMP_S '1969-12-31 23:59:59'", "TIMESTAMP_S", "1969-12-31 23:59:59"},
		{"TIMESTAMP_S 'infinity'", "TIMESTAMP_S", "infinity"},
		{"TIMESTAMP_MS '294247-01-01 00:00:00.120'", "TIMESTAMP_MS", "294247-01-01 00:00:00.12"},
		{"TIMESTAMP_MS '-infinity'", "TIMESTAMP_MS", "-infinity"},
		{"TIMESTAMP '0000-01-01 08:00:00'", "TIMESTAMP", "0001-01-01 (BC) 08:00:00"},
		{"TIMESTAMP '1969-12-31 23:59:59.999999'", "TIMESTAMP", "1969-12-31 23:59:59.999999"},
		{"TIMESTAMP_NS '1969-12-31 23:59:59.999999999'", "TIMESTAMP_NS", "1969-12-31 23:59:59.999999999"},
		{"TIMESTAMP_NS '1677-09-21 00:12:43.145224194'", "TIMESTAMP_NS", "1677-09-21 00:12:43.145224194"},
		{"TIMESTAMP_NS '-infinity'", "TIMESTAMP_NS", "-infinity"},
		{"TIMESTAMPTZ '1970-01-01 05:44:59.999999+05:45'", "TIMESTAMP WITH TIME ZONE", "1969-12-31 23:59:59.999999+00"},
		{"TIMESTAMPTZ_NS '1970-01-01 05:44:59.999999999+05:45'", "TIMESTAMPTZ_NS", "1969-12-31 23:59:59.999999999+00"},
		{"TIMESTAMPTZ_NS 'infinity'", "TIMESTAMPTZ_NS", "infinity"},
	}
	expressions := make([]string, len(cases))
	for index, test := range cases {
		expressions[index] = test.sql
	}
	r := mustRead(t, physical, "SELECT "+strings.Join(expressions, ", ")+
		", [TIMESTAMP_NS '1969-12-31 23:59:59.999999999', NULL]::TIMESTAMP_NS[]")
	if r.Truncated || r.RowCount != 1 || len(r.NativeValues) != 1 || len(r.NativeValues[0]) != len(cases)+1 {
		t.Fatal("the temporal result shape changed")
	}
	for index, test := range cases {
		value := r.NativeValues[0][index]
		if value.Kind != "native" || value.NativeType != test.kind || r.Columns[index].NativeType != test.kind || value.Engine != "duckdb" ||
			value.Value == nil || *value.Value != test.want || r.Rows[0][index] == nil || *r.Rows[0][index] != test.want {
			t.Errorf("%s lost exact display, type or precision: %#v, display %v", test.sql, value, r.Rows[0][index])
		}
	}
	nested := r.NativeValues[0][len(cases)]
	if nested.Kind != "list" || len(nested.Items) != 2 || nested.Items[0].NativeType != "TIMESTAMP_NS" ||
		nested.Items[0].Value == nil || *nested.Items[0].Value != "1969-12-31 23:59:59.999999999" || nested.Items[1].Kind != "null" {
		t.Fatal("nested temporal precision or NULL was lost")
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatal(err)
	}
}
