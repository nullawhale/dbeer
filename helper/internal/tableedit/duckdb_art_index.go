package tableedit

import (
	"reflect"
	"slices"
	"strings"
)

const DuckDBTypedARTCreate = "Choose ordered columns for one ART index. The table, its other indexes and up to 1,000 rows within 8 MiB are verified."
const DuckDBTypedARTDrop = "Select one ART index to remove. The table, its other indexes and up to 1,000 rows within 8 MiB are verified."
const DuckDBTypedARTUnique = "UNIQUE rejects repeated combinations of non-NULL index values. Rows with a NULL index value can repeat."
const DuckDBTypedARTUniqueDrop = "Removing this UNIQUE index allows duplicate combinations of its indexed values."
const MaxDuckDBARTIndexes = 16

func validDuckDBTypedARTIndexBaseline(b Baseline) bool {
	if !IsDigest(b.NativeTargetID) || len(b.Columns) < 3 || len(b.Columns) > DuckDBCreateMaxColumns ||
		len(b.Keys) != 1 || len(b.Indexes) > MaxDuckDBARTIndexes || b.DuckDBARTIndexDrop == b.DuckDBARTIndexCreate {
		return false
	}
	limitation := DuckDBTypedARTCreate
	if b.DuckDBARTIndexDrop {
		limitation = DuckDBTypedARTDrop
	}
	key := b.Keys[0]
	if !slices.Equal(b.Limitations, []string{limitation}) || !columnsValid(key.Columns) ||
		!reflect.DeepEqual(key, Key{Name: "PRIMARY", Kind: "primary", Columns: key.Columns}) {
		return false
	}
	names, fields := map[string]bool{}, map[string]ObservedColumn{}
	for _, column := range b.Columns {
		folded := foldDuckDBIdentifier(column.Name)
		if !Identifier(column.Name) || names[folded] || !validDuckDBScalarNativeType(column.NativeType) ||
			!reflect.DeepEqual(column, ObservedColumn{Name: column.Name, NativeType: column.NativeType, Nullable: column.Nullable}) {
			return false
		}
		names[folded] = true
		fields[column.Name] = column
	}
	for _, name := range key.Columns {
		if column, found := fields[name]; !found || column.Nullable {
			return false
		}
	}
	indexes := map[string]bool{}
	for i, index := range b.Indexes {
		name := foldDuckDBIdentifier(index.Name)
		if indexes[name] || i > 0 && b.Indexes[i-1].Name >= index.Name || !ValidDuckDBARTIndex(index, b.Columns) {
			return false
		}
		indexes[name] = true
	}
	return true
}

func ValidDuckDBARTIndex(index Index, columns []ObservedColumn) bool {
	if !Identifier(index.Name) || !columnsValid(index.Columns) || len(index.Columns) > DuckDBCreateMaxColumns ||
		!reflect.DeepEqual(index, Index{Name: index.Name, Columns: index.Columns, Unique: index.Unique, Definition: index.Definition}) {
		return false
	}
	if index.Definition != nil {
		return slices.Equal(index.Columns, duckDBARTInputs(index.Definition, columns))
	}
	for _, input := range index.Columns {
		if !slices.ContainsFunc(columns, func(column ObservedColumn) bool { return column.Name == input }) {
			return false
		}
	}
	return true
}

// Return the exact expected inventory. A peer replacing an otherwise identical
// index is also checked against the original native OIDs by the adapter.
func DuckDBTypedARTIndexResult(base Baseline, edit IndexEdit) ([]Index, error) {
	if !validDuckDBTypedARTIndexBaseline(base) || !Identifier(edit.Name) {
		return nil, ErrUnsupported
	}
	result := slices.Clone(base.Indexes)
	if base.DuckDBARTIndexDrop {
		i := slices.IndexFunc(result, func(index Index) bool { return index.Name == edit.Name })
		if i < 0 || !reflect.DeepEqual(edit, IndexEdit{Action: "drop", Name: edit.Name}) {
			return nil, ErrUnsupported
		}
		return slices.Delete(result, i, i+1), nil
	}
	inputs := edit.Columns
	if edit.Definition != nil {
		if edit.Columns != nil {
			return nil, ErrUnsupported
		}
		inputs = duckDBARTInputs(edit.Definition, base.Columns)
	}
	added := Index{Name: edit.Name, Columns: slices.Clone(inputs), Unique: edit.Unique, Definition: edit.Definition}
	if len(result) >= MaxDuckDBARTIndexes || !ValidDuckDBARTIndex(added, base.Columns) ||
		!reflect.DeepEqual(edit, IndexEdit{Action: "add", Name: edit.Name, Columns: edit.Columns, Unique: edit.Unique, Definition: edit.Definition}) {
		return nil, ErrUnsupported
	}
	for _, index := range result {
		if foldDuckDBIdentifier(index.Name) == foldDuckDBIdentifier(edit.Name) {
			return nil, ErrUnsupported
		}
	}
	result = append(result, added)
	slices.SortFunc(result, func(a, b Index) int { return strings.Compare(a.Name, b.Name) })
	return result, nil
}
