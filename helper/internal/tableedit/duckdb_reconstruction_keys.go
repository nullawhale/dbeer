package tableedit

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// DuckDB derives constraint names itself. Address each reviewed constraint by
// its ordinal within its kind on the frozen baseline. Never emit this label as
// an identifier in SQL. Removing a key renumbers the remaining observations.
const DuckDBMaxSecondaryKeys = 16

func DuckDBKeyName(kind string, position int) string {
	name := strings.ToUpper(kind)
	if position > 1 {
		name += " " + strconv.Itoa(position)
	}
	return name
}

func DuckDBReconstructionKey(d Draft) *KeyEdit {
	if len(d.Columns) != 0 || len(d.Keys) != 1 || !d.Valid() ||
		!reflect.DeepEqual(d, Draft{Columns: d.Columns, Keys: d.Keys, AllowDestructive: true}) {
		return nil
	}
	key := d.Keys[0]
	if key.Kind == "primary" {
		if key.Name != "PRIMARY" || len(key.Columns) > DuckDBCreateMaxColumns ||
			key.Action == "drop" && key.Columns != nil ||
			!reflect.DeepEqual(key, KeyEdit{Action: key.Action, Name: "PRIMARY", Kind: "primary", Columns: key.Columns}) {
			return nil
		}
		return &key
	}
	if key.Kind != "unique" && key.Kind != "foreign" {
		return nil
	}
	position := 1
	if _, suffix, found := strings.Cut(key.Name, " "); found {
		position, _ = strconv.Atoi(suffix)
	}
	if position < 1 || position > DuckDBMaxSecondaryKeys || key.Name != DuckDBKeyName(key.Kind, position) ||
		key.Action == "add" && position != 1 {
		return nil
	}
	if key.Action == "drop" {
		if !reflect.DeepEqual(key, KeyEdit{Action: "drop", Kind: key.Kind, Name: key.Name}) {
			return nil
		}
		return &key
	}
	if len(key.Columns) > DuckDBCreateMaxColumns {
		return nil
	}
	if key.Kind == "foreign" {
		if key.Reference == nil || key.Reference.Schema != "main" || key.OnUpdate != "NO ACTION" || key.OnDelete != "NO ACTION" {
			return nil
		}
	} else if !reflect.DeepEqual(key, KeyEdit{Action: key.Action, Kind: "unique", Name: key.Name, Columns: key.Columns}) {
		return nil
	}
	return &key
}

func DuckDBReconstructionForeignKey(d Draft) *KeyEdit {
	if key := DuckDBReconstructionKey(d); key != nil && key.Kind == "foreign" {
		return key
	}
	return nil
}

func duckDBKeyEdit(key Key) KeyEdit {
	return KeyEdit{Action: "add", Kind: key.Kind, Name: DuckDBKeyName(key.Kind, 1),
		Columns: key.Columns, Reference: key.Reference, ReferenceColumns: key.ReferenceColumns,
		OnUpdate: key.OnUpdate, OnDelete: key.OnDelete}
}

func DuckDBExistingForeignKey(base Baseline) *KeyEdit {
	if len(base.Keys) != 2 || base.Keys[1].Kind != "foreign" {
		return nil
	}
	edit := duckDBKeyEdit(base.Keys[1])
	return &edit
}

func DuckDBReconstructionKeyOperation(key KeyEdit) string {
	switch key.Kind {
	case "primary":
		switch key.Action {
		case "add":
			return "duckdbAddPrimaryKey"
		case "drop":
			return "duckdbDropPrimaryKey"
		case "replace":
			return "duckdbReplacePrimaryKey"
		}
	case "foreign":
		switch key.Action {
		case "add":
			return "duckdbAddForeignKey"
		case "drop":
			return "duckdbDropForeignKey"
		case "replace":
			return "duckdbReplaceForeignKey"
		}
	case "unique":
		switch key.Action {
		case "add":
			return "duckdbAddUniqueKey"
		case "drop":
			return "duckdbDropUniqueKey"
		case "replace":
			return "duckdbReplaceUniqueKey"
		}
	}
	return ""
}

func duckDBPrimaryCount(keys []Key) int {
	if len(keys) > 0 && keys[0].Kind == "primary" {
		return 1
	}
	return 0
}

func validDuckDBSecondaryKeys(target Target, columns []ObservedColumn, keys []Key) bool {
	start := duckDBPrimaryCount(keys)
	if keys == nil || len(keys) > start+DuckDBMaxSecondaryKeys {
		return false
	}
	counts := make(map[string]int)
	for i, key := range keys[start:] {
		counts[key.Kind]++
		edit := duckDBKeyEdit(key)
		if key.Supported || key.Kind == "primary" || key.Name != DuckDBKeyName(key.Kind, counts[key.Kind]) ||
			DuckDBReconstructionKey(Draft{Keys: []KeyEdit{edit}, AllowDestructive: true}) == nil ||
			key.Kind == "unique" && start == 1 && slices.Equal(key.Columns, keys[0].Columns) ||
			key.Reference != nil && foldDuckDBIdentifier(key.Reference.Table) == foldDuckDBIdentifier(target.Table) {
			return false
		}
		for _, name := range key.Columns {
			if !slices.ContainsFunc(columns, func(c ObservedColumn) bool { return c.Name == name }) {
				return false
			}
		}
		for _, previous := range keys[start : i+start] {
			if reflect.DeepEqual(duckDBKeyEdit(previous), edit) {
				return false
			}
		}
	}
	return true
}

// Return nil for a missing, duplicate or unchanged mapping. No edit may
// implicitly remove a different key from the original definition.
func DuckDBReconstructionKeys(base Baseline, edit *KeyEdit) []Key {
	keys := slices.Clone(base.Keys)
	if edit == nil {
		return keys
	}
	if keys == nil || DuckDBReconstructionKey(Draft{Keys: []KeyEdit{*edit}, AllowDestructive: true}) == nil {
		return nil
	}
	replacement := Key{Kind: edit.Kind, Name: edit.Name, Columns: edit.Columns, Reference: edit.Reference,
		ReferenceColumns: edit.ReferenceColumns, OnUpdate: edit.OnUpdate, OnDelete: edit.OnDelete}
	if edit.Kind == "primary" {
		present := duckDBPrimaryCount(keys) == 1
		if present == (edit.Action == "add") || present && reflect.DeepEqual(keys[0], replacement) {
			return nil
		}
		for _, name := range edit.Columns {
			if !slices.ContainsFunc(base.Columns, func(c ObservedColumn) bool { return c.Name == name && !c.Nullable }) {
				return nil
			}
		}
		switch edit.Action {
		case "add":
			keys = slices.Insert(keys, 0, replacement)
		case "drop":
			keys = slices.Delete(keys, 0, 1)
		case "replace":
			keys[0] = replacement
		}
	} else if edit.Action == "add" {
		keys = append(keys, replacement)
	} else {
		index := slices.IndexFunc(keys, func(key Key) bool { return key.Kind == edit.Kind && key.Name == edit.Name })
		if index < duckDBPrimaryCount(keys) || reflect.DeepEqual(keys[index], replacement) {
			return nil
		}
		if edit.Action == "drop" {
			keys = slices.Delete(keys, index, index+1)
		} else {
			keys[index] = replacement
		}
	}
	counts := make(map[string]int)
	for i := duckDBPrimaryCount(keys); i < len(keys); i++ {
		counts[keys[i].Kind]++
		keys[i].Name = DuckDBKeyName(keys[i].Kind, counts[keys[i].Kind])
	}
	if !validDuckDBCreatedDefinition(base.Target, base.Columns, keys) {
		return nil
	}
	return keys
}
