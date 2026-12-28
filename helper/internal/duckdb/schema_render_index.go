package duckdb

import (
	"reflect"
	"strings"

	"dbeer/helper/internal/duckdb/schemadraft"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func schemaARTIndex(table sc.Ref, name string, unique bool, columns []sc.Ref) sc.Index {
	return schemadraft.Index(table, name, unique, columns)
}

func schemaARTPrefix(unique bool) string {
	if unique {
		return "CREATE UNIQUE INDEX "
	}
	return "CREATE INDEX "
}

// DuckDB also uses ART to enforce primary and unique keys. INTERVAL
// is reproducible as a stored value but has no native ART encoding.
func schemaARTColumnType(native string) bool {
	return native != "" && native != "INTERVAL"
}

func capturedARTIndexSQL(table sc.Ref, qualified string, index sc.Index, columns map[sc.Ref]string) string {
	if !sc.ValidName(index.Ref.Name) || index.Unique.Value == nil || len(index.Keys.Items) == 0 || len(index.Keys.Items) > len(columns) {
		return ""
	}
	keys := make([]sc.Ref, len(index.Keys.Items))
	names := make([]string, len(keys))
	seen := map[sc.Ref]bool{}
	for i, key := range index.Keys.Items {
		column := key.Column.Value
		if column == nil || !schemaARTColumnType(columns[*column]) || seen[*column] {
			return ""
		}
		seen[*column] = true
		keys[i], names[i] = *column, quoteSchemaPart(column.Name)
	}
	unique := *index.Unique.Value
	expected := schemaARTIndex(table, index.Ref.Name, unique, keys)
	for i, key := range index.Keys.Items {
		if len(key.Options.Items) == 1 {
			option := key.Options.Items[0]
			term := tableedit.DuckDBARTTerm{Column: keys[i].Name, Function: option.Value}
			if option.Name != "duckDBFunction" || option.Value == "" || !term.ValidFor(columns[keys[i]]) {
				return ""
			}
			expected.Keys.Items[i].Options.Items = []sc.Option{option}
			names[i] = "(system.main." + term.Function + "(" + names[i] + "))"
		}
	}
	name := quoteSchemaPart(index.Ref.Name)
	comment := ""
	if len(index.Options.Items) == 1 {
		option := index.Options.Items[0]
		if option.Name != "comment" || !schemaCommentValid(option.Value) {
			return ""
		}
		expected.Options.Items = append(expected.Options.Items, option)
		comment = "COMMENT ON INDEX " + quoteSchemaPart(table.Schema) + "." + name + " IS '" + strings.ReplaceAll(option.Value, "'", "''") + "';\n"
	}
	if !reflect.DeepEqual(index, expected) {
		return ""
	}
	return schemaARTPrefix(unique) + name + " ON " + qualified + " (" + strings.Join(names, ", ") + ");\n" + comment
}

// Derive the same typed facts for durable inspections and SQL-only review.
// The catalog definition itself is never an input to an execution request.
func schemaARTDefinition(index sc.Index, columns []tableedit.ObservedColumn) (tableedit.Index, bool) {
	if index.Unique.Value == nil || len(index.Options.Items) != 0 || !tableedit.Identifier(index.Ref.Name) || len(index.Keys.Items) == 0 {
		return tableedit.Index{}, false
	}
	item := tableedit.Index{Name: index.Ref.Name, Unique: *index.Unique.Value}
	var terms []tableedit.DuckDBARTTerm
	for _, key := range index.Keys.Items {
		if key.Column.Value == nil || len(key.Options.Items) > 1 {
			return tableedit.Index{}, false
		}
		term := tableedit.DuckDBARTTerm{Column: key.Column.Value.Name}
		if len(key.Options.Items) > 0 {
			if option := key.Options.Items[0]; option.Name != "duckDBFunction" || option.Value == "" {
				return tableedit.Index{}, false
			} else {
				term.Function = option.Value
			}
		}
		terms = append(terms, term)
		item.Columns = append(item.Columns, term.Column)
	}
	item.Definition = tableedit.DuckDBARTDefinition(terms)
	return item, tableedit.ValidDuckDBARTIndex(item, columns)
}
