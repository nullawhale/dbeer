package tableedit

import (
	"reflect"
	"slices"
)

func ValidDuckDBPayloadWidenDraft(d Draft) bool {
	if len(d.Columns) != 0 || len(d.Changes) != 1 || !d.Valid() ||
		!reflect.DeepEqual(d, Draft{Columns: d.Columns, Changes: d.Changes}) {
		return false
	}
	change := d.Changes[0]
	return change.Type != nil && *change.Type == (DataType{Kind: "numeric", Precision: 38}) &&
		change == (ColumnChange{Name: change.Name, Type: change.Type})
}

func validDuckDBPayloadWidenBaseline(b Baseline) bool {
	if b.Target.Create || b.DuckDBARTIndexCreate || b.DuckDBARTIndexTableIdentity != "" ||
		!IsDigest(b.NativeTargetID) || b.DuckDBPayloadWidenTableIdentity != "" && b.DuckDBPayloadWidenTableIdentity != b.NativeTargetID ||
		len(b.Keys) != 1 || len(b.Indexes) != 0 || len(b.Columns) != 2 || b.Columns[0].Name == b.Columns[1].Name {
		return false
	}
	key := b.Keys[0]
	if len(key.Columns) != 1 || !reflect.DeepEqual(key, Key{Name: "PRIMARY", Kind: "primary", Columns: key.Columns}) {
		return false
	}
	for _, c := range b.Columns {
		nullable := c.Name != key.Columns[0]
		if c.Nullable != nullable || (c.NativeType != "BIGINT" && !(nullable && c.NativeType == "DECIMAL(38,0)")) ||
			!reflect.DeepEqual(c, ObservedColumn{Name: c.Name, NativeType: c.NativeType, Nullable: nullable}) {
			return false
		}
	}
	return b.Columns[0].Nullable != b.Columns[1].Nullable
}

func duckDBPayloadWidenObserved(before, after Baseline) bool {
	if !before.DuckDBPayloadWiden || !after.DuckDBPayloadWiden ||
		before.NativeTargetID != after.NativeTargetID || before.DuckDBCatalog != after.DuckDBCatalog ||
		before.Fingerprint == after.Fingerprint || !validDuckDBPayloadWidenBaseline(before) || !validDuckDBPayloadWidenBaseline(after) ||
		!reflect.DeepEqual(before.Keys, after.Keys) || !slices.Equal(before.Limitations, after.Limitations) {
		return false
	}
	for i, c := range before.Columns {
		if c.Nullable {
			if c.NativeType != "BIGINT" {
				return false
			}
			c.NativeType = "DECIMAL(38,0)"
		}
		if !reflect.DeepEqual(c, after.Columns[i]) {
			return false
		}
	}
	return true
}
