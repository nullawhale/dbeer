//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

const comparisonScalarPrimaryKeys = `SELECT k.constraint_index::BIGINT, part.column_index::BIGINT, part.position::BIGINT
	FROM system.main.duckdb_constraints() k
	JOIN LATERAL system.main.unnest(k.constraint_column_indexes) WITH ORDINALITY AS part(column_index, position) ON true
	WHERE k.database_name = ? AND k.schema_oid = ? AND k.table_oid = ? AND k.constraint_type = 'PRIMARY KEY'
	ORDER BY part.position LIMIT `

func (s *Session) DuckDBDataComparisonFileIdentity() string {
	if !s.transferSourceVerified || !s.sameFile() {
		return ""
	}
	return dt.Digest([]any{"duckdb-data-comparison-file-v1", s.identity.device, s.identity.inode})
}

func (s *Session) describeScalarComparisonTable(ctx context.Context, table tc.Table, main, wal transferFileRevision, scope comparisonScope) (tc.Descriptor, catalogRelation, error) {
	var d tc.Descriptor
	metadata, err := s.tableReadMetadata(ctx, table.Schema, table.Name)
	if err != nil {
		return d, catalogRelation{}, err
	}
	_, typeFacts, err := s.catalogQuery(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM system.main.duckdb_types()
		            WHERE database_name = system.main.current_database() AND NOT internal),
		system.main.current_setting('default_collation')`)
	if err != nil {
		return d, catalogRelation{}, err
	}
	if len(typeFacts) != 1 || len(typeFacts[0]) != 2 {
		return d, catalogRelation{}, tc.ErrUnsupported
	}
	definition, _ := metadata[0][6].(string)
	if typeFacts[0][0] != true || typeFacts[0][1] != "" || !duckDBPlainScalarDefinition(definition) {
		if scope == comparisonReviewed {
			return d, catalogRelation{}, tc.ErrUnsupported
		}
		// Preserve the original reader's singleton BIGINT scope where the
		// catalog cannot prove the broader builtin, uncollated representation.
		d, relation, err := s.describeComparisonTable(ctx, table, main, wal)
		if err != nil {
			return d, relation, err
		}
		d.Definition, err = json.Marshal(dt.Digest([]any{"duckdb-data-comparison-legacy-fallback-v1", d.Digest}))
		if err != nil {
			return d, relation, err
		}
		return d, relation, d.Seal()
	}
	_, keys, err := s.catalogQuery(ctx, comparisonScalarPrimaryKeys+strconv.Itoa(protocol.MaxDuckDBDataComparisonKeys+1),
		metadata[0][0], metadata[0][3], metadata[0][5])
	if err != nil {
		return d, catalogRelation{}, err
	}
	if len(keys) == 0 || len(keys) > protocol.MaxDuckDBDataComparisonKeys || len(keys[0]) != 3 {
		return d, catalogRelation{}, tc.ErrUnsupported
	}
	positions := make(map[int64]int, len(keys))
	for i, key := range keys {
		if len(key) != 3 {
			return d, catalogRelation{}, tc.ErrUnsupported
		}
		ordinal, ok := key[1].(int64)
		_, knownConstraint := key[0].(int64)
		if !knownConstraint || key[0] != keys[0][0] || key[2] != int64(i+1) || !ok || ordinal < 0 ||
			ordinal >= int64(len(metadata)) || positions[ordinal] != 0 || metadata[ordinal][10] != false {
			return d, catalogRelation{}, tc.ErrUnsupported
		}
		positions[ordinal] = i + 1
	}
	d = tc.Descriptor{Engine: "duckdb", Table: table, Columns: make([]tc.Column, len(metadata))}
	for i, row := range metadata {
		name, native, nullable := row[7].(string), row[9].(string), row[10].(bool)
		if !tc.Name(name) || !protocol.DuckDBChangeNativeType(native) && !(scope >= comparisonExtended && duckscalar.Extended(native)) {
			return tc.Descriptor{}, catalogRelation{}, tc.ErrUnsupported
		}
		d.Columns[i] = tc.Column{Index: i, Name: name, NativeType: native, TypeLabel: native, PrimaryKey: positions[int64(i)],
			Nullable: nullable, Numeric: duckscalar.ValueKind(native) == "integer" || native == "INTEGER" || native == "BIGINT" || strings.HasPrefix(native, "DECIMAL(")}
		if native == "BLOB" {
			d.Columns[i].Encoding = "base64"
		}
	}
	d.Definition, err = json.Marshal(dt.Digest([]any{"duckdb-data-comparison-scalar-keys-v1", s.selected, s.resolved, main, wal, metadata, keys}))
	if err != nil {
		return tc.Descriptor{}, catalogRelation{}, err
	}
	return d, catalogRelation{database: metadata[0][0].(string)}, d.Seal()
}
