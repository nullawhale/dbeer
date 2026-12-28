package tableedit

import (
	"reflect"
	"slices"
)

const DuckDBCreateConstraintsRisk = "Create a persistent table with the reviewed column requirements and ordered constraints. A table without a primary key cannot be edited in the grid."

// A v2 CREATE explicitly authors the optional primary key separately from
// column nullability. A missing key in a v1 draft must still be rejected.
type DuckDBCreateEvidence struct {
	Keys      []KeyEdit
	ParentIDs []string
}

func DuckDBCreateColumns(d Draft) []ObservedColumn {
	columns := make([]ObservedColumn, len(d.Columns))
	for i, c := range d.Columns {
		columns[i] = ObservedColumn{Name: c.Name, NativeType: DuckDBScalarNativeType(c.Type), Nullable: c.Nullable}
		if expr, ok := DuckDBDefaultExpression(c); ok && expr != "" {
			columns[i].DefaultExpression = &expr
		}
		if c.Generated != nil {
			expression := c.Generated.Expression
			columns[i].DuckDBGeneratedExpression = &expression
		}
	}
	return columns
}

func DuckDBCreateKeys(d Draft) []Key {
	keys := make([]Key, len(d.Keys))
	for i, edit := range d.Keys {
		keys[i] = Key{Kind: edit.Kind, Name: edit.Name, Columns: slices.Clone(edit.Columns), Reference: edit.Reference,
			ReferenceColumns: slices.Clone(edit.ReferenceColumns), OnUpdate: edit.OnUpdate, OnDelete: edit.OnDelete}
	}
	return keys
}

func validDuckDBTableDefinition(target Target, columns []ObservedColumn, keys []Key) bool {
	if len(columns) == 0 || len(columns) > DuckDBCreateMaxColumns || keys == nil || !validDuckDBSecondaryKeys(target, columns, keys) {
		return false
	}
	names := make(map[string]bool, len(columns))
	required := make(map[string]bool, len(columns))
	for _, c := range columns {
		folded := foldDuckDBIdentifier(c.Name)
		if names[folded] || !Identifier(c.Name) || !validDuckDBScalarNativeType(c.NativeType) ||
			!reflect.DeepEqual(c, ObservedColumn{Name: c.Name, NativeType: c.NativeType, Nullable: c.Nullable}) {
			return false
		}
		names[folded] = true
		required[c.Name] = !c.Nullable
	}
	if duckDBPrimaryCount(keys) == 1 {
		k := keys[0]
		if !columnsValid(k.Columns) || !reflect.DeepEqual(k, Key{Name: "PRIMARY", Kind: "primary", Columns: k.Columns}) {
			return false
		}
		for _, name := range k.Columns {
			if !required[name] {
				return false
			}
		}
	}
	return true
}

func ValidDuckDBCreateConstraints(d Draft, target Target) bool {
	if d.AuthoringVersion != 2 || len(d.Keys) > DuckDBMaxSecondaryKeys+1 || (d.Keys != nil && len(d.Keys) == 0) ||
		!reflect.DeepEqual(d, Draft{Columns: d.Columns, Keys: d.Keys, AuthoringVersion: 2}) || !d.Valid() {
		return false
	}
	if !duckDBDefinitionKeysValid(d.Columns, DuckDBCreateKeys(d)) {
		return false
	}
	for _, k := range d.Keys {
		if k.Action != "add" {
			return false
		}
	}
	return validDuckDBCreatedDefinition(target, DuckDBCreateColumns(d), DuckDBCreateKeys(d))
}

func DuckDBCreateIntent(condition Condition) (Draft, bool) {
	if condition.Operation.Kind != "create" || condition.DuckDBSequence != nil || condition.DuckDBEnum != nil {
		return Draft{}, false
	}
	d := Draft{Columns: slices.Clone(condition.Columns)}
	if proof := condition.DuckDBCreate; proof != nil {
		if condition.Operation.Key != nil {
			return Draft{}, false
		}
		d.AuthoringVersion = 2
		d.Keys = slices.Clone(proof.Keys)
	} else if key := condition.Operation.Key; key != nil {
		d.Keys = []KeyEdit{*key}
	} else {
		return Draft{}, false
	}
	return d, ValidDuckDBCreateDraft(d)
}
