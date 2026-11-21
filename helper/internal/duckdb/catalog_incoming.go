//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strconv"

	"dbeer/helper/internal/protocol"
)

const duckDBIncomingSourceLimit = 32
const duckDBIncomingRelationLimit = 64
const duckDBIncomingColumnLimit = 16
const duckDBIncomingByteLimit = 512 << 10

// Foreign keys are native to their persistent database and schema. The
// declaration retains case aliases, while the source and target use exact names.
const duckDBIncomingCandidateSQL = `SELECT DISTINCT t.table_name
	FROM system.main.duckdb_constraints() k
	JOIN system.main.duckdb_tables() t
	  ON k.database_oid = t.database_oid AND k.schema_oid = t.schema_oid AND k.table_oid = t.table_oid
	WHERE t.database_name = ? AND t.schema_oid = ? AND NOT t.internal AND NOT t.temporary
	  AND k.constraint_type = 'FOREIGN KEY'
	  AND system.main.translate(k.referenced_table, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = ?
	ORDER BY t.table_name COLLATE "binary" LIMIT ?`

var duckDBIncomingColumns = []string{"sourceSchema", "sourceTable", "name", "targetSchema", "targetTable",
	"sourceColumn", "targetColumn", "position"}

func (s *Session) SupportsDuckDBIncomingRelations() bool {
	return s.conn.Ptr != nil && !s.managedWrites && s.SupportsDuckDBFreshSample()
}

func (s *Session) readIncomingRelations(ctx context.Context, c protocol.Command) protocol.Response {
	if !s.SupportsDuckDBIncomingRelations() || !c.ValidDuckDBIncomingRelations() {
		return s.failure(ctx, c, "capability", "DuckDB incoming relations require the original read-only table session.", false)
	}
	request := c.Catalog
	lease := s.loadedBrowse
	stale := func() protocol.Response {
		return s.failure(ctx, c, "conflict", "The original DuckDB table view changed. Reload it before finding incoming relations.", false)
	}
	if lease == nil || lease.sessionID != c.SessionID || lease.queryID != request.DuckDBIncomingSourceQueryID ||
		lease.schema != request.Schema || lease.table != request.Object {
		return stale()
	}
	relation, err := s.lookupCatalogRelation(ctx, *request)
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "Incoming relationship discovery was cancelled.", false)
	}
	if err != nil || !sameLoadedBrowseRelation(relation, lease.relation) {
		return stale()
	}
	columns, pk, err := s.incomingRelationColumns(ctx, relation)
	if err != nil || len(pk) == 0 {
		return s.failure(ctx, c, "catalog", "The original DuckDB table has no supported complete primary-key mapping.", false)
	}
	_, candidates, err := s.catalogQuery(ctx, duckDBIncomingCandidateSQL, relation.database, relation.schemaOID, foldCatalogIdentifier(request.Object), int64(duckDBIncomingSourceLimit+1))
	if err != nil {
		return s.failure(ctx, c, "catalog", "The DuckDB incoming relationship list is unavailable.", true)
	}
	result := catalogReply(c, duckDBIncomingColumns)
	partial := len(candidates) > duckDBIncomingSourceLimit
	relations, retainedBytes := 0, 0
	for _, candidate := range candidates[:min(len(candidates), duckDBIncomingSourceLimit)] {
		if ctx.Err() != nil {
			return s.failure(ctx, c, "cancelled", "Incoming relationship discovery was cancelled.", true)
		}
		childName, ok := candidate[0].(string)
		child := protocol.CatalogRelationTarget{Schema: request.Schema, Name: childName}
		if !ok || !child.Valid() {
			partial = true
			continue
		}
		keys, skipped := s.incomingRelationsFrom(ctx, child, *request, columns, pk)
		partial = partial || skipped
		for _, rows := range keys {
			bytes := 0
			for _, row := range rows {
				for _, value := range row {
					bytes += len(*value)
				}
			}
			if relations == duckDBIncomingRelationLimit || retainedBytes+bytes > duckDBIncomingByteLimit {
				partial = true
				break
			}
			relations++
			retainedBytes += bytes
			result.Rows = append(result.Rows, rows...)
		}
		if relations == duckDBIncomingRelationLimit && partial {
			break
		}
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "Incoming relationship discovery was cancelled.", true)
	}
	if !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), true)
	}
	result.RowCount, result.DisplayedRowCount = int64(len(result.Rows)), len(result.Rows)
	if partial {
		result.Truncated = true
		result.DisplayNotice = "Some incoming references exceeded the discovery limits or have unsupported mappings. The retained relationships are partial."
	}
	return result
}

func sameLoadedBrowseRelation(a, b catalogRelation) bool {
	return a.database == b.database && a.schemaOID == b.schemaOID && a.oid == b.oid && a.kind == b.kind &&
		a.primaryKey == b.primaryKey && a.definition != nil && b.definition != nil && *a.definition == *b.definition
}

func (s *Session) incomingRelationColumns(ctx context.Context, relation catalogRelation) (map[string]string, []string, error) {
	_, rows, err := s.catalogQuery(ctx, catalogColumns, relation.args()...)
	if err != nil {
		return nil, nil, err
	}
	columns := make(map[string]string, len(rows))
	var primaryOrder [duckDBIncomingColumnLimit]string
	count := 0
	for _, row := range rows {
		name, nativeType := row[0].(string), row[1].(string)
		if row[4] == "" {
			columns[name] = nativeType
		}
		if row[5] == "0" {
			continue
		}
		pos, parseErr := strconv.Atoi(row[5].(string))
		if parseErr != nil || pos < 1 || pos > len(primaryOrder) || primaryOrder[pos-1] != "" || row[2] != "false" || row[4] != "" {
			return nil, nil, errDuckDBBrowseFilter
		}
		primaryOrder[pos-1] = name
		count++
	}
	for _, name := range primaryOrder[:count] {
		if name == "" {
			return nil, nil, errDuckDBBrowseFilter
		}
	}
	return columns, primaryOrder[:count], nil
}

func (s *Session) incomingRelationsFrom(ctx context.Context, child protocol.CatalogRelationTarget, target protocol.CatalogRequest,
	parentColumns map[string]string, parentPK []string) ([][][]*string, bool) {
	parentSchema, parentTable := target.Schema, target.Object
	relation, err := s.lookupCatalogRelation(ctx, protocol.CatalogRequest{Schema: child.Schema, Object: child.Name, ObjectKind: "table"})
	if err != nil || !relation.primaryKey {
		return nil, true
	}
	columns, childPK, err := s.incomingRelationColumns(ctx, relation)
	if err != nil || len(childPK) == 0 {
		return nil, true
	}
	_, rows, err := s.catalogQuery(ctx, catalogForeignKeys, relation.args()...)
	if err != nil {
		return nil, true
	}
	var mappings [][][]*string
	partial := false
	for start := 0; start < len(rows); {
		name := rows[start][0].(string)
		end := start + 1
		for end < len(rows) && rows[end][0] == name {
			end++
		}
		mapping := rows[start:end]
		start = end
		if mapping[0][1] != parentSchema || mapping[0][2] != parentTable {
			continue
		}
		if len(mapping) != len(parentPK) {
			partial = true
			continue
		}
		seenSource, seenDestination := map[string]bool{}, map[string]bool{}
		accepted := make([][]*string, 0, len(mapping))
		for index, pair := range mapping {
			source, destination, position := pair[3].(string), pair[4].(string), pair[5].(string)
			nativeType := columns[source]
			// The native FK sequence binds the source tuple. The uniquely
			// referenced columns must be the complete PK, even when reordered.
			keyMember := false
			for _, primary := range parentPK {
				if primary == destination {
					keyMember = true
					break
				}
			}
			if pair[1] != parentSchema || pair[2] != parentTable || position != strconv.Itoa(index+1) ||
				!(protocol.CatalogRelationTarget{Schema: name, Name: source}).Valid() ||
				!(protocol.CatalogRelationTarget{Schema: child.Schema, Name: destination}).Valid() ||
				!keyMember || seenSource[source] || seenDestination[destination] || nativeType != parentColumns[destination] || !duckDBIncomingScalar(nativeType) {
				accepted = nil
				partial = true
				break
			}
			seenSource[source], seenDestination[destination] = true, true
			values := []string{child.Schema, child.Name, name, parentSchema, parentTable, source, destination, position}
			output := make([]*string, 0, len(values))
			for _, value := range values {
				output = append(output, &value)
			}
			accepted = append(accepted, output)
		}
		if len(accepted) != 0 {
			mappings = append(mappings, accepted)
		}
	}
	return mappings, partial || len(mappings) == 0
}

func duckDBIncomingScalar(nativeType string) bool {
	switch nativeType {
	case "TINYINT", "SMALLINT", "INTEGER", "BIGINT", "BLOB", "UUID", "VARCHAR":
		return true
	default:
		precision, _ := duckDBDecimalFilterType(nativeType)
		return precision != 0
	}
}
