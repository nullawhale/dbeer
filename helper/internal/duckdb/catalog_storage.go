//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/protocol"
)

func (s *Session) SupportsDuckDBStorageInfo() bool {
	return s.conn.Ptr != nil && !s.managedWrites && s.SupportsDuckDBFreshSample()
}

func (s *Session) readStorageInfo(ctx context.Context, c protocol.Command) (protocol.Response, error) {
	if !s.SupportsDuckDBStorageInfo() || !c.ValidDuckDBStorageInfo() {
		return s.failure(ctx, c, "capability", "DuckDB storage inspection requires the original read-only table session.", false), nil
	}
	request := c.Catalog
	relation, err := s.lookupCatalogRelation(ctx, *request)
	if err != nil {
		return protocol.Response{}, err
	}

	// The table function binds its result shape from the table name before runtime parameters.
	name := logicalLiteral(relation.name(request.Schema, request.Object, true))
	result, err := s.readCatalog(ctx, c, `SELECT row_group_id::VARCHAR AS "rowGroup", column_name AS "column",
		column_id::VARCHAR AS "columnId", column_path AS "columnPath", segment_id::VARCHAR AS segment,
		segment_type AS "segmentType", start::VARCHAR AS "rowOffset", count::VARCHAR AS "entryCount",
		compression, has_updates::VARCHAR AS "hasUpdates", persistent::VARCHAR AS persistent
		FROM (SELECT row_group_id, column_name, column_id, column_path, segment_id, segment_type, start, count,
		             compression, has_updates, persistent
		      FROM system.main.pragma_storage_info(`+name+`) LIMIT ?)
		ORDER BY row_group_id, column_id, column_path COLLATE "binary", segment_id`, int64(protocol.DuckDBStorageInfoLimit+1))
	if err != nil {
		return protocol.Response{}, err
	}
	if len(result.Rows) > protocol.DuckDBStorageInfoLimit {
		result.Rows = result.Rows[:protocol.DuckDBStorageInfoLimit]
		result.RowCount, result.DisplayedRowCount = int64(len(result.Rows)), len(result.Rows)
		result.Truncated = true
		result.DisplayNotice = protocol.DuckDBStorageInfoPartialNotice
	}
	return result, nil
}
