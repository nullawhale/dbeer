package session

import (
	"context"
	"errors"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func runDuckDBBackup(ctx context.Context, physical adapter.Session, command protocol.Command) protocol.Response {
	session := physical.(adapter.DuckDBBackupSession)
	if err := ctx.Err(); err != nil {
		return duckDBBackupFailure(command, false, err)
	}
	unknown, err := session.BackupDuckDBFile(ctx, command.DuckDBBackup.Path)
	if err != nil || unknown {
		return duckDBBackupFailure(command, unknown, err)
	}
	return protocol.Response{Type: "duckdb.backup.result", RequestID: command.RequestID, SessionID: command.SessionID,
		QueryID: command.QueryID, Connected: true, TransactionStatus: "idle"}
}

func duckDBBackupFailure(command protocol.Command, unknown bool, err error) protocol.Response {
	category, message := "file", "Cannot publish the DuckDB backup. Check that the destination is unused and only one session owns the selected database."
	switch {
	case unknown:
		message = "The DuckDB backup may have been published. Inspect the selected destination before trying again."
	case errors.Is(err, context.Canceled):
		category, message = "cancelled", "DuckDB backup was cancelled before publication."
	case errors.Is(err, context.DeadlineExceeded):
		category, message = "timeout", "DuckDB backup timed out before publication."
	}
	response := protocol.ErrorResponse(command, category, message)
	response.Connected, response.TransactionStatus, response.OutcomeUnknown = true, "idle", unknown
	return response
}
