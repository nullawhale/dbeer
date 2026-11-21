//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
)

type profileSampleLease struct {
	sessionID, queryID, schema, table string
	relation                          catalogRelation
	columns                           []protocol.Column
}

// SupportsDuckDBFreshSample admits only an ordinary local owner. A dedicated
// owner has no authority to use a Browse presentation as a sampling source.
func (s *Session) SupportsDuckDBFreshSample() bool {
	return !s.managedStructure && !s.managedARTIndex && !s.agentIdentityVerified && !s.transferSourceVerified && !s.valueSearch && s.schemaWatch == nil
}

func (s *Session) readProfileSample(ctx context.Context, c protocol.Command) protocol.Response {
	if !s.SupportsDuckDBFreshSample() || !c.ValidDuckDBProfileSample() {
		return s.failure(ctx, c, "capability", "A DuckDB sample requires an ordinary local table session and a bounded native request.", false)
	}
	stale := func() protocol.Response {
		return s.failure(ctx, c, "conflict", "The original DuckDB table view changed. Reload the table and open a fresh profile.", false)
	}
	request := c.Catalog
	sample := request.DuckDBProfileSample
	lease := s.profileSample
	if lease == nil || lease.sessionID != c.SessionID || lease.queryID != sample.SourceQueryID || lease.schema != request.Schema || lease.table != request.Object {
		return stale()
	}
	var expected protocol.Column
	for _, column := range lease.columns {
		if column.Name == sample.Column {
			expected = column
			break
		}
	}
	if expected.Name == "" || !profileSampleScalar(expected.NativeType) {
		return s.failure(ctx, c, "capability", "The selected DuckDB column type has no exact fresh-sample codec.", false)
	}

	relation, err := s.lookupCatalogRelation(ctx, *request)
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB sample was cancelled.", false)
	}
	if err != nil || relation.database != lease.relation.database || relation.schemaOID != lease.relation.schemaOID ||
		relation.oid != lease.relation.oid || relation.primaryKey != lease.relation.primaryKey ||
		relation.definition == nil || *relation.definition != *lease.relation.definition {
		return stale()
	}
	sql := "SELECT " + quoteCatalogIdentifier(expected.Name) + " FROM " + relation.name(request.Schema, request.Object, true)
	if relation.primaryKey {
		order, err := s.catalogPrimaryKeyOrder(ctx, relation)
		if err != nil {
			if ctx.Err() != nil {
				return s.failure(ctx, c, "cancelled", "DuckDB sample was cancelled.", false)
			}
			return stale()
		}
		sql += " ORDER BY " + strings.Join(order, ", ")
	}
	sql += " LIMIT " + strconv.Itoa(sample.RowLimit+1)
	result := s.collectRead(ctx, c, nil, func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
		return runRawSelect(ctx, s.conn, sql, nil, callbacks)
	})
	if result.Type != "query.result" {
		return result
	}
	expected.Index = 0
	if len(result.Columns) != 1 || result.Columns[0] != expected || result.NativeValues == nil {
		return stale()
	}
	if len(result.Rows) > sample.RowLimit {
		result.Rows = result.Rows[:sample.RowLimit]
		result.NativeValues = result.NativeValues[:sample.RowLimit]
	}
	result.DisplayedRowCount = len(result.Rows)
	if result.RowCount > int64(len(result.Rows)) {
		result.Truncated = true
		result.DisplayNotice = "The DuckDB sample reached its row or byte limit."
	}
	return result
}

func profileSampleScalar(nativeType string) bool {
	switch nativeType {
	case "TINYINT", "SMALLINT", "INTEGER", "BOOLEAN":
		return true
	default:
		return logicalScalar(nativeType)
	}
}
