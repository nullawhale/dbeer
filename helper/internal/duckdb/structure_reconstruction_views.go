//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"slices"
	"strings"

	"dbeer/helper/internal/tableedit"
)

// This inventory is deliberately narrower than DuckDB's set of valid views.
// Resolve only named columns on physical main tables. Do not query a view or
// execute any expression from its stored SQL to establish eligibility.
func (s duckDBReconstructionOwner) reconstructionViews(ctx context.Context) ([]tableedit.DuckDBReconstructionView, error) {
	views, _, err := s.reconstructionViewEvidence(ctx)
	return views, err
}

// Native view IDs belong only to the live review. A disconnected draft or
// evidence report compares the stable name, definition, annotations and types.
func (s duckDBReconstructionOwner) reconstructionViewEvidence(ctx context.Context) ([]tableedit.DuckDBReconstructionView, []int64, error) {
	_, rows, err := s.catalogQuery(ctx, `SELECT v.view_name,v.sql,v.comment,v.view_oid::BIGINT,
        v.schema_name='main' AND NOT v.temporary AND system.main.cardinality(v.tags)=0
        FROM system.main.duckdb_views() v WHERE v.database_name=system.main.current_database() AND NOT v.internal
        ORDER BY v.view_name COLLATE "binary" LIMIT 17`)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) > 16 {
		return nil, nil, tableedit.ErrUnsupported
	}
	var views []tableedit.DuckDBReconstructionView
	var ids []int64
	for _, row := range rows {
		if len(row) != 5 || row[4] != true {
			return nil, nil, tableedit.ErrUnsupported
		}
		sql, known := row[1].(string)
		view, ok := logicalViewDefinition(sql)
		id, identified := row[3].(int64)
		comment, valid := logicalComment(row[2])
		if !known || !ok || row[0] != view.Name || view.All || len(view.Columns) == 0 || len(view.Columns) > tableedit.DuckDBCreateMaxColumns ||
			!identified || id <= 0 || !valid || comment != nil && !schemaCommentValid(*comment) {
			return nil, nil, tableedit.ErrUnsupported
		}
		// Compare catalog types and exact aliases in projection order. Use a
		// typed list of names as data, never fragments of a view definition.
		var inputs []string
		var placeholders []string
		var args []any
		for i, col := range view.Columns {
			if slices.Contains(inputs, col.Column) {
				return nil, nil, tableedit.ErrUnsupported
			}
			inputs = append(inputs, col.Column)
			placeholders = append(placeholders, "(?::BIGINT,?::VARCHAR)")
			args = append(args, int64(i+1), col.Column)
		}
		args = append(args, view.Table, id)
		_, columns, err := s.catalogQuery(ctx, `WITH projection(ord,col) AS (VALUES `+strings.Join(placeholders, ",")+`)
        SELECT p.col,v.column_name,v.data_type
        FROM projection p
        JOIN system.main.duckdb_tables() t ON t.database_name=system.main.current_database()
            AND t.schema_name='main' AND t.table_name=? AND NOT t.temporary AND NOT t.internal
        JOIN system.main.duckdb_columns() c ON c.database_oid=t.database_oid AND c.schema_oid=t.schema_oid
            AND c.table_oid=t.table_oid AND c.column_name=p.col AND NOT c.is_generated AND NOT c.internal
        JOIN system.main.duckdb_columns() v ON v.database_oid=t.database_oid AND v.schema_oid=t.schema_oid
            AND v.table_oid=? AND v.column_index=p.ord AND v.data_type=c.data_type AND v.comment IS NULL
        ORDER BY p.ord LIMIT 17`, args...)
		if err != nil {
			return nil, nil, err
		}
		if len(columns) != len(view.Columns) {
			return nil, nil, tableedit.ErrUnsupported
		}
		for i, c := range columns {
			alias := view.Columns[i].Alias
			if alias == "" {
				alias = inputs[i]
			}
			if len(c) != 3 || c[0] != inputs[i] || c[1] != alias || c[2] == nil {
				return nil, nil, tableedit.ErrUnsupported
			}
		}
		ids = append(ids, id)
		views = append(views, tableedit.DuckDBReconstructionView{Name: view.Name, Table: view.Table, Columns: inputs,
			DefinitionDigest: tableedit.Fingerprint([]any{"duckdb-reconstruction-projection-v1", row[:3], columns})})
	}
	return views, ids, nil
}
