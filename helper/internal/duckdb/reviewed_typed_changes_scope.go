//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strconv"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

const reviewedTypedTableColumns = reviewedTableTarget + `, primary_column AS (
	SELECT constraint_column_indexes AS ordinals
	FROM target_constraints
	WHERE constraint_type = 'PRIMARY KEY'
)` + reviewedTableColumnFacts + `
	COALESCE(system.main.list_position(p.ordinals, c.column_index - 1), 0)::BIGINT, system.main.len(p.ordinals)::BIGINT` +
	reviewedStoredTableColumns

const reviewedTypedChangeShape = reviewedTypedTableColumns + reviewedChangeNoSecondaryIndexes

const reviewedTypedPlainConstraints = `
	  AND NOT EXISTS (SELECT 1 FROM target_constraints k
	                  WHERE k.constraint_type NOT IN ('PRIMARY KEY', 'NOT NULL'))`

func (s *Session) SupportsDuckDBReviewedTypedRows() bool {
	return TypedReviewedRowsAvailable() && s.SupportsReviewedChanges() && !s.SupportsRetainedStructureStatus() &&
		!s.transferSourceVerified
}

func (s *Session) reviewedTypedChangeTable(ctx context.Context, schema, table string) (reviewedChangeTable, error) {
	if !s.SupportsDuckDBReviewedTypedRows() {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	return s.observeTypedChangeTable(ctx, schema, table, reviewedTypedPlainConstraints+reviewedBigintNoForeignReferencesFilter)
}

func (s *Session) observeTypedChangeTable(ctx context.Context, schema, table, filters string, excludedWords ...string) (reviewedChangeTable, error) {
	return s.observeTypedTableShape(ctx, schema, table, reviewedTypedChangeShape+filters, excludedWords...)
}

func (s *Session) observeTypedTableShape(ctx context.Context, schema, table, shape string, excludedWords ...string) (reviewedChangeTable, error) {
	return s.readTypedTableShape(ctx, schema, table, shape, true, excludedWords...)
}

func (s *Session) readTypedTableShape(ctx context.Context, schema, table, shape string, requirePrimary bool, excludedWords ...string) (reviewedChangeTable, error) {
	return s.readTypedDefinition(ctx, schema, table, shape, requirePrimary, nil, excludedWords...)
}

func (s *Session) readTypedDefinition(ctx context.Context, schema, table, shape string, requirePrimary bool, expected []tableedit.Column, excludedWords ...string) (reviewedChangeTable, error) {
	if !s.SupportsReviewedChanges() {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	return s.readTypedFacts(ctx, schema, table, shape, requirePrimary, expected, excludedWords...)
}

// Catalog observation alone grants no write permission. A comparison preview
// can inspect this exact scope using a dedicated native read-only owner.
func (s *Session) readTypedFacts(ctx context.Context, schema, table, shape string, requirePrimary bool, expected []tableedit.Column, excludedWords ...string) (reviewedChangeTable, error) {
	var proof reviewedChangeTable
	if s.conn.Ptr == nil || !s.SupportsReviewedChanges() && !s.transferSourceVerified || !validReviewedChangeName(schema) || !validReviewedChangeName(table) {
		return proof, errReviewedChangeShape
	}
	_, rows, err := s.catalogQuery(ctx, shape+
		` ORDER BY c.column_index LIMIT `+strconv.Itoa(protocol.MaxDuckDBChangeColumns+1), schema, table)
	if err != nil {
		return proof, err
	}
	width := 13
	if expected != nil {
		if len(expected) != len(rows) {
			return proof, errReviewedChangeShape
		}
		width = 15
	}
	if len(rows) == 0 || len(rows) > protocol.MaxDuckDBChangeColumns || len(rows[0]) != width {
		return proof, errReviewedChangeShape
	}
	first := rows[0]
	catalog, hasCatalog := first[0].(string)
	databaseOID, hasDatabase := first[1].(int64)
	schemaOID, hasSchema := first[3].(int64)
	tableOID, hasTable := first[5].(int64)
	definition, hasDefinition := first[6].(string)
	keyCount, hasKeyCount := first[12].(int64)
	foldedCatalog := foldCatalogIdentifier(catalog)
	if !hasCatalog || catalog == "" || foldedCatalog == "system" || foldedCatalog == "temp" || !hasDatabase ||
		!hasSchema || !hasTable || !hasDefinition || !duckDBPlainScalarDefinition(definition, excludedWords...) ||
		first[2] != schema || first[4] != table || !hasKeyCount || keyCount < 0 || requirePrimary && keyCount == 0 || keyCount > int64(len(rows)) {
		return proof, errReviewedChangeShape
	}

	proof.databaseOID, proof.schemaOID, proof.tableOID = databaseOID, schemaOID, tableOID
	seen := make(map[string]bool, len(rows))
	var keyPositions [protocol.MaxDuckDBChangeColumns]bool
	foundKeys := int64(0)
	for i, row := range rows {
		if len(row) != width || row[12] != keyCount {
			return reviewedChangeTable{}, errReviewedChangeShape
		}
		for j, field := range row[:7] {
			if field != first[j] {
				return reviewedChangeTable{}, errReviewedChangeShape
			}
		}
		name, hasName := row[7].(string)
		nativeType, hasType := row[8].(string)
		nullable, hasNullable := row[9].(bool)
		key, hasKey := row[11].(int64)
		folded := foldCatalogIdentifier(name)
		plainOrMatched := row[10] == true
		if expected != nil {
			c := expected[i]
			matches := observedDuckDBColumn(c, expected, row[10], row[13], row[14])
			if shape == reviewedCreateDefinition && s.SupportsReviewedSequenceCreate() && c.Default.Kind == "duckdbSequence" && c.Default.Value != nil {
				seq := tableedit.DuckDBSequence{Name: *c.Default.Value, Column: name}
				matches = nativeType == "BIGINT" && seq.Expression() != "" && row[10] == seq.Expression() && row[13] == false && row[14] == nil
			}
			plainOrMatched = c.Name == name && tableedit.DuckDBScalarNativeType(c.Type) == nativeType && c.Nullable == nullable && matches
		}
		if !hasName || !validReviewedChangeName(name) || seen[folded] || !hasType || !protocol.DuckDBReviewedNativeType(nativeType) ||
			!hasNullable || !plainOrMatched || !hasKey || key < 0 || key > keyCount {
			return reviewedChangeTable{}, errReviewedChangeShape
		}
		if key != 0 {
			if nullable || keyPositions[key-1] {
				return reviewedChangeTable{}, errReviewedChangeShape
			}
			keyPositions[key-1] = true
			foundKeys++
		}
		seen[folded] = true
		proof.typedColumns[i] = reviewedGridColumn{name: name, nativeType: nativeType, nullable: nullable, primaryKey: int(key)}
	}
	if foundKeys != keyCount {
		return reviewedChangeTable{}, errReviewedChangeShape
	}
	proof.typedCount = len(rows)
	proof.target = reviewedWriteTarget{Catalog: catalog, Schema: schema, Table: table}
	// Bind the exact ordered native column facts, including NULL and PK metadata.
	proof.identity = tableedit.Fingerprint([]any{"duckdb-reviewed-typed-source-v1", s.managedChangesIdentity,
		s.identity.device, s.identity.inode, rows})
	return proof, nil
}
