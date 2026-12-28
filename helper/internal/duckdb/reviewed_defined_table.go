//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strings"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

// This route requires an exact primary key and a complete catalog proof.
// Keep the original owner's plain-table path and transfer scope independent.
const definedGridColumns = reviewedRelationTarget + reviewedTargetConstraints + `
    SELECT c.column_name,c.data_type,c.is_nullable,c.column_default,c.is_generated,c.generation_expression
    FROM target t JOIN system.main.duckdb_columns() c
      ON c.database_oid=t.database_oid AND c.schema_oid=t.schema_oid AND c.table_oid=t.oid
    WHERE NOT c.internal ORDER BY c.column_index LIMIT 17`

const reviewedDefinedShape = reviewedReconstructionTarget + reviewedTableColumnIdentity + `
    c.column_default, COALESCE(system.main.list_position(p.ordinals, c.column_index - 1), 0)::BIGINT,
    system.main.len(p.ordinals)::BIGINT,c.is_generated,c.generation_expression` + reviewedStoredTableColumns + `
    AND NOT EXISTS (SELECT 1 FROM target_constraints WHERE constraint_type NOT IN ('PRIMARY KEY','NOT NULL','UNIQUE','FOREIGN KEY'))
    AND system.main.current_setting('default_collation') = ''`

func storedGridDefinition(rows [][]any) ([]tableedit.Column, bool) {
	if len(rows) == 0 || len(rows) > protocol.MaxDuckDBChangeColumns {
		return nil, false
	}
	columns := make([]tableedit.Column, len(rows))
	for i, row := range rows {
		if len(row) != 6 {
			return nil, false
		}
		name, ok := row[0].(string)
		native, typed := row[1].(string)
		nullable, known := row[2].(bool)
		generated, genKnown := row[4].(bool)
		typ, supported := tableedit.DuckDBScalarDataType(native)
		if !ok || !typed || !known || !genKnown || !supported || !tableedit.Identifier(name) {
			return nil, false
		}
		c := tableedit.Column{Name: name, Type: typ, Nullable: nullable, Default: tableedit.Default{Kind: "none"}}
		if generated {
			expr, ok := row[5].(string)
			if !ok || expr != row[3] || !nullable {
				return nil, false
			}
			c.Generated = &tableedit.Generation{Storage: "virtual", Expression: expr}
		} else {
			if row[5] != nil {
				return nil, false
			}
			if row[3] != nil {
				value, text := row[3].(string)
				d, valid := tableedit.DuckDBObservedDefault(native, nullable, &value)
				if !text || !valid {
					return nil, false
				}
				c.Default = d
			}
		}
		columns[i] = c
	}
	for i, c := range columns {
		if c.Generated == nil {
			continue
		}
		native := tableedit.DuckDBScalarNativeType(c.Type)
		original := c.Generated.Expression
		inner, prefix := strings.CutPrefix(original, "CAST(")
		inner, suffix := strings.CutSuffix(inner, " AS "+native+")")
		if !prefix || !suffix {
			return nil, false
		}
		found := false
		for _, s := range columns {
			if s.Generated != nil {
				continue
			}
			// Only the two possible catalog spellings of a known identifier
			// are eligible, and the complete expression must be regenerated.
			for _, candidate := range []string{inner, strings.Replace(inner, s.Name, quoteCatalogIdentifier(s.Name), 1)} {
				c.Generated.Expression = candidate
				if source, valid := tableedit.DuckDBGeneratedSource(c, columns); valid && source == s.Name &&
					observedDuckDBColumn(c, columns, original, true, original) {
					columns[i] = c
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	return columns, true
}

func (s *Session) reviewedDefinedTable(ctx context.Context, schema, table string) (reviewedChangeTable, error) {
	var empty reviewedChangeTable
	if schema != "main" || !s.SupportsDuckDBReviewedTypedRows() || !s.sameFile() {
		return empty, errReviewedChangeShape
	}
	_, rows, err := s.catalogQuery(ctx, definedGridColumns, schema, table)
	if err != nil {
		return empty, err
	}
	columns, ok := storedGridDefinition(rows)
	if !ok {
		return empty, errReviewedChangeShape
	}
	proof, err := s.readTypedDefinition(ctx, schema, table, reviewedDefinedShape, true, columns)
	if err != nil {
		return empty, err
	}
	for i, c := range columns {
		proof.typedColumns[i].hasDefault = c.Default.Kind != "none"
		proof.typedColumns[i].generated = c.Generated != nil
	}
	// Defaults and generated expressions may only call the builtin functions
	// admitted by the typed renderer. Refuse persistent shadowing macros.
	if !s.gridFunctionsAreNative(ctx, proof.target.Catalog, columns) {
		return empty, errReviewedChangeShape
	}
	art, _, err := s.typedARTMetadata(ctx, proof)
	if err != nil {
		return empty, errReviewedChangeShape
	}
	proof.identity = tableedit.Fingerprint([]any{"duckdb-defined-table-v1", proof.identity, art.indexes, art.identities})
	owner := duckDBReconstructionOwner{s}
	keys, err := owner.reconstructionKeys(ctx, &proof)
	if err != nil {
		return empty, errReviewedChangeShape
	}
	base := tableedit.Baseline{DuckDBCatalog: proof.target.Catalog, Columns: tableedit.DuckDBCreateColumns(tableedit.Draft{Columns: columns})}
	for _, k := range keys {
		if k.Kind != "foreign" {
			continue
		}
		if !s.SupportsDuckDBReviewedForeignKey() || k.Reference == nil || k.Reference.Table == table {
			return empty, errReviewedChangeShape
		}
		parent := owner.reconstructionParentProof(ctx, base, tableedit.KeyEdit{Columns: k.Columns, Reference: k.Reference, ReferenceColumns: k.ReferenceColumns})
		if parent == "" {
			return empty, errReviewedChangeShape
		}
		proof.identity = tableedit.Fingerprint([]any{proof.identity, parent})
	}
	// Incoming keys can reject a DELETE. A new dependent must invalidate an
	// earlier review even when the parent definition itself did not change.
	_, incoming, err := s.catalogQuery(ctx, `SELECT k.table_oid::BIGINT, k.constraint_text
        FROM system.main.duckdb_constraints() k
        WHERE k.database_oid=? AND k.schema_oid=? AND k.constraint_type='FOREIGN KEY'
          AND system.main.lower(k.referenced_table)=system.main.lower(?)
        ORDER BY k.table_oid, k.constraint_text COLLATE "binary" LIMIT 257`, proof.databaseOID, proof.schemaOID, table)
	if err != nil || len(incoming) > 256 || !s.sameFile() {
		return empty, errReviewedChangeShape
	}
	proof.identity = tableedit.Fingerprint([]any{proof.identity, incoming})
	return proof, nil
}

func (s *Session) gridFunctionsAreNative(ctx context.Context, catalog string, columns []tableedit.Column) bool {
	for _, c := range columns {
		if c.Generated == nil && c.Default.Kind != "expression" {
			continue
		}
		_, rows, err := s.catalogQuery(ctx, `SELECT 1 FROM system.main.duckdb_functions()
            WHERE database_name = ? AND NOT internal
              AND system.main.lower(function_name) IN ('lower','upper','current_date','current_timestamp','now','+','-','*') LIMIT 1`, catalog)
		return err == nil && len(rows) == 0
	}
	return true
}
