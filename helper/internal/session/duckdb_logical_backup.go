package session

import (
	"context"
	"errors"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func isDuckDBFileBackup(kind string) bool {
	return kind == "duckdb.backup" || kind == "duckdb.logicalBackup"
}

func runDuckDBLogicalBackup(ctx context.Context, physical adapter.Session, command protocol.Command) protocol.Response {
	var unknown bool
	err := ctx.Err()
	if err == nil {
		session := physical.(adapter.DuckDBLogicalBackupSession)
		unknown, err = session.BackupDuckDBLogical(ctx, command.DuckDBLogicalBackup.Path)
	}
	if err == nil && !unknown {
		return protocol.Response{Type: "duckdb.logicalBackup.result", RequestID: command.RequestID, SessionID: command.SessionID,
			QueryID: command.QueryID, Connected: true, TransactionStatus: "idle"}
	}
	category, message := "file", "Cannot publish the DuckDB logical backup. Check that the destination is unused and that only one session owns the selected database."
	switch {
	case unknown:
		message = "The DuckDB logical backup may have been published. Inspect the selected destination before trying again."
	case errors.Is(err, context.Canceled):
		category, message = "cancelled", "DuckDB logical backup was cancelled before publication."
	case errors.Is(err, context.DeadlineExceeded):
		category, message = "timeout", "DuckDB logical backup timed out before publication."
	case errors.Is(err, adapter.ErrDuckDBLogicalScope):
		category, message = "capability", adapter.ErrDuckDBLogicalScope.Error()
	}
	response := protocol.ErrorResponse(command, category, message)
	response.Connected, response.TransactionStatus, response.OutcomeUnknown = true, "idle", unknown
	return response
}
