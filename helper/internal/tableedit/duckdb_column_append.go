package tableedit

import (
	"fmt"
	"reflect"
	"strings"

	"dbeer/helper/internal/duckscalar"
)

const DuckDBColumnAppendLimitation = "Append one nullable scalar column with no default to a plain two-column BIGINT table."
const DuckDBColumnAppendRisk = "Existing rows receive NULL in the new column. Apply verifies the original table and exact values."

func DuckDBScalarNativeType(t DataType) string {
	if !t.Valid() {
		return ""
	}
	switch t.Kind {
	case "integer", "bigint", "boolean", "blob":
		return strings.ToUpper(t.Kind)
	case "text":
		return "VARCHAR"
	case "numeric":
		if t.Precision <= 38 {
			return fmt.Sprintf("DECIMAL(%d,%d)", t.Precision, t.Scale)
		}
	}
	return duckscalar.NativeType(t.Kind)
}

func validDuckDBScalarNativeType(native string) bool {
	_, ok := DuckDBScalarDataType(native)
	return ok
}

func ValidDuckDBColumnAppendDraft(d Draft) bool {
	if len(d.Columns) != 1 || !d.Valid() || !reflect.DeepEqual(d, Draft{Columns: d.Columns}) {
		return false
	}
	column := d.Columns[0]
	return DuckDBScalarNativeType(column.Type) != "" &&
		column == (Column{Name: column.Name, Type: column.Type, Nullable: true, Default: Default{Kind: "none"}})
}

func validDuckDBColumnAppendBaseline(b Baseline) bool {
	if b.Target.Create || b.DuckDBARTIndexCreate || b.DuckDBARTIndexDrop || b.DuckDBARTIndexTableIdentity != "" ||
		b.DuckDBPayloadWiden || b.DuckDBPayloadWidenTableIdentity != "" || !IsDigest(b.NativeTargetID) ||
		b.DuckDBColumnAppendTableIdentity != "" && b.DuckDBColumnAppendTableIdentity != b.NativeTargetID ||
		len(b.Indexes) != 0 || len(b.Keys) != 1 || len(b.Columns) != 2 && len(b.Columns) != 3 ||
		len(b.Limitations) != 1 || b.Limitations[0] != DuckDBColumnAppendLimitation {
		return false
	}
	key := b.Keys[0]
	if len(key.Columns) != 1 || !reflect.DeepEqual(key, Key{Name: "PRIMARY", Kind: "primary", Columns: key.Columns}) ||
		key.Columns[0] != b.Columns[0].Name && key.Columns[0] != b.Columns[1].Name {
		return false
	}
	names := make(map[string]bool, len(b.Columns))
	for i, c := range b.Columns {
		name := foldDuckDBIdentifier(c.Name)
		nativeType := "BIGINT"
		if i == 2 && validDuckDBScalarNativeType(c.NativeType) {
			nativeType = c.NativeType
		}
		if names[name] || !reflect.DeepEqual(c, ObservedColumn{Name: c.Name, NativeType: nativeType, Nullable: c.Name != key.Columns[0]}) {
			return false
		}
		names[name] = true
	}
	return true
}

func duckDBColumnAppendObserved(before, after Baseline, plan Plan) bool {
	if !before.DuckDBColumnAppend || !after.DuckDBColumnAppend || len(before.Columns) != 2 || len(after.Columns) != 3 ||
		before.NativeTargetID != after.NativeTargetID || before.DuckDBCatalog != after.DuckDBCatalog ||
		before.Fingerprint == after.Fingerprint || len(plan.Conditions) != 1 || plan.Conditions[0].Operation.Kind != "add" ||
		!reflect.DeepEqual(before.Columns, after.Columns[:2]) || !reflect.DeepEqual(before.Keys, after.Keys) {
		return false
	}
	column := plan.Conditions[0].Operation.Column
	return column != nil && ValidDuckDBColumnAppendDraft(Draft{Columns: []Column{*column}}) &&
		reflect.DeepEqual(after.Columns[2], ObservedColumn{Name: column.Name, NativeType: DuckDBScalarNativeType(column.Type), Nullable: true})
}
