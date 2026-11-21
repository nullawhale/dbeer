//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

type searchMatchLease struct {
	selected, schema, table, column string
	columnValue                     int64
	database                        string
	schemaOID, oid                  int64
	definition                      [32]byte
}

func (s *Session) SupportsDuckDBSearchMatchOpen() bool {
	if !s.captureSearchMatches || !s.SupportsDuckDBValueSearch() {
		return false
	}
	instances.Lock()
	defer instances.Unlock()
	instance := instances.byFile[s.identity]
	return instance != nil && instance.descriptorVerified && !instance.managedWrites
}

func (s *Session) captureSearchMatch(ctx context.Context, request protocol.CatalogRequest, relation catalogRelation, result *protocol.Response) {
	if result.Truncated || result.RowCount != 1 || result.DisplayedRowCount != 1 ||
		len(result.Columns) != 1 || len(result.NativeValues) != 1 || len(result.NativeValues[0]) != 1 ||
		result.Columns[0].NativeType != "BIGINT" || relation.kind != "table" || !relation.primaryKey ||
		relation.definition == nil || len(s.searchMatchTokens) >= 2_000 || !s.SupportsDuckDBSearchMatchOpen() {
		return
	}
	if request.FilterExpression == nil || request.FilterExpression.Condition == nil {
		return
	}
	filter := request.FilterExpression.Condition
	cell := result.NativeValues[0][0]
	if filter.Operator != "eq" || filter.Value == nil || cell.Kind != "integer" || cell.Value == nil ||
		*cell.Value != *filter.Value || result.Columns[0].Name != filter.Column {
		return
	}
	key, err := strconv.ParseInt(*cell.Value, 10, 64)
	if err != nil || strconv.FormatInt(key, 10) != *cell.Value {
		return
	}
	const primaryKey = `SELECT c.column_name, c.data_type
		FROM system.main.duckdb_constraints() k JOIN system.main.duckdb_columns() c
		  ON c.schema_oid = k.schema_oid AND c.table_oid = k.table_oid AND c.database_name = k.database_name
		  AND c.column_index = system.main.list_extract(k.constraint_column_indexes, 1) + 1
		WHERE k.database_name = ? AND k.schema_oid = ? AND k.table_oid = ?
		  AND k.constraint_type = 'PRIMARY KEY' AND system.main.array_length(k.constraint_column_indexes) = 1
		  AND NOT c.internal AND NOT c.is_generated AND NOT c.is_nullable LIMIT 2`
	_, keys, err := s.catalogQuery(ctx, primaryKey, relation.args()...)
	if err != nil || len(keys) != 1 || keys[0][0] != filter.Column || keys[0][1] != "BIGINT" || ctx.Err() != nil || !s.sameFile() {
		return
	}
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return
	}
	token := hex.EncodeToString(entropy[:])
	lease := searchMatchLease{selected: s.selected, schema: request.Schema, table: request.Object, column: filter.Column,
		columnValue: key, database: relation.database, schemaOID: relation.schemaOID, oid: relation.oid,
		definition: sha256.Sum256([]byte(*relation.definition))}
	instances.Lock()
	defer instances.Unlock()
	instance := instances.byFile[s.identity]
	if instance.searchMatches == nil {
		instance.searchMatches = make(map[string]searchMatchLease)
	}
	instance.searchMatches[token] = lease
	s.searchMatchTokens = append(s.searchMatchTokens, token)
	result.DuckDBSearchMatch = token
}

func openSelectedSearchMatch(ctx context.Context, selected, path string, identity fileIdentity, token string) (adapter.Session, error) {
	refused := &adapter.ConnectionError{Category: "conflict", Message: "The original DuckDB match expired or changed. Run Find Data again."}
	s, lease := joinSearchMatch(ctx, selected, path, identity, token)
	if s == nil {
		return nil, refused
	}
	if !s.sameFile() || s.proveAccessMode(ctx) != nil || !s.provesSearchMatch(ctx, lease) || !s.sameFile() {
		s.Close()
		return nil, refused
	}
	return s, nil
}

func joinSearchMatch(ctx context.Context, selected, path string, identity fileIdentity, token string) (*Session, searchMatchLease) {
	instances.Lock()
	defer instances.Unlock()
	instance := instances.byFile[identity]
	if ctx.Err() != nil || instance == nil || instance.path != path || !instance.descriptorVerified || instance.managedWrites || instance.backingUp {
		return nil, searchMatchLease{}
	}
	lease, ok := instance.searchMatches[token]
	if !ok || lease.selected != selected {
		return nil, searchMatchLease{}
	}
	delete(instance.searchMatches, token)
	var conn db.Connection
	if db.Connect(instance.database, &conn) != db.StateSuccess {
		db.Disconnect(&conn)
		return nil, searchMatchLease{}
	}
	instance.owners++
	return &Session{conn: conn, selected: selected, resolved: path, identity: identity}, lease
}

func (s *Session) provesSearchMatch(ctx context.Context, lease searchMatchLease) bool {
	reference := protocol.CatalogRequest{Schema: lease.schema, Object: lease.table, ObjectKind: "table"}
	relation, err := s.lookupCatalogRelation(ctx, reference)
	if err != nil || relation.database != lease.database || relation.schemaOID != lease.schemaOID || relation.oid != lease.oid ||
		!relation.primaryKey || relation.definition == nil || sha256.Sum256([]byte(*relation.definition)) != lease.definition {
		return false
	}
	column := quoteCatalogIdentifier(lease.column)
	sql := "SELECT " + column + " FROM " + relation.name(lease.schema, lease.table, true) + " WHERE " + column + " = ? LIMIT 2"
	_, rows, err := s.catalogQuery(ctx, sql, lease.columnValue)
	return err == nil && len(rows) == 1 && len(rows[0]) == 1 && rows[0][0] == lease.columnValue && ctx.Err() == nil
}
