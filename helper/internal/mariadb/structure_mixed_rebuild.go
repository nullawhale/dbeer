package mariadb

import (
	"errors"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

const mariaDBMixedRebuildMethod = "mariadb-native-mixed-rebuild"
const mariaDBMixedReorderMethod = "mariadb-native-mixed-reorder"

var errMariaDBMixedRebuildScope = errors.New("MariaDB mixed rebuild requires explicitly DYNAMIC InnoDB, a single numeric primary key, complete independent metadata, and ordinary numeric columns with nullable, unindexed utf8mb4 VARCHAR/TEXT or VARBINARY columns.")

func mariaDBMixedRebuildColumn(column sc.Column) bool {
	if !*column.Visible.Value || column.Nullable.Value == nil || !*column.Nullable.Value ||
		(column.Default.Value.Kind != "none" && column.Default.Value.Kind != "sqlNull") {
		return false
	}
	kind := column.Type.Value.Ref.Name
	if kind == "varchar" || kind == "varbinary" {
		modifiers := column.Type.Value.Modifiers.Value
		if modifiers == nil || modifiers.Length == nil || *modifiers.Length < 1 || *modifiers.Length > 255 {
			return false
		}
	}
	switch kind {
	case "varchar", "text":
		return column.Charset.Value != nil && *column.Charset.Value == "utf8mb4" && column.Collation.Value != nil &&
			column.Collation.Value.Schema == "" && mariaDBIndependentCollation(column.Collation.Value.Name)
	case "varbinary":
		return column.Charset.State == "known" && column.Charset.Value == nil &&
			column.Collation.State == "known" && column.Collation.Value == nil
	}
	return false
}

func mariaDBMixedRebuildNativeScope(b tableedit.Baseline, source mariaDBNativeDefinition, payload map[string]sc.Column) bool {
	if len(payload) == 0 {
		return false
	}
	for _, index := range b.Indexes {
		for _, name := range index.Columns {
			if _, found := payload[name]; found {
				return false
			}
		}
	}
	for name, column := range payload {
		if column.Type.Value.Ref.Name == "varbinary" {
			continue
		}
		tokens := source.columnSource[name]
		offset := 2
		if column.Type.Value.Ref.Name == "varchar" {
			offset = 5
		}
		if len(tokens) < offset+5 || !mariaDBNativeWord(tokens[offset], "CHARACTER") || !mariaDBNativeWord(tokens[offset+1], "SET") ||
			!mariaDBNativeWord(tokens[offset+2], "utf8mb4") || !mariaDBNativeWord(tokens[offset+3], "COLLATE") ||
			!mariaDBNativeWord(tokens[offset+4], column.Collation.Value.Name) {
			return false
		}
	}
	return true
}
