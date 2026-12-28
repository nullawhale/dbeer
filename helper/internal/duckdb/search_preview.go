//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"

	"dbeer/helper/internal/protocol"
)

// These digests never leave the dedicated owner. A preview is a fresh read of
// the same predicate. It cannot issue a row receipt, join another connection,
// license an unfiltered browse or retain the observed values.
type searchPreviewLease struct {
	scope, values [32]byte
}

func (s *Session) SupportsDuckDBSearchPreview() bool {
	return s.searchPreview && s.SupportsDuckDBSearchRelations()
}

func searchPreviewScope(session string, request protocol.CatalogRequest, relation catalogRelation) [32]byte {
	data, _ := json.Marshal([]any{session, request.Schema, request.Object, request.ObjectKind,
		request.FilterExpression, relation.database, relation.schemaOID, relation.oid, relation.kind, relation.definition})
	return sha256.Sum256(data)
}

func searchPreviewValues(result *protocol.Response, column string) ([32]byte, bool) {
	var zero [32]byte
	if result.Type != "query.result" || result.Truncated || result.SQL != "" || result.Source != nil ||
		result.DuckDBSearchMatch != "" || result.NextCursor != "" || result.TransactionStatus != "idle" ||
		len(result.Rows) == 0 || len(result.Rows) > catalogPageSize || len(result.NativeValues) != len(result.Rows) ||
		result.RowCount != int64(len(result.Rows)) || result.DisplayedRowCount != len(result.Rows) {
		return zero, false
	}
	index := -1
	for i, field := range result.Columns {
		if field.Engine != "duckdb" || field.Index != i {
			return zero, false
		}
		if field.Name == column {
			if index >= 0 {
				return zero, false
			}
			index = i
		}
	}
	if index < 0 {
		return zero, false
	}
	// Parallel scans may return the same values in a different order. Hash a
	// multiset, preserving NULL, duplicates, type and every byte of the key.
	values := make([]string, len(result.Rows))
	for i, row := range result.NativeValues {
		if len(row) != len(result.Columns) || len(result.Rows[i]) != len(row) || !row[index].Valid() {
			return zero, false
		}
		body, err := json.Marshal([]any{row[index], result.Rows[i][index]})
		if err != nil {
			return zero, false
		}
		sum := sha256.Sum256(body)
		values[i] = string(sum[:])
	}
	sort.Strings(values)
	digest := sha256.New()
	digest.Write([]byte(result.Columns[index].NativeType))
	digest.Write([]byte{0})
	for _, value := range values {
		digest.Write([]byte(value))
	}
	return [32]byte(digest.Sum(nil)), true
}

func (s *Session) captureSearchPreview(request protocol.CatalogRequest, relation catalogRelation, result *protocol.Response) {
	if !s.readOnlyActive || !s.SupportsDuckDBSearchPreview() || !protocol.ValidID(result.QueryID) ||
		!protocol.ValidID(result.SessionID) || relation.definition == nil || request.FilterExpression == nil {
		return
	}
	query := result.QueryID
	lower, _ := request.FilterExpression.DuckDBSearchBounds()
	if lower == nil || len(result.Columns) != 1 {
		return
	}
	values, ok := searchPreviewValues(result, lower.Column)
	if !ok {
		return
	}
	if s.searchPreviews == nil {
		s.searchPreviews = make(map[string]searchPreviewLease)
	}
	if len(s.searchPreviewOrder) >= 2000 {
		delete(s.searchPreviews, s.searchPreviewOrder[0])
		s.searchPreviewOrder = s.searchPreviewOrder[1:]
	}
	s.searchPreviewOrder = append(s.searchPreviewOrder, query)
	s.searchPreviews[query] = searchPreviewLease{scope: searchPreviewScope(result.SessionID, request, relation), values: values}
}

func (s *Session) readSearchPreview(ctx context.Context, c protocol.Command) protocol.Response {
	if !s.SupportsDuckDBSearchPreview() || !c.ValidDuckDBSearchPreview() {
		return s.failure(ctx, c, "capability", "Filtered rows require the original read-only Find Data connection.", false)
	}
	r := *c.Catalog
	lease, ok := s.searchPreviews[r.DuckDBSearchSourceQueryID]
	delete(s.searchPreviews, r.DuckDBSearchSourceQueryID)
	stale := func(dispatched bool) protocol.Response {
		return s.failure(ctx, c, "conflict", "The DuckDB search or its rows changed. Run Find Data again.", dispatched)
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "The DuckDB search was cancelled.", false)
	}
	if !ok || !s.readOnlyActive {
		return stale(false)
	}
	relation, err := s.lookupCatalogRelation(ctx, r)
	if err != nil || relation.definition == nil || searchPreviewScope(c.SessionID, r, relation) != lease.scope ||
		ctx.Err() != nil || !s.sameFile() {
		return stale(false)
	}
	result, err := s.browseCatalog(ctx, c, r, relation)
	if err != nil {
		return stale(true)
	}
	if result.Type == "error" {
		return result
	}
	lower, _ := r.FilterExpression.DuckDBSearchBounds()
	values, ok := searchPreviewValues(&result, lower.Column)
	if !ok || values != lease.values || ctx.Err() != nil || !s.sameFile() {
		return stale(true)
	}
	return result
}
