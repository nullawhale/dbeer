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
		return s.failure(ctx, c, "capability", "Paging requires supported persistent DuckDB metadata.", false), duckDBMetadataConsistency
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
	limited, err := s.captureCatalogMetadata(ctx, *c.Catalog, sink, duckDBMetadataRows)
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
		return s.failure(ctx, c, "catalog", "The selected DuckDB catalog metadata is unavailable.", true), duckDBMetadataConsistency
	}
	r := protocol.Response{Type: "query.result", Connected: true, TransactionStatus: "idle"}
	if c.Catalog.Kind == "referencingTables" {
		r.MetadataTarget = &protocol.CatalogRelationTarget{Schema: c.Catalog.Schema, Name: c.Catalog.Object}
	}
	if limited {
		r.DisplayNotice = "DuckDB metadata capture reached 10,000 rows. Choose a narrower scope."
	}
	return r, duckDBMetadataConsistency
}

func (s *Session) captureCatalogMetadata(ctx context.Context, selector protocol.CatalogRequest, sink adapter.ResultSink, limit int) (bool, error) {
	if limit < 1 || limit > duckDBMetadataRows {
		return false, errRawShape
	}
	var sql string
	var args []any
	switch selector.Kind {
	case "schemas":
		sql = visibleCatalogSchemas + ` SELECT schema_name AS name, 'schema' AS kind FROM visible_schemas ORDER BY schema_name COLLATE "binary"`
	case "objects":
		sql = visibleCatalogRelations + catalogObjectList + ` WHERE schema_name = ? AND kind = ? ORDER BY name COLLATE "binary"`
		args = []any{selector.Schema, selector.ObjectKind}
	case "search":
		sql = catalogSearchOrdered
		args = []any{selector.Search, selector.Schema, selector.Schema}
	case "columns", "keys", "foreignKeys", "indexes":
		relation, err := s.lookupCatalogRelation(ctx, selector)
		if err != nil {
			return false, err
		}
		sql, args = catalogColumnsOrdered, relation.args()
		if selector.Kind == "keys" {
			sql = catalogKeysOrdered
		} else if selector.Kind == "foreignKeys" {
			sql = catalogForeignKeysOrdered
		} else if selector.Kind == "indexes" {
			if relation.kind != "table" || !s.SupportsDuckDBIndexCatalog() {
				return false, errRawShape
			}
			sql = catalogIndexesOrdered
		}
	case "referencingTables":
		relation, err := s.lookupCatalogRelation(ctx, selector)
		if err != nil {
			return false, err
		}
		// Native keys are local to the same persistent schema. Resolve the
		// target before observing candidates, even when no sources exist.
		sql = `SELECT DISTINCT t.table_name AS name,t.schema_name AS "schema",'table' AS kind
			FROM system.main.duckdb_constraints() k
			JOIN system.main.duckdb_tables() t
			  ON k.database_oid=t.database_oid AND k.schema_oid=t.schema_oid AND k.table_oid=t.table_oid
			WHERE t.database_name=? AND t.schema_oid=? AND NOT t.internal AND NOT t.temporary
			  AND k.constraint_type='FOREIGN KEY'
			  AND system.main.translate(k.referenced_table,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=?
			ORDER BY t.table_name COLLATE "binary"`
		args = []any{relation.database, relation.schemaOID, foldCatalogIdentifier(selector.Object)}
	default:
		return false, errRawShape
	}
	sql += " LIMIT " + strconv.Itoa(limit+1)
	var seen int
	// The catalog store keeps up to 32 rows per composite key together.
	// Keep the last possible group until the lookahead row proves that
	// the capture limit did not cut that key in half.
	var tail [][]*string
	flush := func() error {
		for _, row := range tail {
			if err := sink.Row(0, row); err != nil {
				return err
			}
		}
		tail = nil
		return nil
	}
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
				if seen > limit && len(tail) == 0 {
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
				if selector.Kind == "foreignKeys" && seen > limit-32 {
					if len(row) != 6 || row[5] == nil {
						return errRawShape
					}
					first := *row[5] == "1"
					if first {
						if err := flush(); err != nil {
							return err
						}
					}
					if seen > limit {
						tail = nil
						break
					}
					if first || len(tail) > 0 {
						tail = append(tail, row)
						continue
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
	if err := flush(); err != nil {
		return false, err
	}
	return seen > limit, sink.End(0, protocol.ResultSet{})
}
