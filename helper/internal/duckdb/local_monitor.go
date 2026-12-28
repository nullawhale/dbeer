//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"time"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

// Only fixed, catalog-qualified aggregates leave the native reader. Restrict
// file statistics to the original database and never fetch paths or SQL text.
const duckDBLocalMonitorSQL = `WITH memory AS (
	SELECT system.main.sum(memory_usage_bytes)::BIGINT AS used,
	       system.main.sum(CASE WHEN tag='BASE_TABLE' THEN memory_usage_bytes ELSE 0 END)::BIGINT AS tables,
	       system.main.sum(CASE WHEN tag='ART_INDEX' THEN memory_usage_bytes ELSE 0 END)::BIGINT AS indexes,
	       system.main.sum(temporary_storage_bytes)::BIGINT AS temporary_bytes
	FROM system.main.duckdb_memory()
)
SELECT memory.used, memory.tables, memory.indexes, memory.temporary_bytes,
       d.block_size::BIGINT, d.total_blocks::BIGINT, d.free_blocks::BIGINT,
       system.main.current_setting('threads')::BIGINT
FROM system.main.pragma_database_size() d CROSS JOIN memory
WHERE d.database_name=system.main.current_database() LIMIT 2`

func (s *Session) SupportsDuckDBLocalMonitor() bool {
	return s.monitorInstance != nil
}

// The manager serializes the request with its owning session. Collect on a
// short-lived native connection to the same instance, so cancellation and
// transaction cleanup cannot affect the catalog connection or another tab.
func (s *Session) MonitorSnapshot(ctx context.Context, c protocol.Command) protocol.Response {
	started := time.Now().UTC()
	stale := func() protocol.Response {
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), false)
	}
	failed := func() protocol.Response {
		return s.failure(ctx, c, "result", "Could not collect a verified DuckDB resource snapshot.", false)
	}
	if !c.ValidDuckDBLocalMonitor() || !s.SupportsDuckDBLocalMonitor() || s.conn.Ptr == nil {
		return s.failure(ctx, c, "capability", "Local monitoring requires an ordinary DuckDB connection.", false)
	}
	var metrics protocol.DuckDBLocalMonitor
	if !s.localMonitorOwner(&metrics) {
		return stale()
	}
	if ctx.Err() != nil {
		return failed()
	}
	reader := &Session{}
	defer db.Disconnect(&reader.conn)
	if db.Connect(s.monitorInstance.database, &reader.conn) != db.StateSuccess ||
		!runReadTransactionCommand(ctx, reader.conn, "BEGIN TRANSACTION READ ONLY") {
		return failed()
	}
	_, rows, err := reader.catalogQuery(ctx, duckDBLocalMonitorSQL)
	if !reader.finishSchemaWatchRead(ctx) || ctx.Err() != nil || err != nil || len(rows) != 1 || len(rows[0]) != 8 {
		return failed()
	}
	for i, field := range []*int64{&metrics.MemoryBytes, &metrics.TableMemoryBytes, &metrics.IndexMemoryBytes,
		&metrics.TemporaryBytes, &metrics.BlockBytes, &metrics.TotalBlocks, &metrics.FreeBlocks, &metrics.ThreadLimit} {
		value, ok := rows[0][i].(int64)
		if !ok {
			return failed()
		}
		*field = value
	}
	if !s.localMonitorStorage(&metrics) || !s.localMonitorOwner(&metrics) {
		return stale()
	}
	snapshot := &protocol.SessionMonitorSnapshot{Engine: "duckdb", CollectionStartedAt: started.Format(time.RFC3339Nano),
		CollectedAt: time.Now().UTC().Format(time.RFC3339Nano), Sessions: []protocol.MonitoredSession{}, Waits: []protocol.MonitorWait{},
		Notices: []string{protocol.DuckDBLocalMonitorNotice}, DuckDB: &metrics}
	if ctx.Err() != nil || !snapshot.Valid() {
		return failed()
	}
	return protocol.Response{Type: "monitor.result", RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID,
		Connected: true, TransactionStatus: "idle", Monitor: snapshot}
}

func (s *Session) localMonitorOwner(m *protocol.DuckDBLocalMonitor) bool {
	if !s.sameFile() {
		return false
	}
	instances.Lock()
	defer instances.Unlock()
	instance := instances.byFile[s.identity]
	if instance == nil || instance != s.monitorInstance || instance.path != s.resolved || !instance.descriptorVerified ||
		instance.managedWrites != s.managedWrites || instance.backingUp {
		return false
	}
	m.Connections = instance.owners
	m.ActiveReads = instance.activeReads.Load()
	m.ReviewedWrites = instance.managedWrites
	m.WriterReserved = len(instance.managedWriter) != 0
	return true
}

func (s *Session) localMonitorStorage(m *protocol.DuckDBLocalMonitor) bool {
	var file, wal unix.Stat_t
	if unix.Lstat(s.resolved, &file) != nil || file.Mode&unix.S_IFMT != unix.S_IFREG || file.Nlink != 1 ||
		file.Dev != s.identity.device || file.Ino != s.identity.inode {
		return false
	}
	m.FileBytes = file.Size
	err := unix.Lstat(s.resolved+backupWAL, &wal)
	if errors.Is(err, unix.ENOENT) {
		return true
	}
	if err != nil || wal.Mode&unix.S_IFMT != unix.S_IFREG || wal.Nlink != 1 || wal.Dev != file.Dev {
		return false
	}
	m.WALPresent, m.WALBytes = true, wal.Size
	return true
}
