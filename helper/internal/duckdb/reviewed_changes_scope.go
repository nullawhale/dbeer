//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
)

const reviewedRelationTarget = visibleCatalogRelations + `, target AS (
    SELECT * FROM visible_relations WHERE schema_name = ? AND name = ? AND kind = 'table'`

const reviewedTableTarget = reviewedRelationTarget + " AND has_primary_key" + reviewedTargetConstraints

const reviewedTargetConstraints = `), target_constraints AS (
    SELECT k.constraint_type, k.constraint_column_indexes
	FROM system.main.duckdb_constraints() k JOIN target t
	  ON k.database_oid = t.database_oid AND k.schema_oid = t.schema_oid AND k.table_oid = t.oid
)`

const reviewedTableColumnIdentity = `
	SELECT t.database_name, t.database_oid, t.schema_name, t.schema_oid, t.name, t.oid, t.sql,
	       c.column_name, c.data_type, c.is_nullable, `

const reviewedTableColumnFacts = reviewedTableColumnIdentity + `c.column_default IS NULL AND NOT c.is_generated, `

const reviewedStoredTableColumns = `
	FROM target t JOIN system.main.duckdb_columns() c
	  ON c.database_oid = t.database_oid AND c.schema_oid = t.schema_oid AND c.table_oid = t.oid
	CROSS JOIN primary_column p
	WHERE NOT c.internal
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_triggers() g
	                  WHERE g.database_oid = t.database_oid AND g.schema_oid = t.schema_oid
	                    AND system.main.translate(g.table_name, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') =
	                        system.main.translate(t.name, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'))`

const reviewedBigintTableColumns = reviewedTableTarget + `, primary_column AS (
    SELECT system.main.array_extract(constraint_column_indexes, 1) AS ordinal
	FROM target_constraints
    WHERE constraint_type = 'PRIMARY KEY' AND system.main.len(constraint_column_indexes) = 1
)` + reviewedTableColumnFacts + `c.column_index - 1 = p.ordinal` + reviewedStoredTableColumns

const reviewedBigintNoForeignReferencesFilter = `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_constraints() k
	                  WHERE k.database_oid = t.database_oid AND k.schema_oid = t.schema_oid
	                    AND k.constraint_type = 'FOREIGN KEY'
	                    AND system.main.lower(k.referenced_table) = system.main.lower(t.name))`

const reviewedBigintNoForeignReferences = reviewedBigintNoForeignReferencesFilter + ` ORDER BY c.column_index LIMIT 3`

const reviewedChangeKeyNotNull = `(k.constraint_type = 'NOT NULL' AND system.main.len(k.constraint_column_indexes) = 1
	                       AND system.main.array_extract(k.constraint_column_indexes, 1) = p.ordinal)`

const reviewedChangeNoSecondaryIndexes = `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_indexes() i
	                  WHERE i.database_oid = t.database_oid AND i.schema_oid = t.schema_oid AND i.table_oid = t.oid)`

const reviewedChangeShapeFilter = `
	  AND NOT EXISTS (SELECT 1 FROM target_constraints k
	                  WHERE k.constraint_type <> 'PRIMARY KEY' AND NOT ` + reviewedChangeKeyNotNull + `)` + reviewedChangeNoSecondaryIndexes

const reviewedChangeShape = reviewedBigintTableColumns + reviewedChangeShapeFilter + reviewedBigintNoForeignReferences

var errReviewedChangeShape = errors.New("This DuckDB table is outside the reviewed two-column BIGINT edit scope.")

type reviewedChangeTable struct {
	target                           reviewedWriteTarget
	columns                          [2]string
	key                              int
	identity                         string
	databaseOID, schemaOID, tableOID int64
	foreignKeyParent                 reviewedForeignKeyParent
	typedColumns                     [protocol.MaxDuckDBChangeColumns]reviewedGridColumn
	typedCount                       int
}

type reviewedForeignKeyParent struct{ schema, table, column string }

type reviewedGridColumn struct {
	name, nativeType      string
	nullable              bool
	primaryKey            int
	generated, hasDefault bool
}

type reviewedAppendedColumn struct {
	name, nativeType string
}

func validReviewedChangeName(name string) bool {
	return len(name) > 0 && len(name) <= 256 && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
}

func (s *Session) reviewedGridChangeTable(ctx context.Context, schema, table string) (reviewedChangeTable, error) {
	proof, err := s.reviewedChangeTable(ctx, schema, table)
	if errors.Is(err, errReviewedChangeShape) && s.SupportsDuckDBReviewedTypedRows() {
		proof, err = s.reviewedTypedChangeTable(ctx, schema, table)
	}
	if errors.Is(err, errReviewedChangeShape) && schema == "main" && s.SupportsDuckDBReviewedForeignKey() {
		proof, err = s.reviewedForeignKeyChangeTable(ctx, schema, table)
	}
	if errors.Is(err, errReviewedChangeShape) && schema == "main" && s.SupportsDuckDBReviewedTypedRows() {
		return s.reviewedDefinedTable(ctx, schema, table)
	}
	return proof, err
}

func (s *Session) reviewedChangeTable(ctx context.Context, schema, table string) (reviewedChangeTable, error) {
	return s.reviewedBigintTable(ctx, schema, table, reviewedChangeShape, true)
}

func (s *Session) reviewedBigintTable(ctx context.Context, schema, table, shape string, nullableValue bool) (reviewedChangeTable, error) {
	return s.reviewedPayloadTable(ctx, schema, table, shape, "BIGINT", nullableValue)
}

func (s *Session) reviewedPayloadTable(ctx context.Context, schema, table, shape, payloadType string, nullableValue bool) (reviewedChangeTable, error) {
	return s.reviewedPayloadTableWithAppends(ctx, schema, table, shape, payloadType, nullableValue, nil)
}

func (s *Session) reviewedPayloadTableWithAppends(ctx context.Context, schema, table, shape, payloadType string, nullableValue bool, appended []reviewedAppendedColumn) (reviewedChangeTable, error) {
	var proof reviewedChangeTable
	if !s.SupportsReviewedChanges() || !validReviewedChangeName(schema) || !validReviewedChangeName(table) {
		return proof, errReviewedChangeShape
	}
	_, rows, err := s.catalogQuery(ctx, shape, schema, table)
	if err != nil {
		return proof, err
	}
	if len(rows) != 2+len(appended) {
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
	for i, expected := range appended {
		column := rows[i+2]
		if column[7] != expected.name || column[8] != expected.nativeType || column[9] != true || column[10] != true || column[11] != false {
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
	columns := t.gridColumns()
	if len(result) != len(columns) {
		return nil
	}
	source := &protocol.ResultSource{Schema: t.target.Schema, Table: t.target.Table, SourceServerIdentity: t.identity}
	for i, column := range result {
		if column.Index != i || column.Name != columns[i].name || column.Engine != "duckdb" ||
			column.NativeType != columns[i].nativeType || column.Encoding != "" {
			return nil
		}
		position := columns[i].primaryKey
		source.Columns = append(source.Columns, protocol.ResultSourceColumn{Name: column.Name,
			NativeType: column.NativeType, TableIndex: i, PrimaryKey: position, Editable: position == 0 && !columns[i].generated, Generated: columns[i].generated})
	}
	return source
}

func (t reviewedChangeTable) markEditableColumns(result *protocol.Response) {
	columns := t.gridColumns()
	if len(result.Rows) != len(columns) {
		return
	}
	for i, row := range result.Rows {
		if len(row) != 9 || row[0] == nil || *row[0] != columns[i].name || row[1] == nil || *row[1] != columns[i].nativeType ||
			row[2] == nil || *row[2] != strconv.FormatBool(columns[i].nullable) ||
			row[5] == nil || *row[5] != strconv.Itoa(columns[i].primaryKey) {
			return
		}
	}
	editable, keyReason := "true", "DuckDB reviewed updates preserve the original primary key."
	for i, row := range result.Rows {
		if columns[i].generated {
			reason := "DuckDB calculates this column from its stored values."
			row[7] = &reason
		} else if columns[i].primaryKey == 0 {
			row[6], row[7] = &editable, nil
		} else {
			row[7] = &keyReason
		}
	}
}

func (t *reviewedChangeTable) gridColumns() []reviewedGridColumn {
	if t.typedCount != 0 {
		return t.typedColumns[:t.typedCount]
	}
	columns := []reviewedGridColumn{
		{name: t.columns[0], nativeType: "BIGINT", nullable: t.key != 0},
		{name: t.columns[1], nativeType: "BIGINT", nullable: t.key != 1},
	}
	columns[t.key].primaryKey = 1
	return columns
}
