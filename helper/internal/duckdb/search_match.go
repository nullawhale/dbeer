//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

type searchMatchLease struct {
	selected, schema, table, column string
	nativeType, columnValue         string
	database                        string
	schemaOID, oid                  int64
	definition                      [32]byte
	compound                        *[32]byte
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
	if !result.ValidDuckDBSearchObservation() || (!s.scalarSearchMatches && result.Columns[0].NativeType != "BIGINT") ||
		relation.kind != "table" || !relation.primaryKey ||
		relation.definition == nil || len(s.searchMatchTokens) >= 2_000 || !s.SupportsDuckDBSearchMatchOpen() {
		return
	}
	if request.FilterExpression == nil || request.FilterExpression.Kind != "condition" || request.FilterExpression.Condition == nil {
		return
	}
	filter := request.FilterExpression.Condition
	column, cell := result.Columns[0], result.NativeValues[0][0]
	if filter.Operator != "eq" || filter.Value == nil || column.Name != filter.Column {
		return
	}
	if !s.searchPredicates && protocol.DuckDBSearchKind(column.NativeType) != "" {
		return
	}
	if _, _, err := duckDBSearchCondition(*filter, column.NativeType, false); err != nil {
		return
	}
	key := *cell.Value
	operand := *filter.Value
	if protocol.DuckDBSearchKind(column.NativeType) != "" {
		operand, _ = protocol.DuckDBSearchOperand(column.NativeType, operand)
	}
	if key != operand && (cell.Kind != "decimal" || searchDecimal(key) != searchDecimal(operand)) {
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
	if err != nil || ctx.Err() != nil || !s.sameFile() {
		return
	}
	var compound *[32]byte
	if len(keys) == 0 && s.SupportsDuckDBSearchRelations() {
		compound = s.compoundSearchProof(ctx, relation, request.Schema, request.Object, column.Name, column.NativeType, key)
		if compound == nil || ctx.Err() != nil || !s.sameFile() {
			return
		}
	} else if len(keys) != 1 || keys[0][0] != filter.Column || keys[0][1] != column.NativeType {
		return
	}
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return
	}
	token := hex.EncodeToString(entropy[:])
	lease := searchMatchLease{selected: s.selected, schema: request.Schema, table: request.Object, column: filter.Column,
		nativeType: column.NativeType, columnValue: key, database: relation.database, schemaOID: relation.schemaOID, oid: relation.oid,
		definition: sha256.Sum256([]byte(*relation.definition)), compound: compound}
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

// A component alone is not an identity. Verify the complete, ordered primary
// key under the exact predicate, rejecting ambiguous rows and unsupported keys.
// Only its digest stays on this read-only file instance. No additional values
// are returned by the search or embedded in the one-use receipt.
func (s *Session) compoundSearchProof(ctx context.Context, relation catalogRelation, schema, table, column, nativeType, value string) *[32]byte {
	_, rows, err := s.catalogQuery(ctx, catalogColumns, relation.args()...)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	order, err := duckDBCatalogPrimaryKeyOrder(rows)
	if err != nil || len(order) < 2 || len(order) > 32 {
		return nil
	}
	names, types, quoted := make([]string, len(order)), make([]string, len(order)), make([]string, len(order))
	chosen := -1
	for _, row := range rows {
		position, err := strconv.Atoi(row[5].(string))
		if err != nil || position < 0 || position > len(order) {
			return nil
		}
		if position == 0 {
			continue
		}
		if row[4] != "" {
			return nil
		}
		i := position - 1
		names[i], types[i] = row[0].(string), row[1].(string)
		quoted[i] = quoteCatalogIdentifier(names[i])
		if names[i] == column && types[i] == nativeType {
			chosen = i
		}
	}
	if chosen < 0 {
		return nil
	}
	filter := protocol.CatalogFilter{Column: column, Operator: "eq", Value: &value}
	predicate, argument, err := duckDBSearchCondition(filter, nativeType, false)
	if err != nil {
		return nil
	}
	query := "SELECT " + strings.Join(quoted, ", ") + " FROM " + relation.name(schema, table, true) +
		" WHERE " + predicate + " LIMIT 2"
	result := s.collectRead(ctx, protocol.Command{ResultValues: protocol.NativeResultValuesFormat}, nil,
		func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
			return runRawSelect(ctx, s.conn, query, []any{argument}, callbacks)
		})
	if ctx.Err() != nil || len(result.Columns) != len(order) ||
		len(result.Rows) != 1 || len(result.Rows[0]) != len(order) ||
		len(result.NativeValues) != 1 || len(result.NativeValues[0]) != len(order) {
		return nil
	}
	h := sha256.New()
	for i, col := range result.Columns {
		if col.Index != i || col.Name != names[i] || col.NativeType != types[i] {
			return nil
		}
		if !result.ValidDuckDBSearchCell(i) {
			return nil
		}
		part := *result.NativeValues[0][i].Value
		if i == chosen && part != value {
			return nil
		}
		for _, field := range []string{names[i], types[i], part} {
			h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
			h.Write([]byte(field))
		}
	}
	digest := [32]byte(h.Sum(nil))
	return &digest
}

// A validated decimal operand may omit trailing fractional zeros. Keep the
// original scale in the lease and compare without any floating-point coercion.
func searchDecimal(value string) string {
	if strings.Contains(value, ".") {
		value = strings.TrimSuffix(strings.TrimRight(value, "0"), ".")
	}
	if value == "-0" {
		return "0"
	}
	return value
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
	return &Session{conn: conn, selected: selected, resolved: path, identity: identity, searchPredicates: protocol.DuckDBSearchKind(lease.nativeType) != ""}, lease
}

func (s *Session) provesSearchMatch(ctx context.Context, lease searchMatchLease) bool {
	reference := protocol.CatalogRequest{Schema: lease.schema, Object: lease.table, ObjectKind: "table"}
	relation, err := s.lookupCatalogRelation(ctx, reference)
	if err != nil || relation.database != lease.database || relation.schemaOID != lease.schemaOID || relation.oid != lease.oid ||
		!relation.primaryKey || relation.definition == nil || sha256.Sum256([]byte(*relation.definition)) != lease.definition {
		return false
	}
	if lease.compound != nil {
		proof := s.compoundSearchProof(ctx, relation, lease.schema, lease.table, lease.column, lease.nativeType, lease.columnValue)
		return proof != nil && *proof == *lease.compound && ctx.Err() == nil
	}
	filter := protocol.CatalogFilter{Column: lease.column, Operator: "eq", Value: &lease.columnValue}
	predicate, argument, err := duckDBSearchCondition(filter, lease.nativeType, false)
	if err != nil {
		return false
	}
	sql := "SELECT " + quoteCatalogIdentifier(lease.column) + " FROM " + relation.name(lease.schema, lease.table, true) +
		" WHERE " + predicate + " LIMIT 2"
	result := s.collectRead(ctx, protocol.Command{ResultValues: protocol.NativeResultValuesFormat}, nil,
		func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
			return runRawSelect(ctx, s.conn, sql, []any{argument}, callbacks)
		})
	return ctx.Err() == nil && result.ValidDuckDBSearchObservation() && result.Columns[0].Name == lease.column &&
		result.Columns[0].NativeType == lease.nativeType && *result.NativeValues[0][0].Value == lease.columnValue
}
