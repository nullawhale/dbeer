//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"

	"dbeer/helper/internal/protocol"
)

// RunLogicalRestoreWorker has no session manager and accepts one explicit
// package review and one application of that review to a new selected file.
func RunLogicalRestoreWorker(ctx context.Context, input io.Reader, output io.Writer) error {
	reader, writer := protocol.NewReader(input), protocol.NewWriter(output)
	seen := make(map[string]bool)
	var handshaken, reviewed, settled bool
	var selection logicalRestoreSelection
	var review protocol.DuckDBLogicalRestoreReview
	for {
		command, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			var invalid *protocol.ProtocolError
			if !errors.As(err, &invalid) || !protocol.ValidID(invalid.RequestID) {
				return err
			}
			return writer.Write(logicalRestoreWorkerRefusal(invalid.RequestID, "protocol", invalid.Message))
		}
		if seen[command.RequestID] {
			return writer.Write(logicalRestoreWorkerRefusal(command.RequestID, "protocol", "Request identifier has already been used."))
		}
		seen[command.RequestID] = true
		var response protocol.Response
		switch {
		case !handshaken:
			if command.Type != "hello" || command.ProtocolVersion != protocol.Version {
				return writer.Write(logicalRestoreWorkerRefusal(command.RequestID, "protocol", "The dedicated DuckDB restore worker requires a valid hello."))
			}
			handshaken = true
			response = protocol.Response{Type: "hello.ack", RequestID: command.RequestID, ProtocolVersion: protocol.Version,
				Capabilities: []string{protocol.DuckDBLogicalRestoreCapability}}
		case command.Type == "shutdown":
			return writer.Write(protocol.Response{Type: "shutdown.ack", RequestID: command.RequestID})
		case command.Type == protocol.DuckDBLogicalRestoreReviewType && !reviewed && !settled:
			selection, err = reviewLogicalRestore(ctx, command.DuckDBLogicalRestore.PackagePath)
			if err != nil {
				settled = true
				response = logicalRestoreWorkerError(command, err)
				break
			}
			reviewed = true
			review = logicalRestoreWorkerReview(selection)
			response = protocol.Response{Type: protocol.DuckDBLogicalRestoreReviewReply, RequestID: command.RequestID,
				DuckDBLogicalRestoreReview: &review}
		case command.Type == protocol.DuckDBLogicalRestoreApplyType && reviewed && !settled:
			// Consuming the worker's only apply includes known refusals.
			settled = true
			request := command.DuckDBLogicalRestore
			if request.ReviewID != review.ID {
				response = protocol.ErrorResponse(command, "conflict", "The DuckDB restore review belongs to another file operation.")
				break
			}
			if err := restoreLogicalPackage(ctx, selection, request.DestinationPath); err != nil {
				response = logicalRestoreWorkerError(command, err)
				break
			}
			response = protocol.Response{Type: protocol.DuckDBLogicalRestoreApplyReply, RequestID: command.RequestID,
				DuckDBLogicalRestoreReceipt: &protocol.DuckDBLogicalRestoreReceipt{
					ReviewID: review.ID, PackageSHA256: review.PackageSHA256, DestinationPath: request.DestinationPath,
				}}
		default:
			return writer.Write(logicalRestoreWorkerRefusal(command.RequestID, "capability", "The DuckDB restore worker has no authority for this request."))
		}
		if err := writer.Write(response); err != nil {
			return err
		}
	}
}

func logicalRestoreWorkerRefusal(requestID, category, message string) protocol.Response {
	return protocol.ErrorResponse(protocol.Command{RequestID: requestID}, category, message)
}

func logicalRestoreWorkerReview(selection logicalRestoreSelection) protocol.DuckDBLogicalRestoreReview {
	var id [32]byte
	rand.Read(id[:])
	review := protocol.DuckDBLogicalRestoreReview{ID: hex.EncodeToString(id[:]), PackageSHA256: hex.EncodeToString(selection.manifestID[:]),
		Tables: make([]protocol.DuckDBLogicalRestoreTable, 0, len(selection.tables))}
	objects := protocol.DuckDBLogicalObjects{Sequences: len(selection.objects.Sequences),
		EnumTypes: len(selection.objects.Types), Views: len(selection.objects.Views)}
	for _, table := range selection.tables {
		review.Tables = append(review.Tables, protocol.DuckDBLogicalRestoreTable{Name: table.Name, RowCount: table.RowCount})
		for _, column := range table.Columns {
			if column.Default != nil {
				objects.Defaults++
			}
			if column.Generated != nil {
				objects.Generated++
			}
		}
	}
	if objects != (protocol.DuckDBLogicalObjects{}) {
		review.Objects = &objects
	}
	return review
}

func logicalRestoreWorkerError(command protocol.Command, err error) protocol.Response {
	message := "The DuckDB logical restore could not verify the selected package or the new database."
	switch {
	case errors.Is(err, errLogicalRestorePackage), errors.Is(err, errLogicalRestoreDestination), errors.Is(err, errLogicalRestoreUnknown):
		message = err.Error()
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		message = "The DuckDB restore was interrupted before publication."
	}
	response := protocol.ErrorResponse(command, "file", message)
	response.OutcomeUnknown = errors.Is(err, errLogicalRestoreUnknown)
	return response
}
