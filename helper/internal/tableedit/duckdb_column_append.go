package tableedit

import (
	"reflect"
	"strings"
)

const DuckDBColumnAppendLimitation = "Append one nullable BIGINT column with no default to a plain two-column table."
const DuckDBColumnAppendRisk = "Existing rows receive NULL in the new column. Apply verifies the original table and exact values. BIGINT Grid editing is unavailable after the append."

func ValidDuckDBColumnAppendDraft(d Draft) bool {
	if len(d.Columns) != 1 || !d.Valid() || !reflect.DeepEqual(d, Draft{Columns: d.Columns}) {
		return false
	}
	column := d.Columns[0]
	return column == duckDBAppendColumn(column.Name)
}

func duckDBAppendColumn(name string) Column {
	return Column{Name: name, Type: DataType{Kind: "bigint"}, Nullable: true, Default: Default{Kind: "none"}}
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
	for _, c := range b.Columns {
		name := strings.Map(func(r rune) rune {
			if 'A' <= r && r <= 'Z' {
				return r + ('a' - 'A')
			}
			return r
		}, c.Name)
		if names[name] || !reflect.DeepEqual(c, ObservedColumn{Name: c.Name, NativeType: "BIGINT", Nullable: c.Name != key.Columns[0]}) {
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
	return column != nil && *column == duckDBAppendColumn(column.Name) &&
		reflect.DeepEqual(after.Columns[2], ObservedColumn{Name: column.Name, NativeType: "BIGINT", Nullable: true})
}
