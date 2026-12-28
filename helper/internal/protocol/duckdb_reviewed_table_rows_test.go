package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBReviewedTableRowWire(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-table-rows-v1.json")
	var f struct {
		Version                int
		Capability             string
		LabelCapability        string
		Picker, Preview, Label json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &f) != nil || f.Capability != DuckDBReviewedTableRowsCapability || f.LabelCapability != DuckDBForeignKeyLabelsCapability || f.Version != 1 {
		t.Fatal("invalid reviewed table row fixture")
	}
	for i, scope := range []struct {
		frame     json.RawMessage
		mutations [][2]string
	}{
		{f.Preview, [][2]string{
			{`"duckDBDefaults": true,`, ``},
			{`"duckDBDefaults": true`, `"duckDBDefaults": false`},
			{`"duckDBDefaults": true`, `"duckDBDefaults": "true"`},
			{`"duckDBDefaults": true`, `"duckDBDefaults": true, "duckDBDefaults": true`},
			{`"duckDBDefaults": true`, `"duckdbDefaults": true`},
			{`"kind": "default"`, `"kind": "default", "value": "3"`},
			{`"engine": "duckdb"`, `"engine": "sqlite"`},
		}},
		{f.Label, [][2]string{
			{`"duckdbForeignKeyPickerLabel": true`, `"duckdbForeignKeyPickerLabel": false`},
			{`"duckdbForeignKeyPickerLabel": true`, `"duckdbForeignKeyPickerLabel": null`},
			{`"duckdbForeignKeyPickerLabel": true`, `"duckdbForeignKeyPickerLabel": "true"`},
			{`"duckdbForeignKeyPickerLabel": true`, `"duckdbForeignKeyPickerLabel": true, "duckdbForeignKeyPickerLabel": true`},
			{`"contains"`, `"gt"`},
			{`"VARCHAR"`, `"BIGINT"`},
			{`"et"`, `""`},
			{`"et"`, `"\u0000"`},
			{`"duckdbForeignKeyPicker"`, `"browse"`},
		}},
		{f.Picker, [][2]string{
			{`"UBIGINT"`, `"BIGINT"`},
			{`"UBIGINT"`, `null`},
			{`"UBIGINT"`, `"UNKNOWN"`},
			{`"page": 0`, `"page": 50`},
			{`"eq"`, `"contains"`},
			{`"duckdbForeignKeyPicker"`, `"browse"`},
			{`"18446744073709551615"`, `"18446744073709551616"`},
			{`"18446744073709551615"`, `"01"`},
		}},
	} {
		if _, err := ParseCommand(scope.frame); err != nil {
			t.Fatal("valid frame rejected", i)
		}
		for j, substitution := range scope.mutations {
			frame := bytes.Replace(scope.frame, []byte(substitution[0]), []byte(substitution[1]), 1)
			if _, err := ParseCommand(frame); err == nil || bytes.Equal(scope.frame, frame) {
				t.Errorf("scope %d mutation %d accepted or not exercised", i, j)
			}
		}
	}
}
