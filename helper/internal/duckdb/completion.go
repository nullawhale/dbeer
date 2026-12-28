//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/sqlcomplete"
)

// The editor renders two-part relation names. Exclude catalog/schema name
// collisions, temporary and generated objects, and all non-table sources.
// Only catalog names and declarations leave the adapter.
const completionTables = visibleCatalogSchemas + `, completion_tables AS (
	SELECT t.database_name, t.schema_oid, t.table_oid, t.schema_name, t.table_name
	FROM system.main.duckdb_tables() t JOIN visible_schemas s
	  ON s.database_oid=t.database_oid AND s.oid=t.schema_oid
	WHERE NOT t.internal AND NOT t.temporary AND
	  system.main.translate(t.database_name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz') <>
	  system.main.translate(t.schema_name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')
)`

const completionColumns = completionTables + `
	SELECT t.schema_name, t.table_name, c.column_name, c.data_type
	FROM completion_tables t JOIN system.main.duckdb_columns() c
	ON t.database_name=c.database_name AND t.schema_oid=c.schema_oid AND t.table_oid=c.table_oid
	WHERE NOT c.internal AND NOT c.is_generated
	ORDER BY t.schema_name COLLATE "binary",t.table_name COLLATE "binary",c.column_index LIMIT 1001`

const completionKeys = completionTables + `, mappings AS (
	SELECT DISTINCT f.constraint_name, f.database_name, f.schema_oid, f.table_oid, f.schema_name,
	       f.table_name, f.referenced_table, f.constraint_column_indexes, f.referenced_column_names
	FROM system.main.duckdb_constraints() f JOIN completion_tables r
	ON f.database_name=r.database_name AND f.schema_oid=r.schema_oid AND f.table_oid=r.table_oid
	WHERE f.constraint_type='FOREIGN KEY'
), named AS (
	SELECT *,system.main.count(*) OVER (PARTITION BY schema_oid,table_oid,constraint_name) AS name_count FROM mappings
)
	SELECT k.schema_name,k.table_name,k.constraint_name,t.table_name,sc.column_name,tc.column_name,
	       part.position::BIGINT, system.main.array_length(k.constraint_column_indexes)::BIGINT
	FROM named k
` + catalogKeyColumnJoins + `
	WHERE k.name_count=1 AND system.main.array_length(k.constraint_column_indexes)=system.main.array_length(k.referenced_column_names)
	ORDER BY k.schema_name COLLATE "binary", k.table_name COLLATE "binary", k.constraint_name COLLATE "binary", part.position LIMIT 1001`

func (s *Session) SupportsDuckDBCompletion() bool {
	return !s.managedWrites && !s.agentIdentityVerified && !s.transferSourceVerified && !s.valueSearch && s.schemaWatch == nil
}

// One bounded capture avoids piecing together different FK revisions. The
// underlying catalog reader caps each result at 1,000 rows and 1 MiB.
func (s *Session) completionCatalog(ctx context.Context, c protocol.Command) (protocol.Response, error) {
	_, columns, err := s.catalogQuery(ctx, completionColumns)
	if err != nil {
		return protocol.Response{}, err
	}
	_, keys, err := s.catalogQuery(ctx, completionKeys)
	if err != nil {
		return protocol.Response{}, err
	}
	return completionRecords(c, columns, keys)
}

func completionRecords(c protocol.Command, columns, keys [][]any) (protocol.Response, error) {
	type tableID struct{ schema, table string }
	relations := map[tableID]*sqlcomplete.Relation{}
	var ordered []*sqlcomplete.Relation
	id := func(value string) bool { return value != "" && len(value) <= 1024 && !strings.ContainsRune(value, 0) }
	for _, row := range columns {
		schema, _ := row[0].(string)
		table, _ := row[1].(string)
		name, _ := row[2].(string)
		typ, _ := row[3].(string)
		if !id(schema) || !id(table) || !id(name) || typ == "" || len(typ) > 4096 || strings.ContainsRune(typ, 0) {
			return protocol.Response{}, errDuckDBCatalogLimit
		}
		key := tableID{schema, table}
		relation := relations[key]
		if relation == nil {
			if len(ordered) >= catalogPageSize {
				return protocol.Response{}, errDuckDBCatalogLimit
			}
			relation = &sqlcomplete.Relation{Schema: schema, Name: table, Kind: "table", ForeignKeys: []sqlcomplete.ForeignKey{}}
			relations[key] = relation
			ordered = append(ordered, relation)
		}
		if slices.Contains(relation.Columns, name) {
			return protocol.Response{}, errRawShape
		}
		relation.Columns = append(relation.Columns, name)
		relation.ColumnTypeEntries = append(relation.ColumnTypeEntries, sqlcomplete.ColumnTypeEntry{Name: name, NativeType: typ})
	}
	for i := 0; i < len(keys); {
		first := keys[i]
		schema, _ := first[0].(string)
		source, _ := first[1].(string)
		name, _ := first[2].(string)
		target, _ := first[3].(string)
		left, right := relations[tableID{schema, source}], relations[tableID{schema, target}]
		count, _ := first[7].(int64)
		if count <= 0 || count > 32 || count > int64(len(keys)-i) || !id(name) || left == nil || right == nil || len(left.ForeignKeys) >= 64 {
			return protocol.Response{}, errDuckDBCatalogLimit
		}
		key := sqlcomplete.ForeignKey{Name: name, Origin: "declared", TargetSchema: schema, TargetTable: target}
		for index, row := range keys[i : i+int(count)] {
			from, _ := row[4].(string)
			to, _ := row[5].(string)
			if row[0] != schema || row[1] != source || row[2] != name || row[3] != target || row[6] != int64(index+1) || row[7] != count ||
				!slices.Contains(left.Columns, from) || !slices.Contains(right.Columns, to) {
				return protocol.Response{}, errRawShape
			}
			key.Columns = append(key.Columns, sqlcomplete.ForeignKeyColumn{Source: from, Target: to})
		}
		left.ForeignKeys = append(left.ForeignKeys, key)
		i += int(count)
	}
	result := catalogReply(c, []string{"schema", "name", "kind", "columns", "columnTypeEntries", "foreignKeys"})
	remaining := 1 << 20
	for _, relation := range ordered {
		row := []*string{&relation.Schema, &relation.Name, &relation.Kind}
		remaining -= len(relation.Schema) + len(relation.Name) + len(relation.Kind)
		for _, field := range []any{relation.Columns, relation.ColumnTypeEntries, relation.ForeignKeys} {
			data, err := json.Marshal(field)
			if err != nil || len(data) > 256<<10 || len(data) > remaining {
				return protocol.Response{}, errDuckDBCatalogLimit
			}
			remaining -= len(data)
			value := string(data)
			row = append(row, &value)
		}
		result.Rows = append(result.Rows, row)
	}
	result.RowCount, result.DisplayedRowCount = int64(len(result.Rows)), len(result.Rows)
	return result, nil
}
