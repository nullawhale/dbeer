//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"

	"dbeer/helper/internal/tableedit"
)

var errReconstructionParent = errors.New("Choose a complete primary or unique key of a table in main with matching column types and key order.")

// DuckDB stores DDL spellings for the referenced names. Resolve the real
// identifiers and bind the parent OID, never infer a key from its display name.
const reconstructionKeysSQL = `SELECT k.constraint_type, k.constraint_index::BIGINT,
	system.main.len(k.constraint_column_indexes)::BIGINT, part.position::BIGINT, sc.column_name,
	t.table_name, t.table_oid::BIGINT, tc.column_name, system.main.len(k.referenced_column_names)::BIGINT
	FROM system.main.duckdb_constraints() k
` + catalogKeyColumnJoins + `
	WHERE k.database_oid = ? AND k.schema_oid = ? AND k.table_oid = ?
	  AND k.constraint_type IN ('UNIQUE', 'FOREIGN KEY')
	ORDER BY k.constraint_index, part.position LIMIT 257`

func (s duckDBReconstructionOwner) reconstructionKeys(ctx context.Context, table *reviewedChangeTable) ([]tableedit.Key, error) {
	_, rows, err := s.catalogQuery(ctx, reconstructionKeysSQL, table.databaseOID, table.schemaOID, table.tableOID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if len(rows) > tableedit.DuckDBMaxSecondaryKeys*tableedit.DuckDBCreateMaxColumns {
		return nil, tableedit.ErrUnsupported
	}
	var parents []int64
	var keys []tableedit.Key
	counts := make(map[string]int)
	for len(rows) > 0 {
		head := rows[0]
		id, indexed := head[1].(int64)
		count, sized := head[2].(int64)
		if !indexed || !sized || count < 1 || count > int64(table.typedCount) || count > int64(len(rows)) || len(keys) >= tableedit.DuckDBMaxSecondaryKeys {
			return nil, tableedit.ErrUnsupported
		}
		key := tableedit.Key{Kind: "unique"}
		if head[0] == "FOREIGN KEY" {
			parent, found := head[5].(string)
			oid, identified := head[6].(int64)
			if !found || !identified || head[8] != count {
				return nil, tableedit.ErrUnsupported
			}
			parents = append(parents, oid)
			key.Kind, key.OnUpdate, key.OnDelete = "foreign", "NO ACTION", "NO ACTION"
			key.Reference = &tableedit.Target{Schema: "main", Table: parent}
		} else if head[0] != "UNIQUE" {
			return nil, tableedit.ErrUnsupported
		}
		counts[key.Kind]++
		key.Name = tableedit.DuckDBKeyName(key.Kind, counts[key.Kind])
		for i, row := range rows[:count] {
			source, ok := row[4].(string)
			if row[0] != head[0] || row[1] != id || row[2] != count || row[3] != int64(i+1) || !ok {
				return nil, tableedit.ErrUnsupported
			}
			key.Columns = append(key.Columns, source)
			if key.Kind == "foreign" {
				parentColumn, ok := row[7].(string)
				if !ok || row[5] != head[5] || row[6] != head[6] || row[8] != count {
					return nil, tableedit.ErrUnsupported
				}
				key.ReferenceColumns = append(key.ReferenceColumns, parentColumn)
			}
		}
		keys = append(keys, key)
		rows = rows[count:]
	}
	// constraint_index is global to the scan. Use it for ordering, never
	// for identity: unrelated tables may move it between two observations.
	table.identity = tableedit.Fingerprint([]any{table.identity, keys, parents})
	return keys, nil
}

const reconstructionParentSQL = `SELECT t.database_oid::BIGINT, t.schema_oid::BIGINT, t.table_oid::BIGINT,
	k.constraint_type, k.constraint_index::BIGINT, p.position::BIGINT, c.column_name, c.data_type, t.sql
	FROM system.main.duckdb_tables() t
	JOIN system.main.duckdb_constraints() k ON k.database_oid=t.database_oid AND k.schema_oid=t.schema_oid AND k.table_oid=t.table_oid
	CROSS JOIN LATERAL system.main.unnest(k.constraint_column_indexes) WITH ORDINALITY AS p(column_index, position)
	JOIN system.main.duckdb_columns() c ON c.database_oid=t.database_oid AND c.schema_oid=t.schema_oid
	    AND c.table_oid=t.table_oid AND c.column_index=p.column_index+1 AND NOT c.internal
	WHERE t.database_name=? AND t.schema_name='main' AND t.table_name=? AND NOT t.temporary AND NOT t.internal
	  AND k.constraint_type IN ('PRIMARY KEY','UNIQUE') AND system.main.len(k.constraint_column_indexes)=?
	ORDER BY k.constraint_index, p.position LIMIT 273`

func (s duckDBReconstructionOwner) reconstructionParentProof(ctx context.Context, child tableedit.Baseline, key tableedit.KeyEdit) string {
	n := len(key.Columns)
	if key.Reference == nil || n == 0 || len(key.ReferenceColumns) != n {
		return ""
	}
	_, rows, err := s.catalogQuery(ctx, reconstructionParentSQL, child.DuckDBCatalog, key.Reference.Table, int64(n))
	if err != nil || len(rows) == 0 || len(rows)%n != 0 || len(rows) > 272 || !s.sameFile() {
		return ""
	}
	types := make(map[string]string, len(child.Columns))
	for _, column := range child.Columns {
		types[column.Name] = column.NativeType
	}
	for len(rows) > 0 {
		head := rows[0]
		ddl, hasDDL := head[8].(string)
		matches := hasDDL && duckDBPlainScalarDefinition(ddl)
		for i, row := range rows[:n] {
			if row[0] != head[0] || row[1] != head[1] || row[2] != head[2] || row[3] != head[3] || row[4] != head[4] ||
				row[5] != int64(i+1) || row[6] != key.ReferenceColumns[i] || row[7] != types[key.Columns[i]] {
				matches = false
			}
		}
		if matches {
			return tableedit.Fingerprint([]any{head[:4], ddl, key.ReferenceColumns, key.Columns})
		}
		rows = rows[n:]
	}
	return ""
}
