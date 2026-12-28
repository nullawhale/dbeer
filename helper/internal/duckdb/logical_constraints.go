//go:build cgo && darwin && arm64

package duckdb

import (
	"slices"
	"strings"

	"dbeer/helper/internal/protocol"
)

// Foreign keys carry the ordered source and destination columns, never SQL
// from the package. All members belong to the same main schema.
type logicalForeignKey struct {
	Columns          []string `json:"columns"`
	ReferenceTable   string   `json:"referenceTable"`
	ReferenceColumns []string `json:"referenceColumns"`
}

func (table logicalTable) logicalVersion() int {
	if slices.ContainsFunc(table.Columns, logicalColumn.extended) {
		return logicalVersion4
	}
	if table.Keyless || len(table.UniqueKeys) != 0 || len(table.ForeignKeys) != 0 || len(table.Indexes) != 0 || table.Comment != nil ||
		slices.ContainsFunc(table.Columns, func(column logicalColumn) bool {
			return column.Comment != nil || !protocol.DuckDBChangeNativeType(column.Type)
		}) {
		return logicalVersion3
	}
	if !table.legacyShape() {
		return logicalVersion2
	}
	return logicalVersion1
}

// Only admit types whose Parquet representation round trips with the same
// native type. The restore worker builds its column definitions from this set.
func logicalColumnType(native string) bool {
	switch native {
	case "TINYINT", "SMALLINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT",
		"DATE", "TIME", "TIMESTAMP", "TIMESTAMP_NS", "UUID", "FLOAT", "DOUBLE", "TIMESTAMP WITH TIME ZONE", "ENUM":
		return true
	}
	return protocol.DuckDBChangeNativeType(native)
}

func (table logicalTable) keyTypes(columns []string) ([]string, bool) {
	if len(columns) == 0 || len(columns) > len(table.Columns) {
		return nil, false
	}
	types := make([]string, len(columns))
	for i, name := range columns {
		index := slices.IndexFunc(table.Columns, func(column logicalColumn) bool { return column.Name == name })
		if index < 0 || slices.Contains(columns[:i], name) {
			return nil, false
		}
		types[i] = table.Columns[index].Type
	}
	return types, true
}

func (table logicalTable) hasKey(columns []string) bool {
	return slices.Equal(table.keyColumns(), columns) || slices.ContainsFunc(table.UniqueKeys, func(key []string) bool {
		return slices.Equal(key, columns)
	})
}

// Keep the manifest and review in lexical order. Create and load parents
// first, both for the portable scripts and for the private restore worker.
func logicalLoadOrder(tables []logicalTable) ([]logicalTable, error) {
	byName := make(map[string]logicalTable, len(tables))
	indexes := make(map[string]bool)
	for _, table := range tables {
		if _, exists := byName[table.Name]; exists || len(table.UniqueKeys)+len(table.ForeignKeys) > logicalMaxColumns || !table.validMetadata(indexes) {
			return nil, errLogicalScope
		}
		for i, key := range table.UniqueKeys {
			if _, ok := table.keyTypes(key); !ok || slices.Equal(table.keyColumns(), key) ||
				slices.ContainsFunc(table.UniqueKeys[:i], func(previous []string) bool { return slices.Equal(previous, key) }) {
				return nil, errLogicalScope
			}
		}
		byName[table.Name] = table
	}
	loaded := make(map[string]bool, len(tables))
	ordered := make([]logicalTable, 0, len(tables))
	for len(ordered) < len(tables) {
		before := len(ordered)
		for _, table := range tables {
			if loaded[table.Name] {
				continue
			}
			ready := true
			for i, key := range table.ForeignKeys {
				if !loaded[key.ReferenceTable] {
					ready = false
					break
				}
				parent := byName[key.ReferenceTable]
				localTypes, localOK := table.keyTypes(key.Columns)
				parentTypes, parentOK := parent.keyTypes(key.ReferenceColumns)
				if !localOK || !parentOK || !slices.Equal(localTypes, parentTypes) || !parent.hasKey(key.ReferenceColumns) ||
					slices.ContainsFunc(table.ForeignKeys[:i], func(previous logicalForeignKey) bool {
						return previous.ReferenceTable == key.ReferenceTable && slices.Equal(previous.Columns, key.Columns) &&
							slices.Equal(previous.ReferenceColumns, key.ReferenceColumns)
					}) {
					return nil, errLogicalScope
				}
			}
			if ready {
				loaded[table.Name] = true
				ordered = append(ordered, table)
			}
		}
		if len(ordered) == before {
			// A missing parent, self-reference or cycle cannot be loaded
			// independently of the order of the rows in a Parquet file.
			return nil, errLogicalScope
		}
	}
	return ordered, nil
}

func logicalKeySQL(names []string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = quoteCatalogIdentifier(name)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}
