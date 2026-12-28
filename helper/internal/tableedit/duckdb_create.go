package tableedit

import "reflect"

const DuckDBCreateMaxColumns = 16

func ValidDuckDBCreateDraft(d Draft) bool {
	if d.AuthoringVersion == 2 {
		return ValidDuckDBCreateConstraints(d, Target{})
	}
	if len(d.Columns) == 0 || len(d.Columns) > DuckDBCreateMaxColumns || len(d.Keys) != 1 ||
		!reflect.DeepEqual(d, Draft{Columns: d.Columns, Keys: d.Keys}) || !d.Valid() {
		return false
	}
	key := d.Keys[0]
	if !reflect.DeepEqual(key, KeyEdit{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: key.Columns}) {
		return false
	}
	return validDuckDBCreateColumns(d.Columns, key.Columns, func(column Column, primary bool) bool {
		return DuckDBScalarNativeType(column.Type) != "" &&
			column == (Column{Name: column.Name, Type: column.Type, Nullable: !primary, Default: Default{Kind: "none"}})
	}, func(column Column) string { return column.Name })
}

func ValidDuckDBLegacyCreateDraft(d Draft) bool {
	return d.AuthoringVersion == 0 && len(d.Columns) == 2 && len(d.Keys) == 1 && len(d.Keys[0].Columns) == 1 &&
		d.Columns[0].Type.Kind == "bigint" && d.Columns[1].Type.Kind == "bigint" && ValidDuckDBCreateDraft(d)
}

func validDuckDBCreateObservationShape(b Baseline) bool {
	if b.DuckDBEnum != nil || reflect.DeepEqual(b.Limitations, []string{DuckDBEnumRisk}) {
		return validDuckDBEnumObservation(b)
	}
	if reflect.DeepEqual(b.Limitations, []string{DuckDBSequenceRisk}) {
		return validDuckDBSequenceObservation(b)
	}
	if reflect.DeepEqual(b.Limitations, []string{DuckDBCreateConstraintsRisk}) {
		return len(b.Indexes) == 0 && IsDigest(b.NativeTargetID) && validDuckDBCreatedDefinition(b.Target, b.Columns, b.Keys)
	}
	if len(b.Indexes) != 0 || !IsDigest(b.NativeTargetID) ||
		len(b.Columns) == 0 || len(b.Columns) > DuckDBCreateMaxColumns || len(b.Keys) != 1 {
		return false
	}
	key := b.Keys[0]
	if !reflect.DeepEqual(key, Key{Name: "PRIMARY", Kind: "primary", Columns: key.Columns}) {
		return false
	}
	return validDuckDBCreateColumns(b.Columns, key.Columns, func(column ObservedColumn, primary bool) bool {
		return validDuckDBScalarNativeType(column.NativeType) &&
			reflect.DeepEqual(column, ObservedColumn{Name: column.Name, NativeType: column.NativeType, Nullable: !primary})
	}, func(column ObservedColumn) string { return column.Name })
}

func validDuckDBCreateColumns[T any](columns []T, key []string, valid func(T, bool) bool, columnName func(T) string) bool {
	if len(key) == 0 || len(key) > len(columns) {
		return false
	}
	primary := make(map[string]bool, len(key))
	for _, name := range key {
		if primary[name] {
			return false
		}
		primary[name] = true
	}
	names := make(map[string]bool, len(columns))
	for _, column := range columns {
		name := columnName(column)
		folded := foldDuckDBIdentifier(name)
		if names[folded] || !valid(column, primary[name]) {
			return false
		}
		names[folded] = true
		delete(primary, name)
	}
	return len(primary) == 0
}

func duckDBCreateObserved(before, after Baseline, plan Plan) bool {
	if !before.Target.Create || before.DuckDBCatalog != after.DuckDBCatalog ||
		len(plan.Conditions) != 1 {
		return false
	}
	if plan.Conditions[0].DuckDBEnum != nil {
		return duckDBEnumObserved(before, after, plan.Conditions[0])
	}
	if plan.Conditions[0].DuckDBSequence != nil {
		return duckDBSequenceObserved(before, after, plan.Conditions[0])
	}
	draft, ok := DuckDBCreateIntent(plan.Conditions[0])
	return ok && validDuckDBCreateObservationShape(after) && matchesDuckDBCreatedColumns(after, draft)
}

func matchesDuckDBCreatedColumns(after Baseline, draft Draft) bool {
	extended := reflect.DeepEqual(after.Limitations, []string{DuckDBCreateConstraintsRisk})
	if !ValidDuckDBCreateDraft(draft) || extended != (draft.AuthoringVersion == 2) || len(after.Columns) != len(draft.Columns) ||
		!reflect.DeepEqual(after.Keys, DuckDBCreateKeys(draft)) {
		return false
	}
	return reflect.DeepEqual(after.Columns, DuckDBCreateColumns(draft))
}
