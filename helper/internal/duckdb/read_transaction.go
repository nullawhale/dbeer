//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"time"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

// Ordinary reads on a writable profile still run in a native read-only
// transaction. This includes stored macros that can expand built-in spellings.
func (s *Session) withReadOnlyTransaction(ctx context.Context, c protocol.Command, operation func() protocol.Response) protocol.Response {
	requiresSnapshot := s.managedWrites || c.ValidDuckDBIncomingRelations() && s.SupportsDuckDBIncomingRelations() ||
		s.searchPreview && s.valueSearch && c.Catalog != nil && (c.Catalog.Kind == "browse" || c.Catalog.Kind == protocol.DuckDBSearchPreviewKind) ||
		c.ValidDuckDBStorageInfo() && s.SupportsDuckDBStorageInfo()
	if !requiresSnapshot || s.readOnlyActive || s.conn.Ptr == nil || !s.sameFile() || ctx.Err() != nil {
		return operation()
	}
	if !runReadTransactionCommand(ctx, s.conn, "BEGIN TRANSACTION READ ONLY") {
		s.Close()
		return s.failure(ctx, c, "connection", "Cannot start the DuckDB read-only transaction.", false)
	}
	s.readOnlyActive = true
	r := operation()
	s.readOnlyActive = false
	if s.conn.Ptr == nil {
		return r
	}
	// Settle the native transaction even when the requested read was cancelled.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	command := "ROLLBACK"
	if r.Type == "query.result" && ctx.Err() == nil {
		command = "COMMIT"
	}
	if !runReadTransactionCommand(cleanup, s.conn, command) {
		s.Close()
		failed := s.failure(ctx, c, "connection", "Cannot settle the DuckDB read-only transaction.", !r.SQLNotExecuted)
		failed.SQLCompleted = r.Type == "query.result" || r.SQLCompleted
		return failed
	}
	return r
}

func runReadTransactionCommand(ctx context.Context, conn db.Connection, sql string) bool {
	if ctx.Err() != nil {
		return false
	}
	var result db.Result
	stop := interruptRawRead(ctx, conn)
	state := db.Query(conn, sql, &result)
	stop()
	db.DestroyResult(&result)
	return state == db.StateSuccess
}
