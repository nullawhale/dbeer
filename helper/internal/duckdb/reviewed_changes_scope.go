//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
)

const reviewedBigintTableColumns = visibleCatalogRelations + `, target AS (
	SELECT * FROM visible_relations WHERE schema_name = ? AND name = ? AND kind = 'table' AND has_primary_key
), target_constraints AS (
    SELECT k.constraint_type, k.constraint_column_indexes
	FROM system.main.duckdb_constraints() k JOIN target t
	  ON k.database_oid = t.database_oid AND k.schema_oid = t.schema_oid AND k.table_oid = t.oid
), primary_column AS (
    SELECT system.main.array_extract(constraint_column_indexes, 1) AS ordinal
	FROM target_constraints
    WHERE constraint_type = 'PRIMARY KEY' AND system.main.len(constraint_column_indexes) = 1
)
	SELECT t.database_name, t.database_oid, t.schema_name, t.schema_oid, t.name, t.oid, t.sql,
	       c.column_name, c.data_type, c.is_nullable, c.column_default IS NULL AND NOT c.is_generated,
           c.column_index - 1 = p.ordinal
	FROM target t JOIN system.main.duckdb_columns() c
	  ON c.database_oid = t.database_oid AND c.schema_oid = t.schema_oid AND c.table_oid = t.oid
	CROSS JOIN primary_column p
	WHERE NOT c.internal`

const reviewedBigintNoForeignReferencesFilter = `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_constraints() k
	                  WHERE k.database_oid = t.database_oid AND k.schema_oid = t.schema_oid
	                    AND k.constraint_type = 'FOREIGN KEY'
	                    AND system.main.lower(k.referenced_table) = system.main.lower(t.name))`

const reviewedBigintNoForeignReferences = reviewedBigintNoForeignReferencesFilter + ` ORDER BY c.column_index LIMIT 3`

const reviewedChangeShape = reviewedBigintTableColumns + `
	  AND NOT EXISTS (SELECT 1 FROM target_constraints k
	                  WHERE k.constraint_type <> 'PRIMARY KEY' AND NOT
                      (k.constraint_type = 'NOT NULL' AND system.main.len(k.constraint_column_indexes) = 1
                       AND system.main.array_extract(k.constraint_column_indexes, 1) = p.ordinal))
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_indexes() i
	                  WHERE i.database_oid = t.database_oid AND i.schema_oid = t.schema_oid AND i.table_oid = t.oid)` + reviewedBigintNoForeignReferences

var errReviewedChangeShape = errors.New("This DuckDB table is outside the reviewed two-column BIGINT edit scope.")

type reviewedChangeTable struct {
	target                           reviewedWriteTarget
	columns                          [2]string
	key                              int
	identity                         string
	databaseOID, schemaOID, tableOID int64
}

func validReviewedChangeName(name string) bool {
	return len(name) > 0 && len(name) <= 256 && utf8.ValidString(name)
}

func (s *Session) reviewedChangeTable(ctx context.Context, schema, table string) (reviewedChangeTable, error) {
	return s.reviewedBigintTable(ctx, schema, table, reviewedChangeShape, true)
}

func (s *Session) reviewedBigintTable(ctx context.Context, schema, table, shape string, nullableValue bool) (reviewedChangeTable, error) {
	return s.reviewedPayloadTable(ctx, schema, table, shape, "BIGINT", nullableValue)
}

func (s *Session) reviewedPayloadTable(ctx context.Context, schema, table, shape, payloadType string, nullableValue bool) (reviewedChangeTable, error) {
	return s.reviewedPayloadTableWithAppend(ctx, schema, table, shape, payloadType, nullableValue, "")
}

func (s *Session) reviewedPayloadTableWithAppend(ctx context.Context, schema, table, shape, payloadType string, nullableValue bool, appended string) (reviewedChangeTable, error) {
	var proof reviewedChangeTable
	if !s.SupportsReviewedChanges() || !validReviewedChangeName(schema) || !validReviewedChangeName(table) {
		return proof, errReviewedChangeShape
	}
	_, rows, err := s.catalogQuery(ctx, shape, schema, table)
	if err != nil {
		return proof, err
	}
	count := 2
	if appended != "" {
		count = 3
	}
	if len(rows) != count {
		return proof, errReviewedChangeShape
	}
	for _, row := range rows {
		if len(row) != 12 {
			return proof, errReviewedChangeShape
		}
		for i, field := range row[:7] {
			if field != rows[0][i] {
				return proof, errReviewedChangeShape
			}
		}
	}
	a := rows[0]
	if appended != "" {
		column := rows[2]
		if column[7] != appended || column[8] != "BIGINT" || column[9] != true || column[10] != true || column[11] != false {
			return proof, errReviewedChangeShape
		}
	}
	catalog, ok := a[0].(string)
	databaseOID, hasDatabase := a[1].(int64)
	schemaOID, hasSchema := a[3].(int64)
	tableOID, hasTable := a[5].(int64)
	if !ok || !hasDatabase || !hasSchema || !hasTable || a[2] != schema || a[4] != table || a[6] == nil {
		return proof, errReviewedChangeShape
	}
	proof.databaseOID, proof.schemaOID, proof.tableOID = databaseOID, schemaOID, tableOID
	proof.key = -1
	for i, row := range rows[:2] {
		name, ok := row[7].(string)
		isKey, keyKnown := row[11].(bool)
		expectedType := payloadType
		if isKey {
			expectedType = "BIGINT"
		}
		if !ok || !validReviewedChangeName(name) || row[8] != expectedType || row[9] != (nullableValue && !isKey) || row[10] != true || !keyKnown {
			return proof, errReviewedChangeShape
		}
		proof.columns[i] = name
		if isKey {
			if proof.key >= 0 {
				return proof, errReviewedChangeShape
			}
			proof.key = i
		}
	}
	if proof.key < 0 {
		return proof, errReviewedChangeShape
	}
	proof.target = reviewedWriteTarget{catalog, schema, table, proof.columns[proof.key], proof.columns[1-proof.key]}
	if !validReviewedWriteTarget(proof.target) {
		return proof, errReviewedChangeShape
	}
	// a[:7] holds the selected native database/schema/table OIDs and definition.
	// The file-instance nonce prevents a catalog reload from reusing old OIDs.
	bound, err := json.Marshal([]any{"duckdb-reviewed-source-v1", s.managedChangesIdentity,
		s.identity.device, s.identity.inode, a[:7], proof.columns, proof.key})
	if err != nil {
		return proof, errReviewedChangeShape
	}
	digest := sha256.Sum256(bound)
	proof.identity = hex.EncodeToString(digest[:])
	return proof, nil
}

func (t reviewedChangeTable) source(result []protocol.Column) *protocol.ResultSource {
	if len(result) != 2 {
		return nil
	}
	source := &protocol.ResultSource{Schema: t.target.Schema, Table: t.target.Table, SourceServerIdentity: t.identity}
	for i, column := range result {
		if column.Index != i || column.Name != t.columns[i] || column.Engine != "duckdb" || column.NativeType != "BIGINT" {
			return nil
		}
		position := 0
		if i == t.key {
			position = 1
		}
		source.Columns = append(source.Columns, protocol.ResultSourceColumn{Name: column.Name,
			NativeType: column.NativeType, TableIndex: i, PrimaryKey: position, Editable: i != t.key})
	}
	return source
}

func (t reviewedChangeTable) markEditableColumns(result *protocol.Response) {
	if len(result.Rows) != 2 {
		return
	}
	for i, row := range result.Rows {
		if len(row) != 9 || row[0] == nil || *row[0] != t.columns[i] || row[1] == nil || *row[1] != "BIGINT" ||
			row[5] == nil || (*row[5] == "1") != (i == t.key) {
			return
		}
	}
	editable, keyReason := "true", "DuckDB reviewed updates preserve the original primary key."
	result.Rows[t.key][7] = &keyReason
	result.Rows[1-t.key][6], result.Rows[1-t.key][7] = &editable, nil
}
