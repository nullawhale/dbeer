//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func ExplainAvailable() bool {
	return adapter.ExplainSupport("duckdb", db.LibraryVersion()).Valid()
}

func (s *Session) ExplainSupport() protocol.ExplainSupport {
	if !s.canExplain() {
		return protocol.ExplainSupport{}
	}
	return adapter.ExplainSupport("duckdb", db.LibraryVersion())
}

func (s *Session) canExplain() bool {
	return s.conn.Ptr != nil && !s.managedWrites && !s.agentIdentityVerified && !s.valueSearch && s.schemaWatch == nil && !s.readOnlyActive
}

func (s *Session) PrepareExplain(request protocol.ExplainRequest) (adapter.PreparedExplain, error) {
	if !s.canExplain() || request.Parameters != nil && !s.admitsTypedParameters(request.Parameters) || request.Context == nil || request.Context.TransactionStatus != "idle" {
		return adapter.PreparedExplain{}, errors.New("DuckDB Explain requires its original idle read-only owner.")
	}
	if request.DuckDBWorkingCopy {
		return s.prepareWorkingCopyExplain(request)
	}
	if request.DuckDBFormat != "" && s.transferSourceVerified {
		return adapter.PreparedExplain{}, errors.New("Native raw formats require the original ordinary DuckDB owner.")
	}
	return adapter.PrepareExplain(s.ExplainSupport(), request)
}

func (s *Session) ExecuteExplain(ctx context.Context, command protocol.Command) protocol.Response {
	s.tuningEstimate = nil
	if !s.canExplain() {
		return s.failure(ctx, command, "capability", "DuckDB Explain requires its original idle read-only owner.", false)
	}
	if !s.sameFile() {
		s.Close()
		return s.failure(ctx, command, "conflict", errDuckDBFileChanged.Error(), false)
	}
	if command.Type != "explain.run" || command.Explain == nil || command.Explain.Context == nil ||
		command.Explain.Context.SessionID != command.SessionID {
		return s.failure(ctx, command, "validation", "DuckDB Explain requires its original idle read-only owner.", false)
	}
	prepared, err := s.PrepareExplain(*command.Explain)
	if err != nil {
		return s.failure(ctx, command, "validation", err.Error(), false)
	}
	if prepared.Preview.SQL != command.PreparedExplainSQL ||
		(prepared.Request.Parameters != nil || prepared.Request.DuckDBFormat != "") && command.Authorization == "" {
		return s.failure(ctx, command, "policy", "DuckDB Explain requires the exact approved preparation.", false)
	}

	if prepared.Request.DuckDBWorkingCopy {
		return s.executeWorkingCopyExplain(ctx, command, prepared)
	}

	start := time.Now()
	capture, receipt, err := collectDuckDBExplain(ctx, s.conn, prepared.Preview.SQL, prepared.Request.Mode, prepared.Bound.Parameters, func() error {
		if !s.sameFile() {
			return errDuckDBFileChanged
		}
		return nil
	})
	if errors.Is(err, errDuckDBFileChanged) || !s.sameFile() {
		s.Close()
		failed := s.failure(ctx, command, "conflict", errDuckDBFileChanged.Error(), receipt.dispatched)
		failed.SQLCompleted = receipt.completed
		return failed
	}
	if err != nil || ctx.Err() != nil {
		category, message := "sql", "DuckDB could not complete the selected Explain."
		if errors.Is(err, errRawShape) {
			category, message = "result", "DuckDB returned an unsupported native Explain result."
		}
		failed := s.failure(ctx, command, category, message, receipt.dispatched)
		failed.SQLCompleted = receipt.completed
		return failed
	}
	native := protocol.Response{Type: "query.result", Connected: true, TransactionStatus: s.TransactionStatus(),
		DurationMS: float64(time.Since(start)) / float64(time.Millisecond)}
	normalize := normalizeExplainJSON
	if prepared.Request.DuckDBFormat != "" {
		normalize = nil
	}
	response := adapter.FinishExplain(ctx, command, native, prepared, &capture, normalize)
	// Materialization may finish before a cancellation during normalization.
	// Keep the native completion receipt and discard the retired plan.
	if ctx.Err() != nil {
		failed := s.failure(ctx, command, "cancelled", errRawInterrupted.Error(), receipt.dispatched)
		failed.SQLCompleted = receipt.completed
		return failed
	}
	if normalize != nil && response.Explain.Status == "rawOnly" && prepared.Request.Mode == "analyze" && len(capture.Raw) <= 128 {
		var state map[string]string
		if json.Unmarshal([]byte(capture.Raw), &state) == nil && len(state) == 1 &&
			(state["result"] == "error" || state["result"] == "empty") {
			response.Explain.Diagnostic = "DuckDB completed the query without a native operator profile. Raw Plan retains the native response."
		}
	} else if capture.Limited && capture.Raw == "" {
		response.Explain.Diagnostic = "DuckDB completed Explain. The native plan exceeded the 4 MiB capture limit."
	}
	s.retainTuningEstimate(ctx, command, response)
	return response
}

type nativeExplainReceipt struct {
	dispatched bool
	completed  bool
}

// The caller owns the already-verified native connection. A dedicated
// materialized Explain path leaves ordinary native streaming SELECT-only.
func collectDuckDBExplain(ctx context.Context, conn db.Connection, sql, mode string, parameters []protocol.QueryParameter, beforeDispatch func() error) (
	capture adapter.ExplainCapture, receipt nativeExplainReceipt, err error,
) {
	if err := ctx.Err(); err != nil {
		return capture, receipt, err
	}
	var extracted db.ExtractedStatements
	var statement db.PreparedStatement
	var pending db.PendingResult
	var result db.Result
	var chunk, end db.DataChunk
	stop := interruptRawRead(ctx, conn)
	defer func() {
		stop()
		db.DestroyDataChunk(&end)
		db.DestroyDataChunk(&chunk)
		db.DestroyResult(&result)
		db.DestroyPending(&pending)
		db.DestroyPrepare(&statement)
		db.DestroyExtracted(&extracted)
	}()
	if db.ExtractStatements(conn, sql, &extracted) != 1 ||
		db.PrepareExtractedStatement(conn, extracted, 0, &statement) != db.StateSuccess ||
		db.PreparedStatementType(statement) != db.StatementTypeExplain || !bindTypedParameters(statement, parameters) {
		return capture, receipt, errRawPrepare
	}
	if err := beforeDispatch(); err != nil {
		return capture, receipt, err
	}
	if err := ctx.Err(); err != nil {
		return capture, receipt, err
	}
	receipt.dispatched = true
	if db.PendingPrepared(statement, &pending) != db.StateSuccess || db.ExecutePending(pending, &result) != db.StateSuccess ||
		db.ResultError(&result) != "" {
		return capture, receipt, errRawNative
	}
	if db.ResultIsStreaming(result) {
		return capture, receipt, errRawShape
	}
	receipt.completed = true
	if err := ctx.Err(); err != nil {
		return capture, receipt, err
	}
	if db.ResultStatementType(result) != db.StatementTypeExecute || db.ResultReturnType(result) != db.ResultTypeQueryResult ||
		db.ColumnCount(&result) != 2 || db.ColumnName(&result, 0) != "explain_key" || db.ColumnName(&result, 1) != "explain_value" ||
		db.ColumnType(&result, 0) != db.TypeVarchar || db.ColumnType(&result, 1) != db.TypeVarchar {
		return capture, receipt, errRawShape
	}
	chunk = db.FetchChunk(result)
	if chunk.Ptr == nil || db.DataChunkGetSize(chunk) != 1 {
		return capture, receipt, errRawShape
	}
	keyVector, valueVector := db.DataChunkGetVector(chunk, 0), db.DataChunkGetVector(chunk, 1)
	for _, vector := range []db.Vector{keyVector, valueVector} {
		if mask := db.VectorGetValidity(vector); mask != nil && !db.ValidityRowIsValid(mask, 0) {
			return capture, receipt, errRawShape
		}
	}
	var budget rawValueBudget
	key, err := rawString(keyVector, 0, 1, 32, &budget)
	expected := "physical_plan"
	if mode == "analyze" {
		expected = "analyzed_plan"
	}
	if err != nil || key != expected {
		return capture, receipt, errRawShape
	}
	value, err := rawAt[db.StringT](valueVector, 0, 1)
	if err != nil {
		return capture, receipt, err
	}
	if db.StringTLength(*value) > protocol.MaxExplainRawBytes {
		capture.Limited = true
	} else {
		raw := db.StringTData(value)
		if !utf8.ValidString(raw) || raw == "" {
			return capture, receipt, errRawShape
		}
		_ = capture.Row(0, []*string{&raw})
	}
	end = db.FetchChunk(result)
	if end.Ptr != nil || db.ResultError(&result) != "" {
		return capture, receipt, errRawShape
	}
	if err := ctx.Err(); err != nil {
		return adapter.ExplainCapture{}, receipt, err
	}
	return capture, receipt, nil
}
