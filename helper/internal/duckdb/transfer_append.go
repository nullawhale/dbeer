//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

// No generated values, defaults, triggers, alternate indexes, dependencies or
// custom type coercions participate in this reviewed INSERT. Primary keys are
// read separately in declaration order, including composite keys.
const transferAppendShape = visibleCatalogRelations + `, target AS (
	SELECT * FROM visible_relations WHERE schema_name = ? AND name = ? AND kind = 'table'
)
	SELECT t.has_primary_key
	FROM target t
	WHERE system.main.current_setting('default_collation') = ''
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_types() d
	                  WHERE d.database_name = t.database_name AND NOT d.internal)
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_columns() c
	                  WHERE c.database_oid = t.database_oid AND c.schema_oid = t.schema_oid AND c.table_oid = t.oid
	                    AND (c.column_default IS NOT NULL OR c.is_generated))
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_constraints() k
	                  WHERE k.database_oid = t.database_oid AND k.schema_oid = t.schema_oid AND k.table_oid = t.oid
	                    AND k.constraint_type NOT IN ('PRIMARY KEY','NOT NULL'))
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_triggers() g
	                  WHERE g.database_oid = t.database_oid AND g.schema_oid = t.schema_oid
	                    AND system.main.lower(g.table_name) = system.main.lower(t.name))` +
	reviewedChangeNoSecondaryIndexes + reviewedBigintNoForeignReferencesFilter

type transferAppendState struct {
	target     protocol.DuckDBTransferAppend
	definition transferTargetDefinition
	metadata   [][]any
	rows       []string
	keys       map[string]bool
	bytes      int
}

func (s *transferTarget) appendCatalog(ctx context.Context, schema, table string) (transferAppendState, error) {
	var state transferAppendState
	if schema != "main" || !validTransferName(table) {
		return state, dt.ErrInvalid
	}
	metadata, err := s.tableReadMetadata(ctx, schema, table)
	if err != nil || len(metadata) > protocol.MaxDuckDBTransferTargetColumns {
		return state, dt.ErrAppendShape
	}
	ddl, _ := metadata[0][6].(string)
	if !duckDBPlainScalarDefinition(ddl) {
		return state, dt.ErrAppendShape
	}
	_, shape, err := s.catalogQuery(ctx, transferAppendShape, schema, table)
	if err != nil || len(shape) != 1 || len(shape[0]) != 1 {
		return state, dt.ErrAppendShape
	}
	a := &state.target
	a.Catalog, a.Table = metadata[0][0].(string), table
	a.PrimaryKey = []int{}
	state.metadata = metadata
	for i, row := range metadata {
		native := row[9].(string)
		column := protocol.TransferColumn{SourceIndex: i, Name: row[7].(string), Nullable: row[10].(bool)}
		switch native {
		case "INTEGER", "BIGINT":
			column.Type = "integer"
		case "BOOLEAN":
			column.Type = "boolean"
		case "VARCHAR":
			column.Type = "text"
		case "BLOB":
			column.Type = "binary"
		default:
			if dt.DuckDBScalars(ctx) && protocol.DuckDBTransferKind(native) != "" {
				column.Type = protocol.DuckDBTransferKind(native)
				break
			}
			p, scale, ok := transferDecimal(native)
			if !ok {
				return state, dt.ErrAppendShape
			}
			column.Type, column.Precision, column.Scale = "decimal", p, scale
		}
		a.Columns = append(a.Columns, column)
		a.NativeTypes = append(a.NativeTypes, native)
	}
	_, parts, err := s.catalogQuery(ctx, `SELECT p.column_index::BIGINT, p.position::BIGINT
		FROM system.main.duckdb_constraints() k
		JOIN LATERAL system.main.unnest(k.constraint_column_indexes) WITH ORDINALITY AS p(column_index, position) ON true
		WHERE k.database_name = ? AND k.schema_oid = ? AND k.table_oid = ? AND k.constraint_type = 'PRIMARY KEY'
		ORDER BY p.position LIMIT 17`, a.Catalog, metadata[0][3], metadata[0][5])
	if err != nil || len(parts) > len(metadata) || shape[0][0] != (len(parts) > 0) {
		return state, dt.ErrAppendShape
	}
	for i, part := range parts {
		if len(part) != 2 || part[1] != int64(i+1) {
			return state, dt.ErrAppendShape
		}
		index, ok := part[0].(int64)
		if !ok || index < 0 || index >= int64(len(metadata)) || a.Columns[index].Nullable || slices.Contains(a.PrimaryKey, int(index)) {
			return state, dt.ErrAppendShape
		}
		// Different IEEE representations can compare equal in a SQL key.
		if a.NativeTypes[index] == "FLOAT" || a.NativeTypes[index] == "DOUBLE" {
			return state, dt.ErrAppendShape
		}
		a.PrimaryKey = append(a.PrimaryKey, int(index))
	}
	state.definition, err = makeTransferDefinition(a.Catalog, schema, table, a.Columns, a.NativeTypes)
	return state, err
}

// checkRow receives canonical, losslessly mapped values for both original and
// incoming records. JSON cells distinguish SQL NULL, empty text and bytes.
func (a *transferAppendState) checkRow(row []protocol.CellValue) error {
	if len(row) != len(a.target.Columns) {
		return dt.ErrInvalid
	}
	for i, native := range a.target.NativeTypes {
		if native == "INTEGER" && row[i].Kind != "null" {
			if row[i].Value == nil {
				return dt.ErrInvalid
			}
			if _, err := strconv.ParseInt(*row[i].Value, 10, 32); err != nil {
				return dt.ErrInvalid
			}
		}
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		return dt.ErrInvalid
	}
	if len(a.rows) >= protocol.MaxTransferInputRows || a.bytes+len(encoded) > protocol.MaxDuckDBTransferTargetBytes {
		return dt.ErrAppendLimit
	}
	if len(a.target.PrimaryKey) > 0 {
		key := make([]protocol.CellValue, len(a.target.PrimaryKey))
		for i, position := range a.target.PrimaryKey {
			key[i] = row[position]
		}
		b, err := json.Marshal(key)
		if err != nil {
			return dt.ErrInvalid
		}
		if a.keys[string(b)] {
			return dt.ErrAppendConflict
		}
		a.keys[string(b)] = true
	}
	a.bytes += len(encoded)
	a.rows = append(a.rows, string(encoded))
	return nil
}

func (s *transferTarget) appendSnapshot(ctx context.Context, schema, table string) (transferAppendState, error) {
	var state transferAppendState
	main, wal, err := s.transferRevision()
	if err != nil || wal != (transferFileRevision{}) {
		return state, dt.ErrAppendChanged
	}
	state, err = s.appendCatalog(ctx, schema, table)
	if err != nil {
		return state, err
	}
	state.keys = map[string]bool{}
	err = s.captureTransferRows(ctx, schema, table, state.metadata, state.target.Columns, func(row []protocol.CellValue) error {
		mapped, _, err := dt.MapRow(row, state.target.Columns, "duckdb")
		if err != nil {
			return err
		}
		return state.checkRow(mapped)
	})
	if err != nil {
		return state, err
	}
	after, afterWAL, err := s.transferRevision()
	if err != nil || after != main || afterWAL != wal {
		return state, dt.ErrAppendChanged
	}
	slices.Sort(state.rows)
	state.target.Rows = len(state.rows)
	state.target.Digest = dt.Digest([]any{"duckdb-transfer-append-v1", s.selected, s.resolved, main, schema,
		state.metadata, state.target.PrimaryKey, state.rows})
	if !state.target.Valid() {
		return state, dt.ErrAppendShape
	}
	return state, nil
}

func (s *transferTarget) TransferAppendPreview(ctx context.Context, schema, table string) (dt.AppendReview, error) {
	if s.managedWrites || s.conn.Ptr == nil {
		return dt.AppendReview{}, dt.ErrInvalid
	}
	state, err := s.appendSnapshot(ctx, schema, table)
	if err != nil {
		return dt.AppendReview{}, err
	}
	return dt.AppendReview{Target: state.target, SQL: state.definition.insert, CheckRow: state.checkRow}, nil
}

func (s *transferTarget) TransferAppendApply(ctx context.Context, schema, table, identity string, columns []protocol.TransferColumn,
	read dt.RowReader, progress func(int64)) (dt.Result, error) {
	return s.applyTransferPlan(ctx, schema, table, identity, columns, read, progress, true, nil)
}
