//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

type duckDBSchemaWatchLease struct {
	instance   *localInstance
	generation uint64
	readSource string
}

// Keep the source identity inside this helper. A second owner of the same
// local file cannot keep an earlier source's observation alive.
func (s *Session) DuckDBReadOnlySchemaWatchIdentity() string {
	if !s.SupportsDuckDBCatalogMetadata() || s.monitorInstance == nil || !s.sameFile() {
		return ""
	}
	instances.Lock()
	defer instances.Unlock()
	current := instances.byFile[s.identity]
	if current != s.monitorInstance || current.path != s.resolved || !current.descriptorVerified || current.managedWrites || current.backingUp {
		return ""
	}
	if s.readWatchIdentity == "" {
		var id [32]byte
		if _, err := rand.Read(id[:]); err != nil {
			return ""
		}
		if current.readWatchSources == nil {
			current.readWatchSources = make(map[string]bool)
		}
		s.readWatchIdentity = hex.EncodeToString(id[:])
		current.readWatchSources[s.readWatchIdentity] = true
	}
	return s.readWatchIdentity
}

func attachDuckDBSchemaWatch(ctx context.Context, selected, resolved string, identity fileIdentity, expected string) (adapter.Session, error) {
	instances.Lock()
	current := instances.byFile[identity]
	if ctx.Err() != nil {
		instances.Unlock()
		return nil, ctx.Err()
	}
	if current == nil || current.path != resolved || current.backingUp || expected == "" ||
		current.managedWrites && (current.managedOwners == 0 || expected != current.managedChangesIdentity) ||
		!current.managedWrites && (!current.descriptorVerified || !current.readWatchSources[expected]) {
		instances.Unlock()
		return nil, &adapter.ConnectionError{Category: "capability", Message: "DuckDB schema observation requires the original open connection on this file."}
	}
	var conn db.Connection
	if db.Connect(current.database, &conn) != db.StateSuccess {
		db.Disconnect(&conn)
		instances.Unlock()
		return nil, &adapter.ConnectionError{Category: "connection", Message: "Cannot attach the DuckDB schema observer."}
	}
	current.owners++
	lease := &duckDBSchemaWatchLease{instance: current, generation: current.watchGeneration}
	if !current.managedWrites {
		lease.readSource = expected
	}
	instances.Unlock()
	s := &Session{conn: conn, selected: selected, resolved: resolved, identity: identity, schemaWatch: lease}
	if err := s.proveDuckDBSchemaWatch(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) DuckDBManagedSchemaWatchIdentity() string {
	if !s.managedWrites || s.SupportsRetainedStructureStatus() || s.conn.Ptr == nil || !s.sameFile() {
		return ""
	}
	return s.managedChangesIdentity
}

func (s *Session) SupportsDuckDBSchemaWatch() bool {
	return s.conn.Ptr != nil && s.schemaWatch != nil
}

func (s *Session) schemaWatchCurrent() bool {
	if !s.SupportsDuckDBSchemaWatch() || !s.sameFile() {
		return false
	}
	instances.Lock()
	defer instances.Unlock()
	i := instances.byFile[s.identity]
	if s.schemaWatch.readSource != "" {
		return i == s.schemaWatch.instance && i.readWatchSources[s.schemaWatch.readSource]
	}
	return i == s.schemaWatch.instance && i.managedOwners > 0 && i.watchGeneration == s.schemaWatch.generation
}

func (s *Session) proveDuckDBSchemaWatch(ctx context.Context) error {
	if !s.schemaWatchCurrent() {
		return errors.New("The original DuckDB connection or selected file changed.")
	}
	if err := s.proveAccessMode(ctx); err != nil {
		return err
	}
	if !runReadTransactionCommand(ctx, s.conn, "BEGIN TRANSACTION READ ONLY") || !s.finishSchemaWatchRead(ctx) {
		return errors.New("Cannot prove native read-only DuckDB schema observation.")
	}
	return ctx.Err()
}

func (s *Session) finishSchemaWatchRead(ctx context.Context) bool {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return runReadTransactionCommand(cleanup, s.conn, "ROLLBACK")
}

func (s *Session) ObserveSchema(ctx context.Context, c protocol.Command) protocol.Response {
	if !s.SupportsDuckDBSchemaWatch() || !c.ValidDuckDBSchemaWatchPoll() {
		return s.failure(ctx, c, "capability", "Only the dedicated DuckDB observer can poll selected table metadata.", false)
	}
	if !s.schemaWatchCurrent() {
		s.Close()
		return s.failure(ctx, c, "conflict", "The original DuckDB connection or selected file changed.", false)
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB schema observation was stopped.", false)
	}
	if !runReadTransactionCommand(ctx, s.conn, "BEGIN TRANSACTION READ ONLY") {
		s.Close()
		return s.failure(ctx, c, "connection", "Cannot establish the DuckDB schema snapshot.", false)
	}
	revision, err := s.selectedSchemaRevision(ctx, c.SchemaObservation.Tables)
	if !s.finishSchemaWatchRead(ctx) {
		s.Close()
		return s.failure(ctx, c, "connection", "Cannot settle the DuckDB schema snapshot.", true)
	}
	if !s.schemaWatchCurrent() {
		s.Close()
		return s.failure(ctx, c, "conflict", "The original DuckDB connection or selected file changed.", true)
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB schema observation was stopped.", true)
	}
	observation := protocol.SchemaObservation{Engine: "duckdb", Action: "poll", Tables: c.SchemaObservation.Tables,
		Mode: "fingerprint", Complete: err == nil, Revision: revision, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Notices: []string{"Checks selected persistent table definitions, columns, keys, incoming references and indexes in a native read-only snapshot."}}
	if err != nil {
		observation.Notices = []string{"Selected DuckDB metadata could not be fingerprinted within its bounds. Build explicitly to refresh."}
	}
	return protocol.Response{Type: "monitor.schema.result", RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID,
		Connected: true, TransactionStatus: "idle", SchemaObservation: &observation}
}

// Incoming references live on the child, outside the selected table's
// definition. Include the ordered mapping but not unrelated child columns.
const watchIncomingKeys = `WITH incoming AS (
	SELECT k.* FROM system.main.duckdb_constraints() k
	JOIN system.main.duckdb_tables() child ON child.database_oid=k.database_oid
	  AND child.schema_oid=k.schema_oid AND child.table_oid=k.table_oid
	WHERE k.database_name=? AND k.schema_oid=? AND k.constraint_type='FOREIGN KEY'
	  AND NOT child.internal AND NOT child.temporary
	  AND system.main.translate(k.referenced_table, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=?
)
	SELECT k.table_name, k.table_oid, k.constraint_name, part.position, sc.column_name, sc.data_type, tc.column_name
	FROM incoming k
` + catalogKeyColumnJoins + `
	ORDER BY k.table_name COLLATE "binary", k.constraint_name COLLATE "binary", k.constraint_index, part.position LIMIT 1001`

func (s *Session) selectedSchemaRevision(ctx context.Context, tables []protocol.SchemaObservationTable) (string, error) {
	ordered := append([]protocol.SchemaObservationTable(nil), tables...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Schema == ordered[j].Schema {
			return ordered[i].Name < ordered[j].Name
		}
		return ordered[i].Schema < ordered[j].Schema
	})
	digest := sha256.New()
	var bytes int
	for _, table := range ordered {
		if !s.sameFile() {
			return "", errDuckDBFileChanged
		}
		_, rows, err := s.catalogQuery(ctx, visibleCatalogRelations+`
			SELECT database_name, schema_oid, oid, sql FROM visible_relations
			WHERE schema_name = ? AND name = ? AND kind = 'table' LIMIT 2`, table.Schema, table.Name)
		if err != nil {
			return "", err
		}
		if len(rows) > 1 || len(rows) == 1 && rows[0][3] == nil {
			return "", errRawShape
		}
		facts := []any{table, rows}
		if len(rows) == 1 {
			args := rows[0][:3]
			for _, sql := range []string{catalogColumns, catalogKeys, catalogForeignKeys, `SELECT index_name, sql FROM system.main.duckdb_indexes()
				WHERE database_name = ? AND schema_oid = ? AND table_oid = ? ORDER BY index_name LIMIT 1001`} {
				_, values, err := s.catalogQuery(ctx, sql, args...)
				if err != nil {
					return "", err
				}
				facts = append(facts, values)
			}
			incoming := []any{args[0], args[1], foldCatalogIdentifier(table.Name)}
			_, pairs, err := s.catalogQuery(ctx, watchIncomingKeys, incoming...)
			if err != nil {
				return "", err
			}
			for _, pair := range pairs {
				if len(pair) != 7 || pair[4] == nil || pair[5] == nil || pair[6] == nil {
					return "", errRawShape
				}
			}
			facts = append(facts, pairs)
		}
		body, err := json.Marshal(facts)
		if err != nil || len(body) > (4<<20)-bytes {
			return "", errDuckDBCatalogLimit
		}
		bytes += len(body)
		digest.Write(body)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
