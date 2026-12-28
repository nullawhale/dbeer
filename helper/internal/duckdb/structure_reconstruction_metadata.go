//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"reflect"
	"slices"
	"strings"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

func (s duckDBReconstructionOwner) reconstructionComments(ctx context.Context, table reviewedChangeTable) (*tableedit.DuckDBComments, error) {
	_, rows, err := s.catalogQuery(ctx, `SELECT t.comment,c.comment,c.column_name FROM system.main.duckdb_tables() t
 JOIN system.main.duckdb_columns() c ON t.database_oid=c.database_oid AND t.schema_oid=c.schema_oid AND t.table_oid=c.table_oid
 WHERE t.database_oid=? AND t.schema_oid=? AND t.table_oid=? AND NOT c.internal
 AND COALESCE(system.main.cardinality(t.tags),0)=0
 ORDER BY c.column_index LIMIT 17`, table.databaseOID, table.schemaOID, table.tableOID)
	if err != nil || len(rows) != table.typedCount {
		return nil, tableedit.ErrUnsupported
	}
	comments := &tableedit.DuckDBComments{Columns: make([]*string, len(rows))}
	present := false
	for i, row := range rows {
		if len(row) != 3 || row[2] != table.typedColumns[i].name || row[0] != rows[0][0] {
			return nil, tableedit.ErrUnsupported
		}
		for j, field := range row[:2] {
			if field == nil {
				continue
			}
			text, ok := field.(string)
			if !ok || len(text) > 4096 || strings.ContainsRune(text, 0) {
				return nil, tableedit.ErrUnsupported
			}
			present = true
			if j == 0 {
				comments.Table = &text
			} else {
				comments.Columns[i] = &text
			}
		}
	}
	if !present {
		return nil, nil
	}
	return comments, nil
}

func reconstructionMetadataStatements(target string, columns []tableedit.ObservedColumn, indexes []tableedit.Index, comments *tableedit.DuckDBComments) []reviewedStatement {
	var result []reviewedStatement
	addComment := func(name, value string) {
		result = append(result, reviewedStatement{kind: db.StatementTypeAlter, sql: "COMMENT ON " + name + " IS '" + strings.ReplaceAll(value, "'", "''") + "';"})
	}
	if comments != nil {
		if comments.Table != nil {
			addComment("TABLE "+target, *comments.Table)
		}
		for i, comment := range comments.Columns {
			if comment != nil {
				addComment("COLUMN "+target+"."+quoteCatalogIdentifier(columns[i].Name), *comment)
			}
		}
	}
	for _, index := range indexes {
		operands := make([]string, len(index.Columns))
		if index.Definition != nil {
			terms, _ := tableedit.DuckDBARTTerms(index.Definition, columns)
			operands = renderARTExpressions(terms)
		} else {
			for i, name := range index.Columns {
				operands[i] = quoteCatalogIdentifier(name)
			}
		}
		statement := schemaARTPrefix(index.Unique) + quoteCatalogIdentifier(index.Name) + " ON " + target + " USING ART (" + strings.Join(operands, ", ") + ");"
		result = append(result, reviewedStatement{kind: db.StatementTypeCreate, sql: statement})
	}
	return result
}

func expectedReconstructionMetadata(base tableedit.Baseline, columns []tableedit.ObservedColumn, edits *tableedit.DuckDBColumnProjection, after reviewedReconstructionState) bool {
	indexes, comments, ok := tableedit.DuckDBProjectedMetadata(base, columns, edits)
	return ok && reflect.DeepEqual(comments, after.comments) &&
		slices.EqualFunc(indexes, after.indexes, func(a, b tableedit.Index) bool { return reflect.DeepEqual(a, b) })
}
