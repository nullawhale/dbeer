//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strconv"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

const duckDBMetadataRows = 10000
const duckDBMetadataConsistency = "repeatableRead"

func (s *Session) SupportsDuckDBCatalogMetadata() bool {
	return s.conn.Ptr != nil && !s.managedWrites && !s.agentIdentityVerified && !s.transferSourceVerified && !s.valueSearch && s.schemaWatch == nil
}

func (s *Session) DuckDBCatalogMetadataFileCurrent() bool {
	if s.conn.Ptr != nil && s.sameFile() {
		return true
	}
	s.Close()
	return false
}

func (s *Session) ReadCatalogMetadata(ctx context.Context, c protocol.Command, sink adapter.ResultSink) (protocol.Response, string) {
	if !s.SupportsDuckDBCatalogMetadata() || c.Type != "catalog" || c.Catalog == nil ||
		!protocol.DuckDBCatalogMetadataSelectorValid(*c.Catalog) {
		return s.failure(ctx, c, "capability", "Only persistent DuckDB table and column metadata supports paging.", false), duckDBMetadataConsistency
	}
	if !s.DuckDBCatalogMetadataFileCurrent() {
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), false), duckDBMetadataConsistency
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB metadata capture was cancelled.", false), duckDBMetadataConsistency
	}
	if !runReadTransactionCommand(ctx, s.conn, "BEGIN TRANSACTION READ ONLY") {
		s.Close()
		return s.failure(ctx, c, "connection", "Cannot establish a DuckDB catalog snapshot.", false), duckDBMetadataConsistency
	}
	limited, err := s.captureCatalogMetadata(ctx, *c.Catalog, sink)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if !runReadTransactionCommand(cleanup, s.conn, "ROLLBACK") {
		s.Close()
		return s.failure(ctx, c, "connection", "Cannot settle the DuckDB catalog snapshot.", true), duckDBMetadataConsistency
	}
	if !s.DuckDBCatalogMetadataFileCurrent() {
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), true), duckDBMetadataConsistency
	}
	if err != nil {
		return s.failure(ctx, c, "catalog", "The selected DuckDB table metadata is unavailable.", true), duckDBMetadataConsistency
	}
	r := protocol.Response{Type: "query.result", Connected: true, TransactionStatus: "idle"}
	if limited {
		r.DisplayNotice = "DuckDB metadata capture reached 10,000 rows. Choose a narrower scope."
	}
	return r, duckDBMetadataConsistency
}

func (s *Session) captureCatalogMetadata(ctx context.Context, selector protocol.CatalogRequest, sink adapter.ResultSink) (bool, error) {
	sql := visibleCatalogRelations + catalogObjectList +
		` WHERE schema_name = ? AND kind = 'table' ORDER BY name COLLATE "binary"`
	args := []any{selector.Schema}
	if selector.Kind == "columns" {
		relation, err := s.lookupCatalogRelation(ctx, selector)
		if err != nil {
			return false, err
		}
		sql, args = catalogColumnsOrdered, relation.args()
	}
	sql += " LIMIT " + strconv.Itoa(duckDBMetadataRows+1)
	var seen int
	receipt, err := runRawSelect(ctx, s.conn, sql, args, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			for _, column := range columns {
				if column.NativeType != "VARCHAR" {
					return errRawShape
				}
			}
			return sink.Begin(0, columns)
		},
		BeforeFetch: func(context.Context) error {
			if !s.sameFile() {
				return errDuckDBFileChanged
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error {
			for i := uint64(0); i < chunk.RowCount(); i++ {
				seen++
				if seen > duckDBMetadataRows {
					break
				}
				values, err := chunk.Row(i)
				if err != nil {
					return err
				}
				row := make([]*string, len(values))
				for index, value := range values {
					switch value.Kind {
					case "null":
					case "text":
						row[index] = value.Value
					default:
						return errRawShape
					}
				}
				if err := sink.Row(0, row); err != nil {
					return err
				}
			}
			return nil
		},
	})
	if err != nil {
		return false, err
	}
	if receipt.Terminal != rawTerminalEOF {
		return false, errRawNative
	}
	return seen > duckDBMetadataRows, sink.End(0, protocol.ResultSet{})
}
