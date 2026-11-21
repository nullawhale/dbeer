//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
)

const catalogPageSize = 200

// Persistent objects in top-level schemas have an unambiguous shared catalog
// identity. DuckDB marks the persistent database's default main schema internal.
const visibleCatalogSchemas = `WITH visible_schemas AS (
	SELECT database_oid, oid, schema_name
	FROM system.main.duckdb_schemas()
	WHERE database_name = system.main.current_database() AND parent_schema IS NULL
	  AND (NOT internal OR schema_name = 'main')
)`

const visibleCatalogRelations = visibleCatalogSchemas + `, visible_relations AS (
	SELECT t.database_name, t.database_oid, t.schema_oid, t.table_oid AS oid,
	       t.schema_name, t.table_name AS name, 'table' AS kind, t.sql, t.has_primary_key
	FROM system.main.duckdb_tables() t JOIN visible_schemas s
	  ON s.database_oid = t.database_oid AND s.oid = t.schema_oid
	WHERE NOT t.internal AND NOT t.temporary
	UNION ALL
	SELECT v.database_name, v.database_oid, v.schema_oid, v.view_oid,
	       v.schema_name, v.view_name, 'view', v.sql, false
	FROM system.main.duckdb_views() v JOIN visible_schemas s
	  ON s.database_oid = v.database_oid AND s.oid = v.schema_oid
	WHERE NOT v.internal AND NOT v.temporary
)`

const catalogObjectList = `SELECT name, kind, schema_name AS "schema", '' AS identity, NULL::VARCHAR AS "typeKind"
	FROM visible_relations`

const catalogColumnsOrdered = `SELECT c.column_name AS name, c.data_type AS "nativeType", c.is_nullable::VARCHAR AS nullable,
	CASE WHEN c.is_generated THEN NULL ELSE c.column_default END AS "default",
	COALESCE(c.generation_expression, '') AS generated,
	COALESCE(system.main.list_position(k.constraint_column_indexes, c.column_index - 1), 0)::VARCHAR AS "primaryKey",
	'false' AS editable, 'DuckDB connections are read-only.' AS "editReason", NULL::VARCHAR AS comparison
	FROM system.main.duckdb_columns() c
	LEFT JOIN system.main.duckdb_constraints() k
	  ON k.database_name = c.database_name AND k.schema_oid = c.schema_oid AND k.table_oid = c.table_oid
	  AND k.constraint_type = 'PRIMARY KEY'
	WHERE c.database_name = ? AND c.schema_oid = ? AND c.table_oid = ? AND NOT c.internal
	ORDER BY c.column_index`

const catalogColumns = catalogColumnsOrdered + ` LIMIT 1001`

const catalogKeys = `SELECT constraint_name AS name,
	CASE constraint_type WHEN 'PRIMARY KEY' THEN 'primaryKey' WHEN 'UNIQUE' THEN 'unique' ELSE 'foreignKey' END AS kind,
	constraint_text AS definition
	FROM system.main.duckdb_constraints()
	WHERE database_name = ? AND schema_oid = ? AND table_oid = ?
	  AND constraint_type IN ('PRIMARY KEY', 'UNIQUE', 'FOREIGN KEY')
	ORDER BY constraint_index LIMIT 1001`

// Native DuckDB requires a referenced table to be in the source schema and
// catalog. Constraints retain the spelling used in DDL, while the diagram
// identifies endpoints by exact catalog names. Resolve the stored zero-based
// source indexes and fold only ASCII when looking up a referenced identifier.
// Coalesce identical mappings and reject ambiguous native constraint names.
const catalogForeignKeys = `WITH mappings AS (
	SELECT DISTINCT constraint_name, database_name, schema_oid, table_oid, schema_name, referenced_table,
	       constraint_column_indexes, referenced_column_names
	FROM system.main.duckdb_constraints()
	WHERE database_name = ? AND schema_oid = ? AND table_oid = ? AND constraint_type = 'FOREIGN KEY'
), named AS (
	SELECT *, count(*) OVER (PARTITION BY constraint_name) AS name_count FROM mappings
)
	SELECT CASE WHEN k.name_count = 1 AND sc.column_name IS NOT NULL AND tc.column_name IS NOT NULL
	                 AND system.main.array_length(k.constraint_column_indexes) = system.main.array_length(k.referenced_column_names)
	       THEN k.constraint_name ELSE system.main.error('Unresolved or ambiguous DuckDB foreign key.') END AS name,
	k.schema_name AS "targetSchema", t.table_name AS "targetTable", sc.column_name AS "sourceColumn",
	tc.column_name AS "targetColumn",
	part.position::VARCHAR AS position
	FROM named k
	LEFT JOIN LATERAL system.main.unnest(k.constraint_column_indexes) WITH ORDINALITY AS part(source_index, position) ON true
	LEFT JOIN system.main.duckdb_columns() sc ON sc.database_name = k.database_name AND sc.schema_oid = k.schema_oid
	  AND sc.table_oid = k.table_oid AND sc.column_index = part.source_index + 1 AND NOT sc.internal
	LEFT JOIN system.main.duckdb_tables() t ON t.database_name = k.database_name AND t.schema_oid = k.schema_oid
	  AND NOT t.internal AND NOT t.temporary
	  AND system.main.translate(t.table_name, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') =
	      system.main.translate(k.referenced_table, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
	LEFT JOIN system.main.duckdb_columns() tc ON tc.database_name = t.database_name AND tc.schema_oid = t.schema_oid
	  AND tc.table_oid = t.table_oid AND NOT tc.internal
	  AND system.main.translate(tc.column_name, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') =
	      system.main.translate(system.main.array_extract(k.referenced_column_names, part.position), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
	ORDER BY k.constraint_name, part.position LIMIT 1001`

var errDuckDBCatalogLimit = errors.New("The DuckDB catalog result exceeds the supported size.")

type catalogRelation struct {
	database   string
	schemaOID  int64
	oid        int64
	kind       string
	definition *string
	primaryKey bool
}

func quoteCatalogIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func foldCatalogIdentifier(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, name)
}

func (r catalogRelation) name(schema, object string, fullyQualified bool) string {
	name := quoteCatalogIdentifier(schema) + "." + quoteCatalogIdentifier(object)
	// A matching catalog name makes the two-part namespace ambiguous.
	if fullyQualified {
		return quoteCatalogIdentifier(r.database) + "." + name
	}
	if foldCatalogIdentifier(r.database) == foldCatalogIdentifier(schema) {
		return quoteCatalogIdentifier(schema) + "." + name
	}
	return name
}

func (r catalogRelation) args() []any {
	return []any{r.database, r.schemaOID, r.oid}
}

func (s *Session) catalogQuery(ctx context.Context, sql string, args ...any) ([]string, [][]any, error) {
	var names []string
	var rows [][]any
	bytes := 0
	_, err := runRawSelect(ctx, s.conn, sql, args, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			for _, col := range columns {
				names = append(names, col.Name)
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error {
			for i := uint64(0); i < chunk.RowCount(); i++ {
				if len(rows) == 1000 {
					return errDuckDBCatalogLimit
				}
				typed, err := chunk.Row(i)
				if err != nil {
					return err
				}
				values := make([]any, len(typed))
				for col, value := range typed {
					switch value.Kind {
					case "null":
					case "text":
						text := *value.Value
						if len(text) > 256<<10 || bytes+len(text) > 1<<20 {
							return errDuckDBCatalogLimit
						}
						bytes += len(text)
						values[col] = text
					case "boolean":
						values[col] = *value.Value == "true"
					case "integer":
						value, err := strconv.ParseInt(*value.Value, 10, 64)
						if err != nil {
							return errRawShape
						}
						values[col] = value
					default:
						return errRawShape
					}
				}
				rows = append(rows, values)
			}
			return nil
		},
	})
	return names, rows, err
}

func (s *Session) lookupCatalogRelation(ctx context.Context, request protocol.CatalogRequest) (catalogRelation, error) {
	_, rows, err := s.catalogQuery(ctx, visibleCatalogRelations+`
		SELECT database_name, schema_oid, oid, kind, sql, has_primary_key
		FROM visible_relations WHERE schema_name = ? AND name = ? AND (? = '' OR kind = ?) LIMIT 2`,
		request.Schema, request.Object, request.ObjectKind, request.ObjectKind)
	if err != nil {
		return catalogRelation{}, err
	}
	if len(rows) != 1 {
		return catalogRelation{}, errors.New("DuckDB catalog relation identity is unavailable or ambiguous.")
	}
	values := rows[0]
	r := catalogRelation{
		database: values[0].(string), schemaOID: values[1].(int64), oid: values[2].(int64),
		kind: values[3].(string), primaryKey: values[5].(bool),
	}
	if definition, ok := values[4].(string); ok {
		r.definition = &definition
	}
	return r, nil
}

// Catalog handles the bounded read-only catalog operations for a native owner.
func (s *Session) Catalog(ctx context.Context, c protocol.Command) protocol.Response {
	browse := c.Catalog != nil && c.Catalog.Kind == "browse"
	if browse {
		s.loadedBrowse = nil
	}
	result := s.withReadOnlyTransaction(ctx, c, func() protocol.Response {
		return s.executeCatalog(ctx, c)
	})
	if (c.ValidDuckDBIncomingRelations() || c.ValidDuckDBStorageInfo()) && result.Type == "query.result" && !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), true)
	}
	if browse && (result.Type != "query.result" || ctx.Err() != nil) {
		s.loadedBrowse = nil
	}
	return result
}

func (s *Session) SupportsDuckDBIndexCatalog() bool {
	return s.conn.Ptr != nil && !s.SupportsRetainedStructureStatus() && !s.agentIdentityVerified && !s.transferSourceVerified && !s.valueSearch
}

func (s *Session) executeCatalog(ctx context.Context, c protocol.Command) protocol.Response {
	if s.conn.Ptr == nil || !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", "The selected DuckDB file changed. Disconnect and explicitly reconnect before continuing.", false)
	}
	if s.valueSearch && !c.ValidDuckDBValueSearchCommand() {
		return s.failure(ctx, c, "capability", "This DuckDB search owner accepts only bounded catalog reads.", false)
	}
	if s.schemaWatch != nil {
		return s.failure(ctx, c, "capability", "This DuckDB owner accepts only selected schema observations.", false)
	}
	request := c.Catalog
	if request == nil || !request.Valid() || request.Identity != "" || c.Export != nil || len(c.Parameters) != 0 ||
		(request.ObjectKind != "" && request.ObjectKind != "table" && request.ObjectKind != "view") {
		return s.failure(ctx, c, "validation", "Invalid DuckDB catalog request.", false)
	}
	if request.Kind == protocol.DuckDBIncomingRelationsCatalogKind {
		return s.readIncomingRelations(ctx, c)
	}
	if request.Kind == protocol.DuckDBFreshSampleCatalogKind {
		return s.readProfileSample(ctx, c)
	}
	if request.Cursor != "" || request.RelationshipScope != nil {
		return s.failure(ctx, c, "capability", "DuckDB uses offset pages for this table browser.", false)
	}
	if len(request.Sort) != 0 && (!s.SupportsDuckDBBrowseSort() || request.Kind != "browse" || request.ObjectKind != "table") {
		return s.failure(ctx, c, "capability", "DuckDB sorting requires an ordinary read-only table browser.", false)
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB catalog inspection was cancelled.", false)
	}
	result, err := s.catalog(ctx, c, *request)
	if s.conn.Ptr != nil && !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", "The selected DuckDB file changed during catalog inspection.", true)
	}
	if err != nil {
		if errors.Is(err, errDuckDBCatalogLimit) {
			return s.failure(ctx, c, "result", errDuckDBCatalogLimit.Error(), true)
		}
		return s.failure(ctx, c, "catalog", "The DuckDB catalog object is unavailable or could not be inspected.", true)
	}
	return result
}

func (s *Session) catalog(ctx context.Context, c protocol.Command, request protocol.CatalogRequest) (protocol.Response, error) {
	switch request.Kind {
	case "schemas":
		return s.readCatalog(ctx, c, visibleCatalogSchemas+`
			SELECT schema_name AS name, 'schema' AS kind FROM visible_schemas ORDER BY schema_name LIMIT 1001`)
	case "objects":
		return s.readCatalog(ctx, c, visibleCatalogRelations+catalogObjectList+
			` WHERE schema_name = ? AND kind = ? ORDER BY name LIMIT 1001`, request.Schema, request.ObjectKind)
	case "search":
		return s.readCatalog(ctx, c, visibleCatalogRelations+catalogObjectList+`
			WHERE system.main.instr(system.main.lower(name), system.main.lower(?)) > 0 AND (? = '' OR schema_name = ?)
			ORDER BY schema_name, name, kind LIMIT 1001`, request.Search, request.Schema, request.Schema)
	case protocol.DuckDBStorageInfoCatalogKind:
		return s.readStorageInfo(ctx, c)
	case "indexes":
		if request.ObjectKind != "table" || !s.SupportsDuckDBIndexCatalog() {
			return s.failure(ctx, c, "capability", "DuckDB index metadata requires an ordinary connection to a stored table.", false), nil
		}
		return s.relationCatalog(ctx, c, request)
	case "columns", "keys", "foreignKeys", "definition", "name", "select", "browse":
		return s.relationCatalog(ctx, c, request)
	default:
		return s.failure(ctx, c, "capability", "This DuckDB catalog operation is unavailable.", false), nil
	}
}

func (s *Session) relationCatalog(ctx context.Context, c protocol.Command, request protocol.CatalogRequest) (protocol.Response, error) {
	relation, err := s.lookupCatalogRelation(ctx, request)
	if err != nil {
		return protocol.Response{}, err
	}
	switch request.Kind {
	case "columns":
		result, err := s.readCatalog(ctx, c, catalogColumns, relation.args()...)
		if err == nil && relation.kind == "table" && s.SupportsReviewedChanges() {
			proof, proofErr := s.reviewedChangeTable(ctx, request.Schema, request.Object)
			if proofErr == nil {
				proof.markEditableColumns(&result)
			}
		}
		return result, err
	case "keys":
		return s.readCatalog(ctx, c, catalogKeys, relation.args()...)
	case "indexes":
		return s.readCatalog(ctx, c, `
			SELECT index_name AS name, CAST(index_oid AS VARCHAR) AS identity, sql AS definition,
			       CAST(is_unique AS VARCHAR) AS "unique", comment
			FROM system.main.duckdb_indexes()
			WHERE database_name = ? AND schema_oid = ? AND table_oid = ?
			ORDER BY index_name COLLATE "binary" LIMIT 1001`, relation.args()...)
	case "foreignKeys":
		return s.readCatalog(ctx, c, catalogForeignKeys, relation.args()...)
	case "definition":
		return catalogRecord(c, []string{"name", "definition"}, &request.Object, relation.definition)
	case "name":
		name := relation.name(request.Schema, request.Object, false)
		return catalogRecord(c, []string{"name"}, &name)
	case "select":
		name := relation.name(request.Schema, request.Object, false)
		sql := "SELECT * FROM " + name + " LIMIT 200"
		return catalogRecord(c, []string{"sql", "name"}, &sql, &name)
	default:
		return s.browseCatalog(ctx, c, request, relation)
	}
}

func catalogReply(c protocol.Command, names []string) protocol.Response {
	result := protocol.Response{Type: "query.result", RequestID: c.RequestID, QueryID: c.QueryID, SessionID: c.SessionID,
		Connected: true, TransactionStatus: "idle", CommandTag: "SELECT", Rows: [][]*string{},
		Columns: make([]protocol.Column, 0, len(names))}
	for index, name := range names {
		result.Columns = append(result.Columns, protocol.Column{Index: index, Name: name, Engine: "duckdb", NativeType: "VARCHAR"})
	}
	return result
}

func catalogRecord(c protocol.Command, names []string, values ...*string) (protocol.Response, error) {
	result := catalogReply(c, names)
	for _, value := range values {
		if value != nil && (len(*value) > 256<<10 || !utf8.ValidString(*value)) {
			return protocol.Response{}, errDuckDBCatalogLimit
		}
	}
	result.Rows = append(result.Rows, values)
	result.RowCount, result.DisplayedRowCount = 1, 1
	return result, nil
}

func (s *Session) readCatalog(ctx context.Context, c protocol.Command, sql string, args ...any) (protocol.Response, error) {
	names, rows, err := s.catalogQuery(ctx, sql, args...)
	if err != nil {
		return protocol.Response{}, err
	}
	result := catalogReply(c, names)
	for _, values := range rows {
		row := make([]*string, len(names))
		for index, value := range values {
			if value == nil {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return protocol.Response{}, errRawShape
			}
			row[index] = &text
		}
		result.Rows = append(result.Rows, row)
	}
	result.RowCount, result.DisplayedRowCount = int64(len(result.Rows)), len(result.Rows)
	return result, nil
}

func (s *Session) browseCatalog(ctx context.Context, c protocol.Command, request protocol.CatalogRequest, relation catalogRelation) (protocol.Response, error) {
	if len(request.Sort) != 0 && (relation.kind != "table" || !relation.primaryKey) {
		return s.failure(ctx, c, "capability", "DuckDB sorting requires a stored table with a primary key.", false), nil
	}
	if request.Page != 0 && (relation.kind != "table" || !relation.primaryKey) {
		return s.failure(ctx, c, "capability", "DuckDB views and tables without a primary key support only the first page.", false), nil
	}
	projection := "*"
	if s.valueSearch {
		projection = quoteCatalogIdentifier(request.FilterExpression.Condition.Column)
	}
	sql := "SELECT " + projection + " FROM " + relation.name(request.Schema, request.Object, true)
	expression, _ := request.EffectiveFilterExpression()
	var args []any
	if expression != nil {
		if relation.kind != "table" || !s.SupportsDuckDBBrowseFilters() {
			return s.failure(ctx, c, "capability", "DuckDB filters require an ordinary table browser.", false), nil
		}
		predicate, bound, err := s.compileBrowseFilters(ctx, relation, *expression)
		if errors.Is(err, errDuckDBBrowseFilter) {
			return s.failure(ctx, c, "validation", err.Error(), false), nil
		}
		if err != nil {
			return protocol.Response{}, err
		}
		sql += " WHERE " + predicate
		args = bound
	}
	if relation.primaryKey && !s.valueSearch {
		order, err := s.catalogBrowseOrder(ctx, relation, request.Sort)
		if errors.Is(err, errDuckDBBrowseSort) {
			return s.failure(ctx, c, "validation", err.Error(), false), nil
		}
		if err != nil {
			return protocol.Response{}, err
		}
		sql += " ORDER BY " + strings.Join(order, ", ")
	}
	sql += " LIMIT 200"
	if request.Page > 0 {
		sql += " OFFSET " + strconv.Itoa(request.Page*catalogPageSize)
	}
	var before reviewedChangeTable
	if relation.kind == "table" && s.SupportsReviewedChanges() && c.ResultValues == protocol.NativeResultValuesFormat {
		before, _ = s.reviewedChangeTable(ctx, request.Schema, request.Object)
	}
	c.Type, c.SQL, c.Catalog, c.Stream = "execute", sql, nil, false
	var result protocol.Response
	if expression == nil {
		result = s.executeRead(ctx, c, nil, false)
	} else {
		if !s.sameFile() {
			s.Close()
			return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), false), nil
		}
		result = s.collectRead(ctx, c, nil, func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
			return runRawSelect(ctx, s.conn, sql, args, callbacks)
		})
	}
	if result.Type == "query.result" {
		if s.captureSearchMatches {
			s.captureSearchMatch(ctx, request, relation, &result)
		}
		if expression == nil {
			result.SQL = sql
		}
		if s.SupportsDuckDBFreshSample() && relation.kind == "table" && relation.definition != nil &&
			c.ResultValues == protocol.NativeResultValuesFormat && result.NativeValues != nil && !result.Truncated {
			s.loadedBrowse = &loadedBrowseLease{
				sessionID: c.SessionID, queryID: c.QueryID, schema: request.Schema, table: request.Object,
				relation: relation, columns: slices.Clone(result.Columns),
			}
		}
		if before.identity != "" {
			after, err := s.reviewedChangeTable(ctx, request.Schema, request.Object)
			if err == nil && after == before {
				result.Source = after.source(result.Columns)
			}
		}
	}
	return result, nil
}

func (s *Session) catalogPrimaryKeyOrder(ctx context.Context, relation catalogRelation) ([]string, error) {
	_, rows, err := s.catalogQuery(ctx, catalogColumns, relation.args()...)
	if err != nil {
		return nil, err
	}
	return duckDBCatalogPrimaryKeyOrder(rows)
}

func duckDBCatalogPrimaryKeyOrder(rows [][]any) ([]string, error) {
	var order [1000]string
	count := 0
	for _, values := range rows {
		position, err := strconv.Atoi(values[5].(string))
		if err != nil || position < 0 || position > len(order) {
			return nil, errDuckDBCatalogLimit
		}
		if position == 0 {
			continue
		}
		if order[position-1] != "" || values[2] != "false" {
			return nil, errors.New("Invalid DuckDB primary key ordering.")
		}
		column := quoteCatalogIdentifier(values[0].(string))
		if values[1] == "VARCHAR" {
			// An index can contain binary-distinct strings that compare equal
			// under the column's collation. Sorting UTF-8 bytes breaks the tie.
			column += ` COLLATE "binary"`
		}
		order[position-1] = column
		count++
	}
	for _, column := range order[:count] {
		if column == "" {
			return nil, errors.New("Incomplete DuckDB primary key ordering.")
		}
	}
	if count == 0 {
		return nil, errors.New("Missing DuckDB primary key ordering.")
	}
	return order[:count], nil
}
