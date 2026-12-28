//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/protocol"
)

func (s *Session) readForeignKeyPicker(ctx context.Context, c protocol.Command) protocol.Response {
	if !s.SupportsDuckDBReviewedForeignKey() || !c.ValidDuckDBForeignKeyPicker() {
		return s.failure(ctx, c, "capability", "This DuckDB owner does not support choosing a related key.", false)
	}
	r := *c.Catalog
	lease := s.loadedBrowse
	stale := func() protocol.Response {
		if ctx.Err() != nil {
			return s.failure(ctx, c, "cancelled", "The DuckDB related key lookup was cancelled.", false)
		}
		return s.failure(ctx, c, "conflict", "The original DuckDB table or its foreign key changed. Reload it before choosing a related key.", false)
	}
	if lease == nil || lease.sessionID != c.SessionID || lease.queryID != r.DuckDBForeignKeyPickerSourceQueryID ||
		lease.sourceIdentity == "" || lease.schema != r.Schema {
		return stale()
	}
	child, err := s.lookupCatalogRelation(ctx, protocol.CatalogRequest{Schema: lease.schema, Object: lease.table, ObjectKind: "table"})
	if err != nil || !sameLoadedBrowseRelation(child, lease.relation) {
		return stale()
	}
	proof, err := s.reviewedGridChangeTable(ctx, lease.schema, lease.table)
	if err != nil || proof.identity != lease.sourceIdentity || !s.pickerTargetsReviewedKey(ctx, proof, r) {
		return stale()
	}
	relation, err := s.lookupCatalogRelation(ctx, r)
	if err != nil || relation.kind != "table" || !relation.primaryKey {
		return stale()
	}
	reply, err := s.browseCatalog(ctx, c, r, relation)
	if err != nil {
		return stale()
	}
	after, err := s.reviewedGridChangeTable(ctx, lease.schema, lease.table)
	if err != nil || after != proof || !s.sameFile() {
		return stale()
	}
	return reply
}

func (s *Session) pickerTargetsReviewedKey(ctx context.Context, proof reviewedChangeTable, r protocol.CatalogRequest) bool {
	// Label filters still require a declared parent. The browse compiler checks
	// the exact stored VARCHAR column in the parent's live catalog.
	if r.DuckDBForeignKeyPickerLabel && !s.SupportsDuckDBReviewedTypedRows() {
		return false
	}
	if proof.typedCount == 0 {
		parent := proof.foreignKeyParent
		if r.DuckDBForeignKeyPickerLabel {
			return parent.schema == r.Schema && parent.table == r.Object && r.FilterExpression.Condition.Column != parent.column
		}
		return parent.schema == r.Schema && parent.table == r.Object && (r.DuckDBForeignKeyPickerType == "" || r.DuckDBForeignKeyPickerType == "BIGINT") &&
			(r.FilterExpression == nil || r.FilterExpression.Condition.Column == parent.column)
	}
	if !s.SupportsDuckDBReviewedTypedRows() {
		return false
	}
	keys, err := (duckDBReconstructionOwner{s}).reconstructionKeys(ctx, &proof)
	if err != nil {
		return false
	}
	for _, k := range keys {
		if k.Kind != "foreign" || k.Reference == nil || k.Reference.Schema != r.Schema || k.Reference.Table != r.Object {
			continue
		}
		if r.FilterExpression == nil {
			return true
		}
		if r.DuckDBForeignKeyPickerLabel {
			isKey := false
			for _, name := range k.ReferenceColumns {
				isKey = isKey || name == r.FilterExpression.Condition.Column
			}
			if !isKey {
				return true
			}
			continue
		}
		native := r.DuckDBForeignKeyPickerType
		if native == "" {
			native = "BIGINT"
		}
		for i, name := range k.ReferenceColumns {
			if name != r.FilterExpression.Condition.Column {
				continue
			}
			for _, column := range proof.gridColumns() {
				if column.name == k.Columns[i] && column.nativeType == native && column.primaryKey == 0 && !column.generated {
					return true
				}
			}
		}
	}
	return false
}
