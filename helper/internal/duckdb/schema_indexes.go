//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func (s *Session) captureSchemaIndexes(ctx context.Context, args []any, table *sc.Table, expressions bool) error {
	_, rows, err := s.catalogQuery(ctx, `SELECT index_name, is_unique, is_primary, sql,
		comment, COALESCE(system.main.cardinality(tags), 0)::BIGINT
		FROM system.main.duckdb_indexes() WHERE database_name = ? AND schema_oid = ? AND table_oid = ?
		ORDER BY index_name COLLATE "binary" LIMIT 1001`, args...)
	if err != nil || len(rows) == 0 {
		return err
	}
	columns := make(map[string]sc.Ref, len(table.Columns.Items))
	types := make(map[sc.Ref]string, len(table.Columns.Items))
	for _, column := range table.Columns.Items {
		columns[foldCatalogIdentifier(column.Ref.Name)] = column.Ref
		if column.Type.Value != nil {
			types[column.Ref] = column.Type.Value.Ref.Name
		}
	}
	for _, row := range rows {
		name, named := row[0].(string)
		unique, known := row[1].(bool)
		ddl, _ := row[3].(string)
		if !named || !known {
			return sc.ErrInvalid
		}
		keys := schemaARTColumns(table.Ref, name, unique, ddl, columns)
		var terms []tableedit.DuckDBARTTerm
		if len(keys) == 0 && expressions {
			terms = parseARTExpressions(table.Ref, name, unique, ddl, columns)
			for _, term := range terms {
				key := columns[foldCatalogIdentifier(term.Column)]
				if !term.ValidFor(types[key]) {
					keys = nil
					break
				}
				keys = append(keys, key)
			}
		}
		comment, hasComment := row[4].(string)
		if !sc.ValidName(name) || row[2] != false || row[5] != int64(0) || len(keys) == 0 ||
			row[4] != nil && (!hasComment || !schemaCommentValid(comment)) {
			table.Indexes.Complete, table.Indexes.State, table.Indexes.Code = false, "unsupported", "duckdbIndexScope"
			continue
		}
		index := schemaARTIndex(table.Ref, name, unique, keys)
		for i, term := range terms {
			if term.Function != "" {
				index.Keys.Items[i].Options.Items = []sc.Option{{Name: "duckDBFunction", Value: term.Function}}
			}
		}
		if hasComment {
			index.Options.Items = append(index.Options.Items, sc.Option{Name: "comment", Value: comment})
		}
		table.Indexes.Items = append(table.Indexes.Items, index)
	}
	return nil
}

// DuckDB 2.0.0 omits USING only for ART and wraps every non-column term
// in parentheses. Match the entire native statement, resolve identifiers
// to catalog columns and never copy the stored SQL into the bundle.
func schemaARTBody(table sc.Ref, name string, unique bool, ddl string) string {
	rest, ok := strings.CutPrefix(ddl, schemaARTPrefix(unique))
	if !ok {
		return ""
	}
	index, rest := schemaARTIdentifier(rest)
	rest, ok = strings.CutPrefix(rest, " ON ")
	if !ok || index != name {
		return ""
	}
	relation, rest := schemaARTIdentifier(rest)
	if strings.HasPrefix(rest, ".") {
		if foldCatalogIdentifier(relation) != foldCatalogIdentifier(table.Schema) {
			return ""
		}
		relation, rest = schemaARTIdentifier(rest[1:])
	} else if table.Schema != "main" {
		return ""
	}
	rest, ok = strings.CutPrefix(rest, "(")
	if !ok || foldCatalogIdentifier(relation) != foldCatalogIdentifier(table.Name) {
		return ""
	}
	return rest
}

func schemaARTColumns(table sc.Ref, name string, unique bool, ddl string, columns map[string]sc.Ref) []sc.Ref {
	rest := schemaARTBody(table, name, unique, ddl)
	if rest == "" {
		return nil
	}
	var ok bool
	var keys []sc.Ref
	seen := map[sc.Ref]bool{}
	for {
		column, tail := schemaARTIdentifier(rest)
		ref, exists := columns[foldCatalogIdentifier(column)]
		if !exists || seen[ref] {
			return nil
		}
		seen[ref] = true
		keys = append(keys, ref)
		if tail == ");" {
			return keys
		}
		rest, ok = strings.CutPrefix(tail, ", ")
		if !ok {
			return nil
		}
	}
}

func schemaARTIdentifier(text string) (string, string) {
	if !strings.HasPrefix(text, `"`) {
		if len(text) == 0 || text[0] == '$' || text[0] >= '0' && text[0] <= '9' {
			return "", ""
		}
		i := 0
		for i < len(text) && schemaDDLWordByte(text[i]) {
			i++
		}
		return text[:i], text[i:]
	}
	for i := 1; i < len(text); i++ {
		if text[i] == '"' {
			if i+1 == len(text) || text[i+1] != '"' {
				return strings.ReplaceAll(text[1:i], `""`, `"`), text[i+1:]
			}
			i++
		}
	}
	return "", ""
}
